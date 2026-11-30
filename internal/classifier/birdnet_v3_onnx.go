// birdnet_v3_onnx.go provides BirdNET v3.0 acoustic classifier support using the
// ONNX backend. Label parsing is in birdnet_v3.go.
package classifier

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/inference"
	"github.com/tphakala/birdnet-go/internal/logger"
)

// BirdNETV3 represents a loaded BirdNET v3.0 acoustic classifier. The same type
// serves the BirdNET+ v3.0 family, which shares the architecture: the registry
// entry chosen through BirdNETV3Config.RegistryID decides identity and names.
// Implements ModelInstance. Goroutine-safe via internal mutex.
type BirdNETV3 struct {
	classifier inference.Classifier
	labels     []string
	info       ModelInfo
	mu         sync.Mutex
	// device is the compute device the classifier bound to: the OpenVINO device
	// (CPU, GPU or GPU.<n>) when the OV path succeeds, otherwise deviceCPU for the ONNX Runtime
	// CPU EP. Set once at construction; reported via RuntimeInfo().
	device string
	// backend is the live execution backend (BackendOpenVINO on the OV path, else
	// BackendONNX), and precision is the effective runtime precision (FP32 on the OV
	// path, forced by openVINOPrecisionFor to avoid the f16 numeric instability in
	// BIRDNET-GO-2H6; the weight precision detected from the model filename on the ORT
	// path). Both set once at construction; reported via RuntimeInfo().
	backend   string
	precision string
	// modelPath is the model file this instance actually loaded from (the resolved
	// path the loader built with, which after a stale-path recovery differs from the
	// configured BirdNETV3.ModelPath). Set once at construction; reported via
	// ResolvedModelPath().
	modelPath string
}

// BirdNETV3Config holds configuration for creating a BirdNET v3.0 model instance.
type BirdNETV3Config struct {
	// RegistryID selects the registry entry the instance reports (identity, names,
	// spec). Empty means RegistryIDBirdNETV3; RegistryIDBirdNETPlusV3 selects the
	// BirdNET+ v3.0 family.
	RegistryID      string
	ModelPath       string // Path to the BirdNET v3.0 ONNX model file
	LabelPath       string // Path to the BirdNET v3.0 label file
	ONNXRuntimePath string // Path to ONNX Runtime shared library
	Threads         int    // CPU threads for inference (0 = default)

	// OpenVINO opt-in, sourced from BirdNET settings. The v3.0 GPU-native model runs
	// on OpenVINO directly (its mel front-end is a Conv1d, not the STFT op that
	// blocks OpenVINO), so there is no model-variant gate; when the gate allows it
	// BirdNET v3.0 runs on OpenVINO (ARM A76 f16 CPU or Intel iGPU). Under an auto
	// selection a decline or failure falls back to ORT; under an explicit one (see
	// openVINOSelectionExplicit) NewBirdNETV3 returns an *OpenVINORefusalError and builds
	// no ORT classifier.
	Backend        string // BirdNET.Backend ("auto"/"onnx"/"openvino")
	OpenVINOPath   string // BirdNET.OpenVINOPath (libopenvino_c location)
	OpenVINODevice string // BirdNET.OpenVINODevice ("auto", "cpu", "gpu" or "GPU.<n>")
}

// registryID returns the configured registry ID, defaulting to the BirdNET v3.0 preview.
func (c *BirdNETV3Config) registryID() string {
	if c.RegistryID == "" {
		return RegistryIDBirdNETV3
	}
	return c.RegistryID
}

// isBirdNETV3Architecture reports whether a registry ID names a model that runs on
// the BirdNET v3.0 architecture: the developer preview or BirdNET+ v3.0.
func isBirdNETV3Architecture(registryID string) bool {
	return registryID == RegistryIDBirdNETV3 || registryID == RegistryIDBirdNETPlusV3
}

