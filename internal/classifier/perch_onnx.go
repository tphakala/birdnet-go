// perch_onnx.go provides Perch v2 model support using the ONNX backend.
package classifier

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/inference"
	"github.com/tphakala/birdnet-go/internal/logger"
)

// perchLogitsOutputIndex is the output port index of the Perch v2 species logits.
// Perch v2 is a multi-output graph: embedding[1536] at index 0, then
// spatial_embedding, spectrogram, and the label logits[14795] at index 3. This
// matches the ORT path's LogitsIndex for Perch (internal/inference/onnx
// detection.go). If a future Perch graph reorders its outputs, the OpenVINO
// classifier's NumClasses-vs-label-count check (NewOpenVINOClassifier) catches the
// mismatch at load and falls back to ORT, so a stale index degrades safely rather
// than silently returning the wrong tensor.
const perchLogitsOutputIndex = 3

// Perch represents a loaded Google Perch v2 model.
// Implements ModelInstance. Goroutine-safe via internal mutex.
type Perch struct {
	classifier inference.Classifier
	labels     []string
	info       ModelInfo
	mu         sync.Mutex
	// device is the compute device the classifier bound to: the OpenVINO device
	// (CPU, GPU or GPU.<n>) when the OV path succeeds, otherwise deviceCPU for the ONNX
	// Runtime CPU EP. Set once at construction; reported via RuntimeInfo().
	device string
	// backend is the live execution backend (BackendOpenVINO on the OV path, else
	// BackendONNX), and precision is the effective runtime precision (on the OV
	// path the compiled INFERENCE_PRECISION_HINT per openVINOPrecisionFor: FP32 on
	// the GPU, FP16 on the CPU; on the ORT path the weight precision detected from
	// the model filename, e.g. INT8 for perch_v2_int8_arm.onnx). Both set once at
	// construction; reported via RuntimeInfo().
	backend   string
	precision string
	// modelPath is the model file this instance actually loaded from (the resolved
	// path the loader built with, which after a stale-path recovery differs from the
	// configured Perch.ModelPath). Set once at construction; reported via
	// ResolvedModelPath().
	modelPath string
	// calibrated and restLogit carry the slice score calibration found at
	// construction (see perchScoreCalibration). When calibrated is false (the full
	// model, or a slice the catalog does not know) Predict uses the plain softmax.
	// Both are set once and never mutated, so reads under p.mu need no extra sync.
	calibrated bool
	restLogit  float64
}

// PerchConfig holds configuration for creating a Perch model instance.
type PerchConfig struct {
	ModelPath       string // Path to the Perch v2 ONNX model file
	LabelPath       string // Path to the Perch v2 label file
	ONNXRuntimePath string // Path to ONNX Runtime shared library
	Threads         int    // CPU threads for inference (0 = default)

	// OpenVINO opt-in, sourced from BirdNET settings. When the configured model is
	// the no_dft Perch variant and the gate allows it, Perch runs on OpenVINO
	// (ARM A76 f16 CPU or Intel iGPU). Under an auto selection a decline or failure
	// falls back to ORT; under an explicit one (see openVINOSelectionExplicit) NewPerch
	// returns an *OpenVINORefusalError and builds no ORT instance.
	Backend        string // BirdNET.Backend ("auto"/"onnx"/"openvino")
	OpenVINOPath   string // BirdNET.OpenVINOPath (libopenvino_c location)
	OpenVINODevice string // BirdNET.OpenVINODevice ("auto", "cpu", "gpu" or "GPU.<n>")
}

