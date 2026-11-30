package classifier

import (
	"cmp"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/cpuspec"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/hwprofile"
	"github.com/tphakala/birdnet-go/internal/inference"
	"github.com/tphakala/birdnet-go/internal/logger"
)

// birdnetLogitsOutputIndex is the output port index of the BirdNET v2.4 logits
// (a single-output graph). Perch v2 uses a different index (see perchLogitsOutputIndex).
const birdnetLogitsOutputIndex = 0

// OpenVINOReason is the stable code for why the OpenVINO backend was not used for a
// model. The values (openvino.<code>) are API-visible and never carry paths or raw
// error text, so a consumer can key on them; do not rename one. Description gives
// the human-readable text for logs.
type OpenVINOReason string

// OpenVINO decline reasons. The planners return one of these as the last value when
// OpenVINO is not used, so the init path can log exactly why the backend was
// declined instead of falling back silently (see openVINONotUsed). When several
// apply, the reported one follows a fixed order: backend onnx, then binary not
// built, then model-specific reasons, then device reasons.
const (
	ovReasonNotBuilt          OpenVINOReason = "openvino.not_built"
	ovReasonBackendONNX       OpenVINOReason = "openvino.backend_onnx"
	ovReasonGPUUnavailable    OpenVINOReason = "openvino.gpu_unavailable"
	ovReasonGPUDeviceMissing  OpenVINOReason = "openvino.gpu_device_missing"
	ovReasonCPUUnsupported    OpenVINOReason = "openvino.cpu_unsupported"
	ovReasonGPUFailed         OpenVINOReason = "openvino.gpu_failed"
	ovReasonNoDevice          OpenVINOReason = "openvino.no_device"
	ovReasonDeviceCheckFailed OpenVINOReason = "openvino.device_check_failed"
	ovReasonORTPreferredARM64 OpenVINOReason = "openvino.ort_preferred_arm64"
	ovReasonNotBirdNETv24     OpenVINOReason = "openvino.not_birdnet_v24"
	ovReasonNotPerchNoDFT     OpenVINOReason = "openvino.not_perch_no_dft"
	ovReasonUnverifiedWeights OpenVINOReason = "openvino.unverified_weights"
	// ovReasonInitFailed and ovReasonLoadFailed are not planner declines: they report
	// a failure after an accepted plan (library or core init, and compile, port
	// detection or label and dimension validation).
	ovReasonInitFailed OpenVINOReason = "openvino.init_failed"
	ovReasonLoadFailed OpenVINOReason = "openvino.load_failed"
)

// ovReasonDescriptions maps each reason code to its human-readable text.
var ovReasonDescriptions = map[OpenVINOReason]string{
	ovReasonNotBuilt:          "binary not built with OpenVINO support",
	ovReasonBackendONNX:       "backend is set to onnx",
	ovReasonGPUUnavailable:    "gpu device requested but not available",
	ovReasonGPUDeviceMissing:  "configured gpu device is not present",
	ovReasonCPUUnsupported:    "cpu device not supported on this host (needs an ARMv8.2+/A76 CPU with native f16)",
	ovReasonGPUFailed:         "the OpenVINO GPU failed earlier in this run; restart BirdNET-Go to use it again",
	ovReasonNoDevice:          "no supported OpenVINO device (needs an ARMv8.2+/A76 CPU with native f16, or an Intel OpenVINO GPU)",
	ovReasonDeviceCheckFailed: "the check for OpenVINO devices failed or did not finish in time; restart BirdNET-Go to check again",
	ovReasonORTPreferredARM64: "ONNX Runtime is preferred on arm64 CPUs; set birdnet.backend to openvino to use the OpenVINO CPU",
	ovReasonNotBirdNETv24:     "model is not the stock BirdNET v2.4 classifier",
	ovReasonNotPerchNoDFT:     "model is not the Perch no_dft variant",
	ovReasonUnverifiedWeights: "model weights are INT8 or of unrecognized precision, which are not validated on OpenVINO (select OpenVINO explicitly to run them at f32)",
	ovReasonInitFailed:        "the OpenVINO library could not be initialized",
	ovReasonLoadFailed:        "OpenVINO could not load the model",
}

// Description returns the human-readable text for the reason, or the code itself
// for a value without a description.
func (r OpenVINOReason) Description() string {
	if d, ok := ovReasonDescriptions[r]; ok {
		return d
	}
	return string(r)
}

// Go architecture names (runtime.GOARCH values) the OpenVINO device policy keys on.
const (
	goarchARM64 = "arm64"
	goarchAMD64 = "amd64"
)

// openVINOPlan describes how a model should run on the OpenVINO backend.
type openVINOPlan struct {
	device      string // OpenVINO compile target: inference.OVDeviceCPU, inference.OVDeviceGPU (the GPU alias) or a concrete "GPU.<n>"
	deviceName  string // adapter name (FULL_DEVICE_NAME) of the planned GPU; "" for the CPU or when the probe could not read it
	outputIndex int    // logits output port index
	precision   string // INFERENCE_PRECISION_HINT; "" = backend default (f16)
}