// NewBirdNETV3 creates a new BirdNET v3.0 (or BirdNET+ v3.0) model instance.
func NewBirdNETV3(cfg *BirdNETV3Config) (*BirdNETV3, error) {
	log := GetLogger()

	info, known := ModelRegistry[cfg.registryID()]
	if !known {
		return nil, errors.Newf("unknown model registry ID %q for the BirdNET v3.0 architecture", cfg.registryID()).
			Category(errors.CategoryModelInit).
			Build()
	}
	if !isBirdNETV3Architecture(info.ID) {
		return nil, errors.Newf("model registry ID %q is not a BirdNET v3.0 architecture model", info.ID).
			Category(errors.CategoryModelInit).
			Build()
	}

	// Load and parse labels
	labelData, err := os.ReadFile(cfg.LabelPath)
	if err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryFileIO).
			Context("label_path", cfg.LabelPath).
			Build()
	}

	labels, err := ParseBirdNETV3Labels(labelData)
	if err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryLabelLoad).
			Context("label_path", cfg.LabelPath).
			Build()
	}

	if len(labels) == 0 {
		return nil, errors.Newf("no labels parsed from %s", cfg.LabelPath).
			Category(errors.CategoryLabelLoad).
			Build()
	}

	// Initialize the ONNX Runtime up front, before attempting OpenVINO. The
	// OpenVINO path's predictions-port detection (DetectPredictionsOutput) reads the
	// model metadata through ONNX Runtime, and the ORT fallback classifier needs it
	// too; InitONNXRuntime is idempotent. Doing this here (mirroring NewBat) ensures
	// OpenVINO is not skipped when v3.0 is the first ONNX model loaded: an
	// uninitialized runtime would make DetectPredictionsOutput fail, which an auto
	// selection answers with the ORT fallback and an explicit one with a refusal.
	if err := inference.InitONNXRuntime(cfg.ONNXRuntimePath); err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryModelInit).
			Context("onnx_runtime_path", cfg.ONNXRuntimePath).
			Build()
	}

	// Prefer the OpenVINO backend when the gate allows it. With an auto selection a
	// decline or failure falls back to ORT (tryBirdNETV3OpenVINO returns a nil
	// classifier and no error); with an explicit selection it returns an
	// *OpenVINORefusalError and no ORT classifier is built. device records the compute
	// device actually bound to (the OpenVINO device on the OV path, else the ONNX
	// Runtime CPU EP).
	classifier, device, precision, err := tryBirdNETV3OpenVINO(cfg, labels)
	if err != nil {
		return nil, err
	}
	// The OpenVINO path reports the precision it actually compiled at: FP32 for v3.0,
	// which openVINOPrecisionFor forces on every device to avoid the f16 numeric
	// instability (see BIRDNET-GO-2H6). The ORT fallback overrides backend, device,
	// and precision below.
	backend := BackendOpenVINO
	if classifier == nil {
		// Create the ONNX Runtime classifier (the runtime was initialized above).
		var cerr error
		classifier, cerr = inference.NewONNXClassifier(cfg.ModelPath, inference.ONNXClassifierOptions{
			Labels:  labels,
			Threads: cfg.Threads,
		})
		if cerr != nil {
			if modelFileAbsent(cfg.ModelPath) {
				return nil, cerr // the builder reports it
			}
			return nil, errors.New(cerr).
				Category(errors.CategoryModelInit).
				Context("model_path", cfg.ModelPath).
				Context("label_count", len(labels)).
				Build()
		}
		// ONNX Runtime runs BirdNET v3.0 on the CPU execution provider, executing the
		// model file as-is: surface the weight precision detected from the filename
		// (e.g. FP16 for a *_fp16.onnx file; empty when no token).
		device = deviceCPU
		backend = BackendONNX
		precision = string(detectQuantization(cfg.ModelPath))
	}

	info.Description = fmt.Sprintf("%s acoustic classifier with %d species", info.Name, len(labels))
	info.NumSpecies = len(labels)

	log.Info(info.Name+" model initialized",
		logger.String("model_path", cfg.ModelPath),
		logger.String("backend", backend),
		logger.String("device", device),
		logger.Int("species", len(labels)))

	return &BirdNETV3{
		classifier: classifier,
		labels:     labels,
		info:       info,
		device:     device,
		backend:    backend,
		precision:  precision,
		modelPath:  cfg.ModelPath,
	}, nil
}