// NewPerch creates a new Perch v2 model instance.
func NewPerch(cfg *PerchConfig) (*Perch, error) {
	log := GetLogger()

	// Load and parse labels
	labelData, err := os.ReadFile(cfg.LabelPath)
	if err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryFileIO).
			Context("label_path", cfg.LabelPath).
			Build()
	}

	labels, err := ParsePerchLabels(labelData)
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

	// Prefer the OpenVINO backend when eligible (Perch no_dft model + gate). With an
	// auto selection a decline or failure falls back to ORT (tryPerchOpenVINO
	// returns a nil classifier and no error); with an explicit selection it returns
	// an *OpenVINORefusalError and no ORT instance is built. device records the compute
	// device actually bound to (the OpenVINO device on the OV path, else the ONNX
	// Runtime CPU EP).
	classifier, device, precisionHint, err := tryPerchOpenVINO(cfg, labels)
	if err != nil {
		return nil, err
	}
	// On the OV path the effective runtime precision follows the compiled
	// INFERENCE_PRECISION_HINT (f32 on the GPU per openVINOPrecisionFor, else the
	// f16 default). The ORT path overrides both below.
	backend := BackendOpenVINO
	precision := openVINOEffectivePrecision(precisionHint)
	if classifier == nil {
		// Initialize ONNX Runtime
		if err := inference.InitONNXRuntime(cfg.ONNXRuntimePath); err != nil {
			return nil, errors.New(err).
				Category(errors.CategoryModelInit).
				Context("onnx_runtime_path", cfg.ONNXRuntimePath).
				Build()
		}

		// Create ONNX classifier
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
		// ONNX Runtime currently runs Perch on the CPU execution provider, executing
		// the model file as-is: surface the weight precision detected from the
		// filename (e.g. INT8 for perch_v2_int8_arm.onnx; empty when no token).
		device = deviceCPU
		backend = BackendONNX
		precision = string(detectQuantization(cfg.ModelPath))
	}

	calibrated, restLogit := resolvePerchCalibration(labelData, labels, cfg.ModelPath)

	info := ModelInfo{
		ID:          RegistryIDPerchV2,
		Name:        ModelNamePerchV2,
		Description: fmt.Sprintf("Perch v2 model with %d species", len(labels)),
		Spec:        ModelSpec{SampleRate: 32000, ClipLength: 5 * time.Second},
		NumSpecies:  len(labels),
	}

	log.Info("Perch v2 model initialized",
		logger.String("model_path", cfg.ModelPath),
		logger.Int("species", len(labels)))

	return &Perch{
		classifier: classifier,
		labels:     labels,
		info:       info,
		device:     device,
		backend:    backend,
		precision:  precision,
		modelPath:  cfg.ModelPath,
		calibrated: calibrated,
		restLogit:  restLogit,
	}, nil
}

// resolvePerchCalibration looks up the score calibration for the labels a Perch
// build parsed, logs the outcome once, and returns what the instance stores: whether
// Predict applies the rest term, and its rest logit.
func resolvePerchCalibration(labelData []byte, labels []string, modelPath string) (calibrated bool, restLogit float64) {
	c := perchScoreCalibration(labelData, labels, modelPath)
	logPerchCalibration(GetLogger(), c, len(labels))
	return c.status == perchCalibrationApplied, c.calibration.RestLogit
}

// logPerchCalibration reports once per build how the loaded labels were scored:
// the calibration that applies to a catalog regional slice, or a warning for a
// slice-sized label set the catalog does not know. The full model logs nothing.
func logPerchCalibration(log logger.Logger, c perchCalibrationLookup, labelCount int) {
	switch c.status {
	case perchCalibrationApplied:
		log.Info("Perch v2 score calibration applied",
			logger.String("variant", c.variantID),
			logger.Float64("rest_logit", c.calibration.RestLogit),
			logger.String("method", c.calibration.Method))
	case perchCalibrationUnknownLabels:
		log.Warn("Perch v2 labels match no catalog Perch model; scores are normalized over the loaded labels only and run higher than the full model's",
			logger.Int("species", labelCount),
			logger.String("labels_sha256", c.labelsSHA256))
	case perchCalibrationFullModel:
		// The full model needs no calibration.
	}
}

// perchOpenVINOPlan decides whether Perch v2 may run on OpenVINO. The reasons
// follow the fixed order (see OpenVINOReason): backend onnx, a binary without
// OpenVINO (available is false), the stock model file, then the device plan. The
// file check reads only the path, so it loads no library and runs no probe.
func perchOpenVINOPlan(cfg *PerchConfig, available bool) (plan openVINOPlan, ok bool, reason OpenVINOReason) {
	switch {
	case cfg.Backend == conf.BackendPrefONNX:
		return openVINOPlan{}, false, ovReasonBackendONNX
	case !available:
		return openVINOPlan{}, false, ovReasonNotBuilt
	case !isPerchNoDFT(cfg.ModelPath):
		return openVINOPlan{}, false, ovReasonNotPerchNoDFT
	}
	return openVINOPlanFor(cfg.Backend, cfg.OpenVINODevice, RegistryIDPerchV2, cfg.OpenVINOPath, perchLogitsOutputIndex)
}