// openVINOPlanFor decides whether and how to run a model on the OpenVINO backend,
// returning the plan and true when OV should be attempted, or false to use ORT.
// The third return value is the stable OpenVINOReason code when OV is declined
// (empty when accepted), so callers can log why instead of falling back silently.
//
//   - backendPref:  settings.BirdNET.Backend ("auto"/"onnx"/"openvino").
//   - devicePref:   settings.BirdNET.OpenVINODevice ("auto"/"cpu"/"gpu", or a concrete "GPU.<n>").
//   - modelID:      the model registry identity (drives the precision policy).
//   - libraryPath:  settings.BirdNET.OpenVINOPath (libopenvino_c location).
//   - outputIndex:  the logits output port for this model.
//
// Both BirdNET v2.4 and Perch may target the Intel iGPU; the per-(model, device)
// precision is chosen by openVINOPrecisionFor (BirdNET v2.4 is forced to f32 on
// every device because both the GPU and the A76 CPU f16 paths break it).
// cpuspec.HasNativeF16() is true only on ARMv8.2+ (A76), which keeps amd64 CPU out
// of the auto path (a non-win); an explicit "cpu" device is still allowed on amd64
// for benchmarking/advanced use. On arm64 the auto backend declines the OpenVINO
// CPU before any OpenVINO library is loaded (see autoDeclinesOpenVINOCPU); backend
// "openvino" or device "cpu" opts back in. Perch, bat, v3.0 and BirdNET+ v3.0 require ONNX
// Runtime before they plan (their builders call checkORTOrFail), so this entry
// point passes ONNX Runtime as available and auto always declines the arm64 CPU
// for them; BirdNET v2.4 plans through birdnetV24BasePlan, which passes the live
// answer. The plan helper loads the OpenVINO core (idempotent) only when it must
// enumerate devices for a GPU decision, so it is independent of caller ordering.
func openVINOPlanFor(backendPref, devicePref, modelID, libraryPath string, outputIndex int) (plan openVINOPlan, ok bool, reason OpenVINOReason) {
	return openVINOPlanWithHost(backendPref, devicePref, modelID, outputIndex, liveOVHostFacts(libraryPath, true))
}

// openVINOPlanWithHost is openVINOPlanFor with the host facts supplied by the
// caller, so BirdNET v2.4 can pass its own ONNX Runtime answer. Backend onnx is
// reported before a binary without OpenVINO, so the reason follows the fixed order
// documented at OpenVINOReason.
func openVINOPlanWithHost(backendPref, devicePref, modelID string, outputIndex int, host *ovHostFacts) (plan openVINOPlan, ok bool, reason OpenVINOReason) {
	if backendPref == conf.BackendPrefONNX {
		return openVINOPlan{}, false, ovReasonBackendONNX
	}
	if !openvinoBackendAvailable {
		return openVINOPlan{}, false, ovReasonNotBuilt
	}
	device, deviceName, ok, reason := planOpenVINODevice(backendPref, devicePref, host)
	if !ok {
		return openVINOPlan{}, false, reason
	}
	return openVINOPlan{
		device:      device,
		deviceName:  deviceName,
		outputIndex: outputIndex,
		precision:   openVINOPrecisionFor(modelID, device),
	}, true, ""
}

// ovHostFacts are the host facts the OpenVINO device decision reads. The GPU probe
// is a lazy closure because it loads the OpenVINO library and spawns a child
// process, so it must run only on the branches that need it.
type ovHostFacts struct {
	goarch       string // runtime.GOARCH
	nativeF16    bool   // cpuspec.HasNativeF16()
	ortAvailable bool   // ONNX Runtime is available for this model's settings
	gpuFailed    bool   // the process-wide OpenVINO GPU fault latch is set (inference.OpenVINOGPUFault)

	// gpus lists the OpenVINO GPU devices present. When their presence is unknown the
	// list is empty and the reason to decline the GPU with is set (see openVINOGPUs).
	gpus func() ([]inference.OpenVINODevice, OpenVINOReason)
}

// liveOVHostFacts returns the facts of the running host with the given ONNX
// Runtime answer.
func liveOVHostFacts(libraryPath string, ortAvailable bool) *ovHostFacts {
	gpuFailed, _ := ovGPUFault()
	return &ovHostFacts{
		goarch:       runtime.GOARCH,
		nativeF16:    cpuspec.HasNativeF16(),
		ortAvailable: ortAvailable,
		gpus:         func() ([]inference.OpenVINODevice, OpenVINOReason) { return openVINOGPUs(libraryPath) },
		gpuFailed:    gpuFailed,
	}
}