// tryBirdNETV3OpenVINO attempts to build an OpenVINO classifier for BirdNET v3.0
// or BirdNET+ v3.0 (whichever cfg.RegistryID names; both are forced to f32).
// It returns (classifier, device, precision, nil) on success, where device is the
// concrete OpenVINO device the classifier bound to (CPU, GPU or a concrete GPU.<n>)
// and precision is the effective runtime precision label (FP16/FP32) for the
// compiled hint. When OpenVINO is not used (gate denied, init/compile/validation
// error) the selection decides (see openVINONotUsed): auto returns
// (nil, "", "", nil) so the caller builds the ORT classifier, an explicit selection
// returns an *OpenVINORefusalError. Unlike Perch there is no model-variant filename
// gate: the v3.0 GPU-native model has no STFT op, so it compiles on OpenVINO directly.
func tryBirdNETV3OpenVINO(cfg *BirdNETV3Config, labels []string) (classifier inference.Classifier, device, precision string, err error) {
	// openVINOPlanFor gates on the build tag, backend preference, device
	// availability and, on arm64 auto, ONNX Runtime preference without needing the output port, so run it first; only read the
	// model metadata to resolve the predictions port once OpenVINO is actually in
	// play. This avoids a wasted metadata read on the common non-OpenVINO build. The
	// output index passed here is a placeholder, overwritten below once detected.
	modelID := cfg.registryID()
	plan, ok, reason := openVINOPlanFor(cfg.Backend, cfg.OpenVINODevice, modelID, cfg.OpenVINOPath, 0)
	if !ok {
		return nil, "", "", openVINONotUsed(modelID, cfg.Backend, cfg.OpenVINODevice, cfg.OpenVINODevice, reason, nil)
	}

	log := GetLogger()
	name := ModelRegistry[modelID].Name

	// Resolve the predictions output port by size (the output whose dimension equals
	// the label count). The v3.0 graph also exposes a 1280-dim embeddings output, and
	// export tooling has emitted the two outputs in both orders, so binding OpenVINO
	// to a fixed port would risk the wrong tensor. A detection failure means
	// OpenVINO cannot bind the model, which ORT does not need (it derives the port
	// internally).
	outIdx, err := inference.DetectPredictionsOutput(cfg.ModelPath, len(labels))
	if err != nil {
		return nil, "", "", openVINOStepFailed(modelID, cfg.Backend, cfg.OpenVINODevice, plan.device, ovReasonLoadFailed, err)
	}
	plan.outputIndex = outIdx

	// InitOpenVINO is idempotent: the auto/GPU plan above may already have loaded the
	// core to enumerate devices, but the explicit-CPU plan path does not, so init
	// here to cover it. A load failure means no usable OpenVINO.
	if err := inference.InitOpenVINO(cfg.OpenVINOPath); err != nil {
		return nil, "", "", openVINOStepFailed(modelID, cfg.Backend, cfg.OpenVINODevice, plan.device, ovReasonInitFailed, err)
	}

	start := time.Now()
	classifier, err = inference.NewOpenVINOClassifier(cfg.ModelPath, inference.OpenVINOClassifierOptions{
		Labels:        labels,
		Threads:       cfg.Threads,
		Device:        plan.device,
		OutputIndex:   plan.outputIndex,
		PrecisionHint: plan.precision, // openVINOPrecisionFor forces f32 for v3.0 (f16 is numerically broken; see BIRDNET-GO-2H6)
	})
	if err != nil {
		return nil, "", "", openVINOStepFailed(modelID, cfg.Backend, cfg.OpenVINODevice, plan.device, ovReasonLoadFailed, err)
	}

	log.Info(name+" model using OpenVINO backend", append(openVINODeviceFields(plan),
		logger.String("precision", openVINOPrecisionLabel(plan.precision)),
		logger.Int("species", classifier.NumSpecies()),
		logger.String("init_time", time.Since(start).String()))...)
	return classifier, plan.device, openVINOEffectivePrecision(plan.precision), nil
}