// tryPerchOpenVINO attempts to build an OpenVINO classifier for Perch v2. It
// returns (classifier, device, precisionHint, nil) on success, where device is the
// concrete OpenVINO device the classifier bound to (CPU, GPU or a concrete GPU.<n>)
// and precisionHint is the INFERENCE_PRECISION_HINT the model was compiled with
// ("" = backend f16 default). When OpenVINO is not used (ineligible model, gate
// denied, init/compile/validation error) the selection decides (see
// openVINONotUsed): auto returns (nil, "", "", nil) so the caller builds the ORT
// instance, an explicit selection returns an *OpenVINORefusalError. OV is only attempted
// for the no_dft model variant, since the stock perch_v2.onnx cannot compile on
// OpenVINO (a dynamic-rank DFT op); perchOpenVINOPlan makes that decision and names
// the reason. The compile requests GPU large allocations, which the backend applies
// only on a GPU device.
func tryPerchOpenVINO(cfg *PerchConfig, labels []string) (classifier inference.Classifier, device, precisionHint string, err error) {
	plan, ok, reason := perchOpenVINOPlan(cfg, openvinoBackendAvailable)
	if !ok {
		return nil, "", "", openVINONotUsed(RegistryIDPerchV2, cfg.Backend, cfg.OpenVINODevice, cfg.OpenVINODevice, reason, nil)
	}

	log := GetLogger()
	// InitOpenVINO is idempotent: the auto/GPU plan above may already have loaded the
	// core to enumerate devices, but the explicit-CPU plan path does not, so init
	// here to cover it. A load failure means no usable OpenVINO.
	if err := inference.InitOpenVINO(cfg.OpenVINOPath); err != nil {
		return nil, "", "", openVINOStepFailed(RegistryIDPerchV2, cfg.Backend, cfg.OpenVINODevice, plan.device, ovReasonInitFailed, err)
	}

	// Opening a missing file would report an OpenVINO read error beside the builder's
	// report of the same cause. The step fails as it would have, with a cause that is
	// not reported here.
	if modelFileAbsent(cfg.ModelPath) {
		return nil, "", "", openVINOStepFailed(RegistryIDPerchV2, cfg.Backend, cfg.OpenVINODevice, plan.device, ovReasonLoadFailed, errModelFileMissing)
	}

	start := time.Now()
	classifier, err = inference.NewOpenVINOClassifier(cfg.ModelPath, inference.OpenVINOClassifierOptions{
		Labels:        labels,
		Threads:       cfg.Threads,
		Device:        plan.device,
		OutputIndex:   plan.outputIndex,
		PrecisionHint: plan.precision, // f32 on the GPU (f16 returns NaN on Intel Arc), else the f16 default
		// Needed on some Intel GPUs (GitHub #5281); see ov.Options.LargeAllocations.
		LargeAllocations: true,
	})
	if err != nil {
		return nil, "", "", openVINOStepFailed(RegistryIDPerchV2, cfg.Backend, cfg.OpenVINODevice, plan.device, ovReasonLoadFailed, err)
	}

	log.Info("Perch v2 model using OpenVINO backend", append(openVINODeviceFields(plan),
		logger.String("precision", openVINOPrecisionLabel(plan.precision)),
		logger.Int("species", classifier.NumSpecies()),
		logger.String("init_time", time.Since(start).String()))...)
	return classifier, plan.device, plan.precision, nil
}

// isPerchNoDFT reports whether the model file is the OpenVINO-compatible Perch
// no_dft variant. The model gallery does not yet ship a distinct identity for it,
// so it is detected by filename (contains "no_dft" or "no-dft").
func isPerchNoDFT(modelPath string) bool {
	base := strings.ToLower(filepath.Base(modelPath))
	return strings.Contains(base, "no_dft") || strings.Contains(base, "no-dft")
}