// planOpenVINODevice picks the OpenVINO device for the settings and host facts,
// or declines with a reason. deviceName is the adapter name of a planned GPU
// (empty for the CPU, or when the probe could not read it). It is pure apart from
// the lazy probes and reads nothing cached, so a settings change takes effect on
// the next call.
//
// "gpu" and "auto" plan OpenVINO's own "GPU" alias, which is the first GPU: the
// planner never prefers one adapter over another. A concrete "GPU.<n>" plans that
// name when the host enumerates exactly it (see planConcreteGPU).
//
// While the process-wide GPU fault latch is set (host.gpuFailed) the GPU is never
// planned: a "gpu" or "GPU.<n>" preference declines with ovReasonGPUFailed without
// probing, and "auto" skips the GPU and keeps the CPU, declining with
// ovReasonGPUFailed when the CPU is not usable either. An explicit "cpu" is
// unaffected.
//
// When the device check gave no answer (host.gpus returns a reason), a "gpu" or
// "GPU.<n>" preference declines with that reason, and "auto" keeps the CPU,
// declining with that reason when the CPU is not usable either.
func planOpenVINODevice(backendPref, devicePref string, host *ovHostFacts) (device, deviceName string, ok bool, reason OpenVINOReason) {
	if backendPref == conf.BackendPrefONNX {
		return "", "", false, ovReasonBackendONNX
	}

	if host.gpuFailed && (devicePref == conf.OVDeviceGPU || conf.IsOVGPUDeviceName(devicePref)) {
		return "", "", false, ovReasonGPUFailed
	}

	if conf.IsOVGPUDeviceName(devicePref) {
		gpus, undetermined := host.gpus()
		if undetermined != "" {
			return "", "", false, undetermined
		}
		return planConcreteGPU(devicePref, gpus)
	}

	switch devicePref {
	case conf.OVDeviceGPU:
		gpus, undetermined := host.gpus()
		if undetermined != "" {
			return "", "", false, undetermined
		}
		if len(gpus) == 0 {
			return "", "", false, ovReasonGPUUnavailable
		}
		return inference.OVDeviceGPU, aliasGPUName(gpus), true, ""
	case conf.OVDeviceCPU:
		if !host.cpuAllowed(devicePref) {
			return "", "", false, ovReasonCPUUnsupported
		}
		return inference.OVDeviceCPU, "", true, ""
	default: // "auto" or ""
		// Decline before the GPU probe so this decision neither loads
		// libopenvino_c nor spawns the probe child. On a CPU without native f16 the
		// OpenVINO CPU could not be used anyway, so keep the no-device reason there:
		// telling the user to set backend=openvino would not help.
		if backendPref != conf.BackendPrefOpenVINO && autoDeclinesOpenVINOCPU(host.goarch, host.nativeF16, host.ortAvailable) {
			if !host.nativeF16 {
				return "", "", false, ovReasonNoDevice
			}
			return "", "", false, ovReasonORTPreferredARM64
		}
		declined := ovReasonGPUFailed
		if !host.gpuFailed {
			gpus, undetermined := host.gpus()
			if len(gpus) > 0 {
				return inference.OVDeviceGPU, aliasGPUName(gpus), true, ""
			}
			declined = cmp.Or(undetermined, ovReasonNoDevice)
		}
		if host.cpuAllowed(devicePref) {
			return inference.OVDeviceCPU, "", true, ""
		}
		return "", "", false, declined
	}
}

// openVINODeviceFields returns the log fields naming the planned device: the
// compile target, and the adapter name when the probe reported one, so a log
// line shows which physical GPU "GPU", "GPU.0" or "GPU.1" is.
func openVINODeviceFields(plan openVINOPlan) []logger.Field {
	fields := []logger.Field{logger.String("device", plan.device)}
	if plan.deviceName != "" {
		fields = append(fields, logger.String("device_name", plan.deviceName))
	}
	return fields
}

// aliasGPUName returns the adapter name of the device OpenVINO's "GPU" alias
// resolves to: the bare "GPU" entry of a single-GPU host, else "GPU.0". It is ""
// when the list has neither or the probe did not report a name.
func aliasGPUName(gpus []inference.OpenVINODevice) string {
	for _, g := range gpus {
		if g.Name == inference.OVDeviceGPU {
			return g.FullName
		}
	}
	for _, g := range gpus {
		if g.Name == ovFirstGPUName {
			return g.FullName
		}
	}
	return ""
}

// ovFirstGPUName is the concrete name of the first GPU on a multi-GPU host, the
// device OpenVINO's "GPU" alias resolves to there.
const ovFirstGPUName = inference.OVDeviceGPU + ".0"

// planConcreteGPU plans a stored "GPU.<n>" preference. The device runs only when
// the host enumerates exactly that name: the index can shift when hardware
// changes (an iGPU disabled makes the Arc a plain "GPU"), and running on whatever
// adapter now holds another index, or guessing that "GPU.0" means the lone "GPU",
// would put the work somewhere the user did not choose. A missing device declines
// like an unavailable "gpu" and is logged once.
func planConcreteGPU(devicePref string, gpus []inference.OpenVINODevice) (device, deviceName string, ok bool, reason OpenVINOReason) {
	for _, g := range gpus {
		if g.Name == devicePref {
			return devicePref, g.FullName, true, ""
		}
	}
	warnGPUDeviceMissing(devicePref, gpus)
	return "", "", false, ovReasonGPUDeviceMissing
}

// ovGPUMissingWarned records the (preference, enumerated GPUs) combinations whose
// missing-device Warn was already logged (value: struct{}), so the per-model plans
// of one reload, and every later reload on unchanged hardware, log it once. A
// change of hardware changes the key and warns again.
var ovGPUMissingWarned sync.Map

