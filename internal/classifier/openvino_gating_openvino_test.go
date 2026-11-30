//go:build openvino

package classifier

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/cpuspec"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/inference"
)

// archAMD64 is the GOARCH value for 64-bit x86, used by the explicit-CPU gate
// assertions: the x86 OpenVINO CPU plugin is SIGILL-safe, so explicit CPU is allowed
// there even without ARM native f16.
const archAMD64 = "amd64"

// TestShouldTryOpenVINO_Tagged_OptOut verifies Backend="onnx" opts out even when the
// openvino backend is compiled in.
func TestShouldTryOpenVINO_Tagged_OptOut(t *testing.T) {
	t.Parallel()
	bn := &BirdNET{Settings: &conf.Settings{}}
	bn.Settings.BirdNET.Backend = conf.BackendPrefONNX
	bn.ModelInfo = ModelInfo{ID: DefaultModelVersion, Backend: BackendONNX}
	assert.False(t, bn.shouldTryOpenVINO(), "Backend=onnx must opt out even with the openvino tag")
}

// TestShouldTryOpenVINO_Tagged_WrongModel verifies a non-v2.4 model never uses OpenVINO.
func TestShouldTryOpenVINO_Tagged_WrongModel(t *testing.T) {
	t.Parallel()
	bn := &BirdNET{Settings: &conf.Settings{}}
	bn.Settings.BirdNET.Backend = conf.BackendPrefAuto
	bn.ModelInfo = ModelInfo{ID: "BirdNET_V2.3", Backend: BackendONNX}
	assert.False(t, bn.shouldTryOpenVINO(), "a non-v2.4 model must not use OpenVINO in the PoC")
}

// TestShouldTryOpenVINO_Tagged_HardwareGateDecides verifies that with the tag, a
// supported model, and no opt-out, the hardware is the final deciding factor:
// eligibility is true when the host has ARM A76 f16 CPU acceleration OR an
// available Intel OpenVINO GPU (BirdNET v2.4 runs there at f32). This keeps the
// test robust on any host (rpi5 A76, amd64+iGPU, or amd64 CPU-only).
func TestShouldTryOpenVINO_Tagged_HardwareGateDecides(t *testing.T) {
	t.Parallel()
	bn := &BirdNET{Settings: &conf.Settings{}}
	bn.Settings.BirdNET.Backend = conf.BackendPrefOpenVINO
	bn.ModelInfo = ModelInfo{ID: DefaultModelVersion, Backend: BackendONNX}
	// Compute the same hardware availability the planner uses (auto path: GPU
	// preferred when present, else the ARM f16 CPU gate). The hardware portion of
	// `expected` is intentionally mirror-logic of the implementation, so it proves
	// nothing about the device decision itself; what this test actually guards is
	// that the tag/opt-in/model gates upstream do NOT block eligibility (a
	// regression that ignored the openvino tag, the BirdNET v2.4 model gate, or the
	// opt-in would make `shouldTryOpenVINO` diverge from `expected` on a capable
	// host). The fixed-expectation gate coverage lives in the sibling _OptOut,
	// _WrongModel, and TestOpenVINOPlan_* tests.
	gpus, _ := openVINOGPUs("")
	expected := cpuspec.HasNativeF16() || len(gpus) > 0
	assert.Equal(t, expected, bn.shouldTryOpenVINO(),
		"with tag, supported model, and opt-in, eligibility must equal ARM f16 CPU capability or OV GPU availability")
}

// TestOpenVINOPlan_ExplicitCPU verifies the explicit CPU device gate: allowed on
// ARMv8.2 (HasNativeF16) and on amd64 (x86 OV CPU is SIGILL-safe), rejected on
// ARMv8.0 (A72). It carries the requested output index through. The explicit-CPU
// path never enumerates devices, so no libopenvino_c is required.
func TestOpenVINOPlan_ExplicitCPU(t *testing.T) {
	t.Parallel()
	plan, ok, reason := openVINOPlanFor(conf.BackendPrefOpenVINO, conf.OVDeviceCPU, RegistryIDPerchV2, "", perchLogitsOutputIndex)
	expected := cpuspec.HasNativeF16() || runtime.GOARCH == archAMD64
	assert.Equal(t, expected, ok, "explicit CPU is allowed on ARM A76 or amd64, not on ARM A72")
	if ok {
		assert.Equal(t, inference.OVDeviceCPU, plan.device)
		assert.Equal(t, perchLogitsOutputIndex, plan.outputIndex)
		assert.Empty(t, reason, "an accepted plan must not carry a decline reason")
	} else {
		assert.Equal(t, ovReasonCPUUnsupported, reason, "explicit CPU on an unsupported host reports the cpu reason")
	}
}