// Predict runs inference on the given audio samples and returns the top-K scored
// labels. Scores are a softmax over the logits; for a catalog regional slice the
// softmax includes the slice's rest term, which puts its scores on the full
// model's scale (see perchSoftmaxWithRest). Implements ModelInstance.
func (p *Perch) Predict(ctx context.Context, samples [][]float32) ([]datastore.Results, error) {
	span, _ := startPredictSpan(ctx, RegistryIDPerchV2, samples)
	defer span.Finish()

	start := time.Now()

	// Guard against empty sample slice. Pre-inference rejections are tagged but
	// not counted as predictions, mirroring BirdNET.Predict.
	if len(samples) == 0 || len(samples[0]) == 0 {
		span.markErrored(errTypeEmptySample)
		return nil, errors.Newf("empty audio sample").
			Category(errors.CategoryValidation).
			Build()
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	// Guard against nil classifier (e.g., after Close() is called concurrently)
	if p.classifier == nil {
		span.markErrored(errTypeClassifierNil)
		return nil, errors.Newf("Perch classifier is not initialized").
			Category(errors.CategoryModelInit).
			Build()
	}

	rawLogits, err := p.classifier.Predict(samples[0])
	if err != nil {
		err = errors.New(err).
			Category(errors.CategoryAudio).
			Context("model", RegistryIDPerchV2).
			Build()
		recordPredictionFailure(span, RegistryIDPerchV2, errTypeInvokeFailed, start, err)
		return nil, err
	}

	// Reject non-finite logits before softmax: a single NaN or +Inf poisons every
	// score (the running max and the normalising sum both turn NaN), and a NaN
	// confidence compares false against every threshold downstream, so instead of
	// being dropped it would be promoted to a detection for whichever labels
	// happen to sort first. Fail the window so the backend fault is counted and
	// logged rather than turned into bogus detections.
	if idx := firstNonFinite(rawLogits); idx != noNonFiniteScore {
		err = newNonFiniteScoreError(nonFiniteScore{modelID: RegistryIDPerchV2, index: idx, count: len(rawLogits)}, p.RuntimeInfo)
		recordPredictionFailure(span, RegistryIDPerchV2, errTypeNonFiniteLogits, start, err)
		return nil, err
	}

	// Apply softmax to normalize raw logits into probabilities (0.0-1.0).
	// The inference.Classifier interface returns pre-activation logits;
	// BirdNET applies sigmoid in its own Predict path, Perch needs softmax.
	// A regional slice only sees its own classes, so its plain softmax would score
	// every class higher than the full model does; the rest term puts the dropped
	// classes back into the denominator. The full model, and a slice the catalog
	// does not know, keep the plain softmax.
	var predictions []float32
	if p.calibrated {
		predictions = perchSoftmaxWithRest(rawLogits, p.restLogit)
	} else {
		predictions = perchSoftmax(rawLogits)
	}

	// Pair labels with predictions
	results, err := pairLabelsAndConfidence(p.labels, predictions)
	if err != nil {
		recordPredictionFailure(span, RegistryIDPerchV2, errTypeLabelMismatch, start, err)
		return nil, err
	}

	// Success: Finish records the single prediction because the span is not errored.
	topResults := getTopKResults(results, defaultTopKResults)
	recordPredictionSuccess(span, len(topResults), start)

	return topResults, nil
}

// Spec returns the audio requirements for Perch v2.
func (p *Perch) Spec() ModelSpec { return p.info.Spec }

// ModelID returns the unique model identifier.
func (p *Perch) ModelID() string { return p.info.ID }

// ModelName returns the human-readable model name.
func (p *Perch) ModelName() string { return p.info.Name }

// ModelVersion returns the model version string.
func (p *Perch) ModelVersion() string { return "Perch V2" }

// NumSpecies returns the number of species.
func (p *Perch) NumSpecies() int { return len(p.labels) }

// Labels returns a copy of the species labels to prevent mutation of internal state.
func (p *Perch) Labels() []string {
	out := make([]string, len(p.labels))
	copy(out, p.labels)
	return out
}

// RuntimeInfo returns the device, backend, and effective precision the Perch
// classifier bound to at construction: the OpenVINO device on the OV path (else
// "CPU"); BackendOpenVINO on the OV path (else BackendONNX); the compiled
// OpenVINO precision on the OV path (FP32 on the GPU, FP16 on the CPU) or the
// weight precision detected from the model filename on the ORT path (e.g. INT8
// for perch_v2_int8_arm.onnx, empty when no token). All three are set once and
// never mutated, so no lock is needed. Implements ModelInstance.
func (p *Perch) RuntimeInfo() (device, backend, precision string) {
	return p.device, p.backend, p.precision
}

// ResolvedModelPath returns the model file this Perch instance loaded from. Fixed
// at construction, so the read needs no lock. Implements ModelInstance.
func (p *Perch) ResolvedModelPath() string { return p.modelPath }

// Close releases resources held by the Perch model.
func (p *Perch) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.classifier != nil {
		p.classifier.Close()
		p.classifier = nil
	}
	return nil
}

// perchSoftmax normalizes raw logits into probabilities via the softmax function.
func perchSoftmax(logits []float32) []float32 {
	if len(logits) == 0 {
		return logits
	}
	result := make([]float32, len(logits))
	maxVal := logits[0]
	for _, v := range logits[1:] {
		if v > maxVal {
			maxVal = v
		}
	}
	var sum float32
	for i, v := range logits {
		result[i] = float32(math.Exp(float64(v - maxVal)))
		sum += result[i]
	}
	for i := range result {
		result[i] /= sum
	}
	return result
}

// perchSoftmaxWithRest is the softmax of a regional slice with one extra class, the
// "rest", whose logit stands for the log-sum-exp of the classes the slice dropped:
// score_i = exp(z_i) / (sum_kept exp(z_j) + exp(rest)). It puts a slice's scores on
// the full model's scale, and since every score shares the denominator the ranking
// is that of perchSoftmax. Sums are in float64 and shifted by max(max(logits), rest)
// so neither a large logit nor a large rest can overflow. rest must be finite.
func perchSoftmaxWithRest(logits []float32, rest float64) []float32 {
	if len(logits) == 0 {
		return []float32{}
	}
	shift := rest
	for _, v := range logits {
		shift = math.Max(shift, float64(v))
	}
	exps := make([]float64, len(logits))
	sum := math.Exp(rest - shift)
	for i, v := range logits {
		exps[i] = math.Exp(float64(v) - shift)
		sum += exps[i]
	}
	result := make([]float32, len(logits))
	for i, e := range exps {
		result[i] = float32(e / sum)
	}
	return result
}