// warnGPUDeviceMissing logs, once per (preference, enumerated GPU names), that the
// configured OpenVINO GPU is not present, naming the GPUs the host does have. The
// models that wanted it are not loaded (see openVINONotUsed) until another device is chosen.
func warnGPUDeviceMissing(devicePref string, gpus []inference.OpenVINODevice) {
	names := make([]string, 0, len(gpus))
	for _, g := range gpus {
		names = append(names, g.Name)
	}
	found := strings.Join(names, ",")
	if _, seen := ovGPUMissingWarned.LoadOrStore(devicePref+"|"+found, struct{}{}); seen {
		return
	}
	GetLogger().Warn("configured OpenVINO GPU is not present; OpenVINO models are not loaded until another device is chosen",
		logger.String("configured_device", devicePref),
		logger.String("gpus_found", found))
}

// openVINOPrecisionFor returns the INFERENCE_PRECISION_HINT for a (model, device)
// pair, or "" to use the backend default (f16).
//
// BirdNET v2.4 is forced to f32 on EVERY device. On the Intel GPU the f16 kernel
// miscompiles this single-output sigmoid model. Validated on an Iris Xe iGPU
// (2026-06-18), f16 collapses on realistic low-SNR audio (max confidence error
// ~0.8, wrong top-1, confidences fall to ~0) while a loud single-species clip
// survives by luck; f32 is bit-exact with ORT (~6e-6) and still ~4.6x faster than
// ORT CPU. The A76 CPU's native f16 fails on low-frequency-heavy audio (wind,
// handling noise): with the static [1, 144000] input shape, windows whose power is
// mostly below about 150 Hz lose every score (GitHub #4986), while f32 tracks the
// TFLite reference. Do NOT relax it to f16 on any device without re-running
// TestBirdNETV24OpenVINO_LowFrequencyParity on a genuine f16 device with
// low-frequency-heavy windows. INT8-weight files are additionally declined on
// auto; that depends on the file, not the registry ID, so it is handled by
// applyOpenVINOQuantizationPolicy.
//
// Perch v2 is likewise forced to f32 on the GPU. Its f16-GPU path was validated
// on an Iris Xe iGPU, but on an Intel Arc A380 (dGPU) the f16 kernel returns
// all-NaN logits for every window, which the pipeline then promoted to bogus
// detections. The policy keys on the device class (the "GPU" alias or any
// "GPU.<n>"), never on the adapter, so the override covers every Intel GPU
// whichever index it has; f32 costs some throughput on adapters where f16 worked,
// but stays well within real time. Do NOT relax it to f16 without validating on a
// discrete Arc part.
//
// The bat embedding model is forced to f32 on EVERY device:
// its embedding head overflows at f16 on genuine f16 hardware (the A76 CPU's f16 NEON
// and the Intel iGPU), corrupting the raw embedding the bat classifier consumes and
// flipping detections. Unlike Perch v2 this is not GPU-only. Do NOT relax it to
// f16 without re-running the bat embedding parity check.
//
// BirdNET v3.0 and BirdNET+ v3.0 (same architecture) are likewise forced to f32 on
// EVERY device. The measurements below are for the BirdNET v3.0 preview. BirdNET+ v3.0
// was measured separately on its published fp32 files: at f16 its scores differed from
// ONNX Runtime by up to about 0.75 with top-1 changes on the A76 CPU and on Intel GPUs,
// while f32 stayed within about 3.4e-4 with no top-1 change. The
// EfficientNetV2-S backbone is numerically unstable at f16 wherever genuine f16 kernels run (the Intel
// GPU always, and the A76 CPU's native f16), independent of the model file's weight
// precision. On fp16-weight regional tiles, f16 execution overflows to NaN (Sentry
// BIRDNET-GO-2H6: the 800-class north-america-east tile, "non-finite score (index 0
// of 800)", backend=OpenVINO precision=FP16); the in-graph sigmoid cannot rescue a
// NaN, so every window is dropped. On fp32-weight tiles f16 stays finite but silently
// inflates the scores: measured against an f32 reference on identical input, the max
// post-sigmoid confidence error was ~0.28 on the A76 CPU and ~0.29 on an Iris Xe iGPU
// (both far past the 0.15 divergence tolerance), with index 0 the worst (~25-30x). f32
// restores parity (~1e-4). Forced on the CPU too, not GPU-only, because the A76
// native-f16 path is affected as well. Do NOT relax it to f16 without re-running
// inference/openvino_parity_functional_test.go on a genuine f16 device (the Intel GPU
// and the A76 CPU) with an fp16-weight regional tile.
func openVINOPrecisionFor(modelID, device string) string {
	if modelID == DefaultModelVersion || modelID == RegistryIDBat || modelID == RegistryIDBirdNETV3 || modelID == RegistryIDBirdNETPlusV3 {
		return inference.OVPrecisionF32
	}
	if inference.OpenVINOIsGPUDevice(device) && modelID == RegistryIDPerchV2 {
		return inference.OVPrecisionF32
	}
	return ""
}