// TestOpenVINOPlan_Bat_ForcesF32 verifies the bat embedding model's plan carries f32
// precision on whatever device the gate selects (explicit CPU here), unlike Perch
// v2 which is f32 only on the GPU. The explicit-CPU path never enumerates devices, so no libopenvino_c
// is required. On a host where CPU is not allowed (ARM A72) the
// plan is declined, which the else branch covers. This pins the bat-specific
// "f32 everywhere" deviation at the plan level, where compilation actually reads it.
func TestOpenVINOPlan_Bat_ForcesF32(t *testing.T) {
	t.Parallel()
	// Output index 1 is the 2-output backbone's embedding port (the head-pruned model's
	// port is resolved at runtime from model metadata, not from a constant).
	const batEmbeddingOutputIndex = 1
	plan, ok, reason := openVINOPlanFor(conf.BackendPrefOpenVINO, conf.OVDeviceCPU, RegistryIDBat, "", batEmbeddingOutputIndex)
	expected := cpuspec.HasNativeF16() || runtime.GOARCH == archAMD64
	assert.Equal(t, expected, ok, "explicit CPU is allowed on ARM A76 or amd64, not on ARM A72")
	if ok {
		assert.Equal(t, inference.OVDeviceCPU, plan.device)
		assert.Equal(t, batEmbeddingOutputIndex, plan.outputIndex)
		assert.Equal(t, inference.OVPrecisionF32, plan.precision,
			"the bat embedding model must run at f32 on the CPU too (f16 overflows the embedding head)")
		assert.Empty(t, reason, "an accepted plan must not carry a decline reason")
	} else {
		assert.Equal(t, ovReasonCPUUnsupported, reason)
	}
}

// TestOpenVINOPlan_ONNXOptOut verifies Backend=onnx opts out for any model,
// including Perch, without touching the OpenVINO library, and reports the reason.
func TestOpenVINOPlan_ONNXOptOut(t *testing.T) {
	t.Parallel()
	_, ok, reason := openVINOPlanFor(conf.BackendPrefONNX, conf.OVDeviceAuto, RegistryIDPerchV2, "", perchLogitsOutputIndex)
	assert.False(t, ok, "Backend=onnx must opt out of OpenVINO for Perch too")
	assert.Equal(t, ovReasonBackendONNX, reason)
}

// TestBirdNETV24BasePlan_ORTAnswerDecidesArm64Auto pins that the ONNX Runtime
// answer a caller passes reaches the arm64 auto decision: with ONNX Runtime
// available the plan declines, and without it an A76 keeps the OpenVINO CPU.
// It needs an arm64 host with native f16, so it skips elsewhere.
func TestBirdNETV24BasePlan_ORTAnswerDecidesArm64Auto(t *testing.T) {
	t.Parallel()
	if runtime.GOARCH != goarchARM64 || !cpuspec.HasNativeF16() {
		t.Skip("needs an arm64 host with native f16")
	}
	const ortPath = "/custom/libonnxruntime.so"
	cfg := &conf.BirdNETConfig{Backend: conf.BackendPrefAuto, OpenVINODevice: conf.OVDeviceAuto, ONNXRuntimePath: ortPath}
	answer := func(available bool) func(string) bool {
		return func(path string) bool {
			assert.Equal(t, ortPath, path, "the configured ONNX Runtime path must reach the probe")
			return available
		}
	}

	_, ok, reason := birdnetV24BasePlan(cfg, answer(true))
	assert.False(t, ok, "auto declines the OpenVINO CPU while ONNX Runtime is available")
	assert.Equal(t, ovReasonORTPreferredARM64, reason)

	plan, ok, reason := birdnetV24BasePlan(cfg, answer(false))
	assert.True(t, ok, "auto keeps the OpenVINO CPU when ONNX Runtime is missing, got reason %q", reason)
	assert.Equal(t, inference.OVDeviceCPU, plan.device)
}

// TestTryPerchOpenVINO_StockModelFollowsSelection pins what the stock perch_v2.onnx
// (the variant with the DFT layer) gets with OpenVINO built in: an explicit selection refuses it
// with not_perch_no_dft instead of building ONNX Runtime, auto declines to ORT (a nil
// classifier and no error). The file check loads no library, so this runs anywhere.
func TestTryPerchOpenVINO_StockModelFollowsSelection(t *testing.T) {
	t.Parallel()
	stock := &PerchConfig{ModelPath: "/models/perch_v2.onnx", Backend: conf.BackendPrefOpenVINO, OpenVINODevice: conf.OVDeviceAuto}
	c, device, precision, err := tryPerchOpenVINO(stock, []string{"a", "b"})
	refusal, ok := errors.AsType[*OpenVINORefusalError](err)
	require.True(t, ok, "an explicit selection must refuse the stock model, got %v", err)
	assert.Equal(t, ovReasonNotPerchNoDFT, refusal.Reason)
	assert.Nil(t, c)
	assert.Empty(t, device)
	assert.Empty(t, precision)

	stock.Backend = conf.BackendPrefAuto
	c, _, _, err = tryPerchOpenVINO(stock, []string{"a", "b"})
	require.NoError(t, err, "auto keeps the ONNX Runtime fallback for the stock model")
	assert.Nil(t, c)
}