// Predict runs inference on the given audio samples. Telemetry, errors and the
// non-finite guard are tagged with the instance's own registry ID.
// Implements ModelInstance.
func (b *BirdNETV3) Predict(ctx context.Context, samples [][]float32) ([]datastore.Results, error) {
	span, _ := startPredictSpan(ctx, b.info.ID, samples)
	defer span.Finish()

	start := time.Now()

	// Guard against empty sample slice. Pre-inference rejections are tagged but not
	// counted as predictions, mirroring BirdNET.Predict.
	if len(samples) == 0 || len(samples[0]) == 0 {
		span.markErrored(errTypeEmptySample)
		return nil, errors.Newf("empty audio sample").
			Category(errors.CategoryValidation).
			Build()
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	// Guard against nil classifier (e.g., after Close() is called concurrently)
	if b.classifier == nil {
		span.markErrored(errTypeClassifierNil)
		return nil, errors.Newf("%s classifier is not initialized", b.info.Name).
			Category(errors.CategoryModelInit).
			Build()
	}

	// The classifier returns the v3.0 predictions output, which is already a
	// per-class sigmoid (multi-label, applied in-graph, values in [0,1]). Unlike
	// Perch (softmax) and BirdNET v2.4 (sigmoid), no activation is applied here:
	// re-applying sigmoid would double-squash the scores.
	scores, err := b.classifier.Predict(samples[0])
	if err != nil {
		err = errors.New(err).
			Category(errors.CategoryAudio).
			Context("model", b.info.ID).
			Build()
		recordPredictionFailure(span, b.info.ID, errTypeInvokeFailed, start, err)
		return nil, err
	}

	// The in-graph sigmoid bounds every finite score to [0,1]; a NaN or Inf here
	// is a backend fault (see newNonFiniteScoreError) and must not become a
	// detection.
	if idx := firstNonFinite(scores); idx != noNonFiniteScore {
		err = newNonFiniteScoreError(nonFiniteScore{modelID: b.info.ID, index: idx, count: len(scores)}, b.RuntimeInfo)
		recordPredictionFailure(span, b.info.ID, errTypeNonFiniteLogits, start, err)
		return nil, err
	}

	// Pair labels with predictions
	results, err := pairLabelsAndConfidence(b.labels, scores)
	if err != nil {
		recordPredictionFailure(span, b.info.ID, errTypeLabelMismatch, start, err)
		return nil, err
	}

	// Success: Finish records the single prediction because the span is not errored.
	topResults := getTopKResults(results, defaultTopKResults)
	recordPredictionSuccess(span, len(topResults), start)

	return topResults, nil
}

// Spec returns the audio requirements for BirdNET v3.0.
func (b *BirdNETV3) Spec() ModelSpec { return b.info.Spec }

// ModelID returns the unique model identifier.
func (b *BirdNETV3) ModelID() string { return b.info.ID }

// ModelName returns the human-readable model name.
func (b *BirdNETV3) ModelName() string { return b.info.Name }

// ModelVersion returns the model version string.
func (b *BirdNETV3) ModelVersion() string { return "V3.0" }

// NumSpecies returns the number of species.
func (b *BirdNETV3) NumSpecies() int { return len(b.labels) }

// Labels returns a copy of the species labels to prevent mutation of internal state.
func (b *BirdNETV3) Labels() []string {
	out := make([]string, len(b.labels))
	copy(out, b.labels)
	return out
}

// RuntimeInfo returns the device, backend, and effective precision the BirdNET
// v3.0 classifier bound to at construction: the OpenVINO device on the OV path
// (else "CPU"); BackendOpenVINO on the OV path (else BackendONNX); FP32 on the OV
// path (forced by openVINOPrecisionFor to avoid the f16 numeric instability in
// BIRDNET-GO-2H6) or the weight precision detected from the model filename on the ORT
// path. All three are set once and never mutated, so no lock is needed. Implements
// ModelInstance.
func (b *BirdNETV3) RuntimeInfo() (device, backend, precision string) {
	return b.device, b.backend, b.precision
}

// ResolvedModelPath returns the model file this BirdNET v3.0 instance loaded from.
// Fixed at construction, so the read needs no lock. Implements ModelInstance.
func (b *BirdNETV3) ResolvedModelPath() string { return b.modelPath }

// Close releases resources held by the BirdNET v3.0 model.
func (b *BirdNETV3) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.classifier != nil {
		b.classifier.Close()
		b.classifier = nil
	}
	return nil
}