// openVINODeviceForBackend maps a hwprofile backend capability token to the
// concrete inference OpenVINO device it denotes, reporting ok=false for any
// token that is not an OpenVINO backend. Only OpenVINO carries an
// INFERENCE_PRECISION_HINT, so a non-OpenVINO backend can never override a
// model's declared file precision.
func openVINODeviceForBackend(backendToken string) (device string, ok bool) {
	switch backendToken {
	case hwprofile.CapOpenVINOCPU:
		return inference.OVDeviceCPU, true
	case hwprofile.CapOpenVINOGPU:
		return inference.OVDeviceGPU, true
	default:
		return "", false
	}
}

// BackendForcesFP32 reports whether running the given model on the given host
// backend forces FP32 execution, overriding whatever precision the model file
// declares. Only the OpenVINO backends carry an INFERENCE_PRECISION_HINT that
// can override the file precision (see openVINOPrecisionFor); every other
// backend (ONNX Runtime, and the CUDA/TensorRT compute backends) runs the file
// as stored, so this returns false for them.
//
// It is exported for the model-gallery recommender (internal/classifier/recommend),
// which uses it to avoid rewarding an fp16 variant's native-f16 speed on a
// backend that will not actually run that variant at f16. backendToken is a
// hwprofile capability token (hwprofile.CapOpenVINOCPU and friends). Keeping the
// policy here means the recommender never has to name a model ID, so any future
// change to the per-model precision policy propagates automatically. The rules
// that depend on the model file's weights rather than its registry ID
// (applyOpenVINOQuantizationPolicy) are not reflected here.
func BackendForcesFP32(registryID, backendToken string) bool {
	device, ok := openVINODeviceForBackend(backendToken)
	if !ok {
		return false
	}
	return openVINOPrecisionFor(registryID, device) == inference.OVPrecisionF32
}

// autoDeclinesOpenVINOCPU reports whether the auto backend declines the OpenVINO
// CPU device for a model. On arm64 it runs models on ONNX Runtime instead:
// measured on a Raspberry Pi 4 and a Pi 5, OpenVINO at f32 was slower than or
// tied with ONNX Runtime and held 114 to 166 MB more memory per model, and
// OpenVINO f16 is unsafe on the A76. The OpenVINO CPU is used on auto only on a
// CPU with native f16 when ONNX Runtime is missing. An explicit
// birdnet.backend=openvino or birdnet.openvinodevice=cpu bypasses this rule. It
// is always false off arm64.
func autoDeclinesOpenVINOCPU(goarch string, nativeF16, ortAvailable bool) bool {
	return goarch == goarchARM64 && (!nativeF16 || ortAvailable)
}

// cpuAllowed reports whether the OpenVINO CPU device may be used. The f16
// CPU kernels are safe only on ARMv8.2+ (nativeF16); on ARMv8.0 (A72) they
// would SIGILL, so the CPU path is rejected there. An explicit "cpu" preference
// on amd64 is allowed without the ARM f16 gate because the x86 CPU plugin is
// SIGILL-safe; auto never reaches this on amd64 (nativeF16 is false there).
func (h *ovHostFacts) cpuAllowed(devicePref string) bool {
	if h.nativeF16 {
		return true
	}
	return devicePref == conf.OVDeviceCPU && h.goarch == goarchAMD64
}

// Seams for openVINOGPUs, replaced in tests: the core load, the probe, and the
// lookup of the library path the core loaded.
var (
	ovInitCore          = inference.InitOpenVINO
	ovProbeDeviceInfo   = inference.OpenVINOProbeDeviceInfo
	ovLoadedLibraryPath = inference.OpenVINOLoadedLibraryPath
	ovGPUFault          = inference.OpenVINOGPUFault
)

// openVINOGPUs lists the OpenVINO GPU devices (Intel iGPU/dGPU via the Intel GPU
// plugin) present, under either the bare "GPU" name or indexed "GPU.<n>" names
// (hosts with several GPUs list only the indexed ones), with the adapter name and
// type the probe reported. The list is empty when there is no GPU or OpenVINO is
// unusable. undetermined is the reason to decline the GPU with when the device check
// failed or timed out, so whether a GPU is present is unknown; the list is then empty
// too. Otherwise undetermined is empty. It loads the OpenVINO core first (InitOpenVINO
// is idempotent and fast on repeat); a load failure means no usable OV at all.
func openVINOGPUs(libraryPath string) (gpus []inference.OpenVINODevice, undetermined OpenVINOReason) {
	if err := ovInitCore(libraryPath); err != nil {
		// A merely-absent OpenVINO library is the expected CPU-only case, not a
		// fault: device planning declines the GPU and openVINONotUsed logs the
		// outcome. Log the absent case at Debug so a recurring
		// line does not read as a problem in a support dump, and reserve Warn for a
		// present-but-broken library (wrong version, missing symbol) whose load
		// failure a user would actually want surfaced. This still surfaces the real
		// cause of a broken explicit openvino/gpu opt-in, while staying quiet on a
		// host that simply never installed OpenVINO.
		if isLibraryAbsent(err) {
			GetLogger().Debug("OpenVINO library not installed; treating GPU as unavailable",
				logger.Error(err))
		} else {
			GetLogger().Warn("OpenVINO library load failed during device planning; treating GPU as unavailable",
				logger.Error(err))
		}
		return nil, ""
	}
	// Enumerate devices in a short-lived child process rather than in-process:
	// ov_core_get_available_devices walks the vendor driver stack, and a fault
	// there aborts the process before Go can recover (glibc heap-corruption
	// SIGABRT during cgo, issue #4236 - a systemd crash-loop on the first GPU
	// enablement). A crashing probe child only leaves the GPU undetermined. The probe
	// result is cached per process and a timeout is remembered for a while, so this
	// costs one child run per library path, plus one per cooldown while the probe
	// keeps timing out and one per call while the child exits cleanly in time but its
	// output cannot be read. Probe the library the core was loaded from, not the
	// configured path: with nothing configured, the loader may have discovered one,
	// and the child must describe that same library.
	devices, err := ovProbeDeviceInfo(ovLoadedLibraryPath())
	if err != nil {
		GetLogger().Warn("OpenVINO device probe failed; treating GPU as unavailable",
			logger.Error(err))
		return nil, ovReasonDeviceCheckFailed
	}
	return inference.FilterOpenVINOGPUs(devices), ""
}

// isLibraryAbsent reports whether err indicates the OpenVINO shared library is
// simply not installed (the dynamic loader could not find the file), as opposed
// to present but broken. The loader reports a missing library only through its
// error text across the cgo boundary, so the message is the signal, matched
// case-insensitively for Linux dlopen ("cannot open shared object file"), macOS
// dyld ("image not found") and Windows LoadLibrary ("the specified module could
// not be found"), plus os.ErrNotExist for any path stat'd before the load.
//
// It is best-effort and deliberately conservative about staying quiet. A
// "permission denied" load failure is a present-but-broken case, not an absent
// one, so it is excluded and stays a Warn. Two residual imperfections are
// accepted because the only consequence is the Warn-vs-Debug log level (device
// planning declines the GPU either way, and openVINONotUsed still records the
// outcome): a missing transitive dependency yields the same
// "cannot open shared object file" text as an absent primary and is treated as
// absent, and a non-English loader locale may not match the English text and so
// falls through to Warn.
func isLibraryAbsent(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	msg := strings.ToLower(err.Error())
	// A present-but-inaccessible library is broken, not absent; keep it a Warn.
	if strings.Contains(msg, "permission denied") {
		return false
	}
	return strings.Contains(msg, "cannot open shared object file") || // Linux dlopen
		strings.Contains(msg, "no such file or directory") ||
		strings.Contains(msg, "image not found") || // macOS dyld
		strings.Contains(msg, "the specified module could not be found") // Windows LoadLibrary
}

// openVINOPlan returns the OpenVINO plan for the primary BirdNET classifier, or
// false to use ORT. The primary classifier path applies sigmoid post-processing,
// so only the BirdNET v2.4 identity is valid here; Perch (softmax) runs its own
// OpenVINO path in the Perch ModelInstance (perch_onnx.go), never through this
// primary path. The plan carries the device (CPU, GPU or GPU.<n>), logits output index, and
// the precision hint (f32 on every device for BirdNET v2.4, see openVINOPrecisionFor;
// INT8 or unrecognized weights are declined on auto and run at f32 under an explicit
// selection, see applyOpenVINOQuantizationPolicy). The weight precision is
// read from the model file name, exactly as the installed-variant load gate reads
// it, so the two cannot disagree.
//
// Backend onnx is reported before the identity check. The one exception to the
// reason order documented at OpenVINOReason is a non-v2.4 identity on a binary
// without OpenVINO: identity is reported before not built there.
func (bn *BirdNET) openVINOPlan() (plan openVINOPlan, ok bool, reason OpenVINOReason) {
	if bn.Settings.BirdNET.Backend == conf.BackendPrefONNX {
		return openVINOPlan{}, false, ovReasonBackendONNX
	}
	if bn.ModelInfo.ID != DefaultModelVersion {
		return openVINOPlan{}, false, ovReasonNotBirdNETv24
	}
	return birdnetV24OpenVINOPlan(&bn.Settings.BirdNET, detectQuantization(bn.onnxModelPath()), defaultORTAvailable)
}

// birdnetV24OpenVINOPlan returns the OpenVINO plan for a BirdNET v2.4 model file
// whose weights have the given quantization. It is shared by model init
// ((*BirdNET).openVINOPlan) and the installed-variant load gate
// (Orchestrator.primaryVariantUsable) so both apply the same policy, and both
// pass detectQuantization of the model file path. A file whose name carries no
// precision token is treated as unverified (see applyOpenVINOQuantizationPolicy);
// only a file whose name misstates its precision can still get the wrong plan.
// Under an explicit selection (cfg.Backend and cfg.OpenVINODevice, see
// openVINOSelectionExplicit) such a file runs on OpenVINO at f32 instead.
// ortAvailable answers whether ONNX Runtime is available at a configured library
// path; both callers pass the function their own ONNX Runtime check uses, so the
// plan and that check cannot disagree.
func birdnetV24OpenVINOPlan(cfg *conf.BirdNETConfig, quant Quantization, ortAvailable func(configuredPath string) bool) (plan openVINOPlan, ok bool, reason OpenVINOReason) {
	plan, ok, reason = birdnetV24BasePlan(cfg, ortAvailable)
	return applyOpenVINOQuantizationPolicy(plan, ok, reason, cfg.Backend, cfg.OpenVINODevice, quant)
}

// birdnetV24BasePlan is the device and precision plan birdnetV24OpenVINOPlan
// starts from, before the quantization policy is applied. BirdNET v2.4 is the one
// model with a live ONNX Runtime-missing case on arm64 auto (Perch, bat, v3.0 and BirdNET+
// V3.0 require ONNX Runtime first), so it takes the ONNX Runtime answer from its
// caller. It is a variable only so tests can replace it: in the default (untagged)
// build openVINOPlanWithHost always declines with ovReasonNotBuilt, which would
// leave the policy unreachable through the production entry points.
var birdnetV24BasePlan = func(cfg *conf.BirdNETConfig, ortAvailable func(configuredPath string) bool) (plan openVINOPlan, ok bool, reason OpenVINOReason) {
	return openVINOPlanWithHost(
		cfg.Backend,
		cfg.OpenVINODevice,
		DefaultModelVersion,
		birdnetLogitsOutputIndex,
		liveOVHostFacts(cfg.OpenVINOPath, ortAvailable(cfg.ONNXRuntimePath)),
	)
}

// defaultORTAvailable reports whether ONNX Runtime is available at the configured
// library path, with the probe the ONNX Runtime load gates use.
func defaultORTAvailable(configuredPath string) bool {
	return inference.CheckORTAvailability(configuredPath).Available
}

// applyOpenVINOQuantizationPolicy adjusts an OpenVINO plan for the weight
// precision of the model file, which openVINOPrecisionFor cannot see (it keys on
// the registry ID only). A plan for FP32 or FP16 weights passes through
// unchanged, and so does a decline for backend onnx or a binary without
// OpenVINO. An unverified file under an auto selection declines with
// ovReasonUnverifiedWeights even when the base plan declined for a device
// reason; under an explicit selection (see openVINOSelectionExplicit) it runs on
// OpenVINO at f32. Every other precision (INT8, or unrecognized
// because the file name carries no precision token) is unverified.
//
// INT8 BirdNET v2.4 weights overflow under OpenVINO's default f16 execution on
// the A76 CPU: every inference returns +Inf logits and the wrong top-1, so every
// analysis window is dropped as non-finite (GitHub #4423). Measured on a
// Raspberry Pi 5 (OpenVINO 2026.2, ORT 1.25.1, one thread, real soundscape
// clips), both INT8 builds (the stock BirdNET_INT8_ARM.onnx and the gallery's
// int8-arm-dfttrunc) match ONNX Runtime at f32 (confidence error ~2e-6), but ORT
// is also faster than OpenVINO f32 (143 vs ~165 ms and 77 vs 87 ms per window).
// So under an auto selection an unverified model is declined here and runs on ORT,
// which is correct for any weights. Unrecognized precision is treated like INT8
// because it may be INT8 (a renamed file); a user-supplied FP32 model named
// without an fp32 token therefore runs on ORT on auto. An explicit
// backend=openvino is honored, forced to f32 so it stays correct even if the
// registry-level policy in openVINOPrecisionFor (already f32 for BirdNET v2.4)
// ever changes.
//
// The decline also covers the GPU, where the BirdNET v2.4 plan is already f32:
// INT8 weights on the OpenVINO GPU plugin have not been validated, while ORT is
// known to be correct, so auto stays on the verified backend. On a host with
// OpenVINO but no ONNX Runtime an unverified model therefore fails to load on auto;
// selecting OpenVINO explicitly runs it on OpenVINO at f32 instead. On arm64
// with the auto backend and device, an FP32 or FP16 file reaches OpenVINO only when
// ONNX Runtime is unavailable.
func applyOpenVINOQuantizationPolicy(plan openVINOPlan, ok bool, reason OpenVINOReason, backendPref, devicePref string, quant Quantization) (outPlan openVINOPlan, outOK bool, outReason OpenVINOReason) {
	// Backend onnx and a binary without OpenVINO come first in the reason order, so
	// they pass through; any other decline of an unverified file on a backend other
	// than openvino reports the file, which is the model-specific reason.
	if quant == QuantizationFP32 || quant == QuantizationFP16 ||
		(!ok && (reason == ovReasonBackendONNX || reason == ovReasonNotBuilt)) {
		return plan, ok, reason
	}
	if !openVINOSelectionExplicit(backendPref, devicePref) {
		return openVINOPlan{}, false, ovReasonUnverifiedWeights
	}
	if !ok {
		return plan, ok, reason
	}
	plan.precision = inference.OVPrecisionF32
	return plan, true, ""
}

// shouldTryOpenVINO reports whether the OpenVINO backend is eligible for the
// primary classifier: the boolean form of openVINOPlan, dropping the plan and the
// decline reason. True only when built with the openvino tag, the model is the
// BirdNET v2.4 identity, config does not opt out, a supported device is
// available (the Intel iGPU, or the ARM A76 CPU on an explicit opt-in or when ONNX
// Runtime is unavailable; both at f32, see openVINOPrecisionFor for why BirdNET
// v2.4 never uses f16), and the model file is not INT8 or of
// unrecognized precision on the auto backend (see
// applyOpenVINOQuantizationPolicy). initializeModel calls openVINOPlan directly
// so it can also log the decline reason; this predicate keeps the eligibility
// gate independently assertable in tests.
func (bn *BirdNET) shouldTryOpenVINO() bool {
	_, ok, _ := bn.openVINOPlan()
	return ok
}

// openVINOPrecisionLabel renders an OpenVINO precision hint for logging. An empty
// hint means the backend default, which is f16 (see openVINOPrecisionFor).
func openVINOPrecisionLabel(precision string) string {
	if precision == "" {
		return "f16"
	}
	return precision
}

// openVINOEffectivePrecision maps an OpenVINO INFERENCE_PRECISION_HINT to the
// effective runtime precision label shown on the inference status card, using the
// shared Quantization vocabulary ("FP16"/"FP32"). An empty hint means the backend
// default, which is f16 (see openVINOPrecisionFor), so it maps to FP16; the
// explicit override OVPrecisionF32 (Perch v2 on the GPU, and BirdNET v2.4, the bat
// embedding model, BirdNET v3.0 and BirdNET+ v3.0 on every device) maps to FP32.
func openVINOEffectivePrecision(precisionHint string) string {
	if precisionHint == inference.OVPrecisionF32 {
		return string(QuantizationFP32)
	}
	return string(QuantizationFP16)
}

// openVINOSelectionExplicit reports whether the settings name OpenVINO explicitly:
// backend openvino, or a backend other than onnx with a concrete OpenVINO device
// (cpu, gpu or GPU.<n>). Backend auto with device auto, empty or an unrecognized
// value is not explicit, and backend onnx never is.
func openVINOSelectionExplicit(backendPref, devicePref string) bool {
	if backendPref == conf.BackendPrefOpenVINO {
		return true
	}
	return backendPref != conf.BackendPrefONNX &&
		(devicePref == conf.OVDeviceCPU || devicePref == conf.OVDeviceGPU || conf.IsOVGPUDeviceName(devicePref))
}

// initializeOpenVINOModel loads the classifier via the OpenVINO backend for an
// accepted plan (the caller planned once, so the load cannot disagree with the
// decision). On failure it returns the step that failed (ovReasonInitFailed or
// ovReasonLoadFailed) with the error; it never panics, so a missing library or
// unsupported model cannot prevent startup. The caller decides, from the
// selection, between ONNX Runtime and a refusal.
func (bn *BirdNET) initializeOpenVINOModel(plan openVINOPlan) (OpenVINOReason, error) {
	start := time.Now()
	log := GetLogger()
	settings := bn.Settings

	modelPath := bn.onnxModelPath()
	if modelPath == "" {
		return ovReasonLoadFailed, errors.Newf("OpenVINO classifier model path is empty").
			Category(errors.CategoryModelInit).
			Context("model_id", bn.ModelInfo.ID).Build()
	}
	rawPath := modelPath
	modelPath = os.ExpandEnv(modelPath)
	modelPath, err := conf.ExpandTildePath(modelPath)
	if err != nil {
		return ovReasonLoadFailed, errors.New(err).Category(errors.CategoryFileIO).Context("path", rawPath).Build()
	}

	if err := inference.InitOpenVINO(settings.BirdNET.OpenVINOPath); err != nil {
		return ovReasonInitFailed, errors.New(err).Category(errors.CategoryModelInit).
			Context("openvino_path", settings.BirdNET.OpenVINOPath).
			Timing("openvino-init", time.Since(start)).Build()
	}

	classifier, err := inference.NewOpenVINOClassifier(modelPath, inference.OpenVINOClassifierOptions{
		Labels:        settings.BirdNET.Labels,
		Threads:       settings.BirdNET.Threads,
		Device:        plan.device,
		OutputIndex:   plan.outputIndex,
		PrecisionHint: plan.precision,
	})
	if err != nil {
		return ovReasonLoadFailed, errors.New(err).Category(errors.CategoryModelInit).
			ModelContext(modelPath, bn.ModelInfo.ID).
			Timing("openvino-model-init", time.Since(start)).Build()
	}

	bn.classifier = classifier
	// Publish the concrete OpenVINO device (CPU, GPU or GPU.<n>) the classifier bound to plus
	// the live backend and effective runtime precision, so the status card reports
	// "OpenVINO" + the real compute precision (FP32 for BirdNET v2.4 on every
	// device, see openVINOPrecisionFor) and the real device rather than the
	// static ONNX file metadata.
	bn.setRuntimeInfo(plan.device, BackendOpenVINO, openVINOEffectivePrecision(plan.precision))
	log.Info("OpenVINO model initialized", append(append([]logger.Field{logger.String("model", modelPath)},
		openVINODeviceFields(plan)...),
		logger.String("precision", openVINOPrecisionLabel(plan.precision)),
		logger.Int("species", classifier.NumSpecies()),
		logger.String("init_time", time.Since(start).String()))...)
	return "", nil
}
