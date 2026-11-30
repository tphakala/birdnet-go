package inference

import (
	"slices"
	"sync"
	"sync/atomic"

	"github.com/tphakala/birdnet-go/internal/errors"
	ov "github.com/tphakala/birdnet-go/internal/inference/openvino"
	"github.com/tphakala/birdnet-go/internal/logger"
)

var (
	ovInitMu      sync.Mutex
	ovInitialized bool
	// ovInitPath is the library path the loaded core really came from (the
	// resolved path, or ov.DefaultLibraryName for a default-name load), recorded
	// by InitOpenVINO so every probe describes the library this process loaded
	// and the probe child never rediscovers one. Guarded by ovInitMu.
	ovInitPath string
)

// Seams for the OpenVINO loader, replaced in tests.
//
//nolint:gochecknoglobals // test seams
var (
	ovInit             = ov.InitOV
	ovLoadedLibrary    = ov.LoadedLibraryPath
	ovLoadedConfigured = ov.LoadedLibraryConfigured
)

// ovActiveClassifiers counts OpenVINO classifiers currently serving inference.
// It is NOT the same as ovInitialized: the device planner loads the OpenVINO core
// (setting ovInitialized) merely to enumerate devices, even on a host that then
// does not use OpenVINO. Diagnostics must report "OpenVINO active" only when a
// classifier is actually running on it, so they read this counter, not the
// core-loaded flag.
var ovActiveClassifiers atomic.Int64

// OpenVINO device names accepted by OpenVINOClassifierOptions.Device. They are
// the device strings the OpenVINO backend expects ("CPU", "GPU"); a concrete
// "GPU.<n>" name (see OpenVINOIsGPUDevice) is accepted as well.
const (
	OVDeviceCPU = ov.DeviceCPU
	OVDeviceGPU = ov.DeviceGPU
)

// OpenVINOIsGPUDevice reports whether an enumerated OpenVINO device name is a GPU:
// the bare "GPU" or a concrete "GPU.<n>".
func OpenVINOIsGPUDevice(name string) bool { return ov.IsGPUDevice(name) }

// OpenVINOGPUFault reports whether the process-wide OpenVINO GPU fault latch is
// set and, if so, the error that tripped it. The latch is set by a fatal OpenCL
// error or a streak of GPU inference failures, is never cleared, and makes every
// call on a GPU classifier fail fast with an error wrapping ov.ErrGPUDeviceFault.
// Only a process restart clears it. Without the openvino build tag it is always
// false.
func OpenVINOGPUFault() (faulted bool, cause error) { return ov.GPUFault() }

// ErrOpenVINOGPUFault is the sentinel every error returned for a failed OpenVINO
// GPU wraps: the fatal error that tripped the fault latch and every later call
// that failed fast because of it. Match it with errors.Is.
var ErrOpenVINOGPUFault = ov.ErrGPUDeviceFault

// ovGPUFaultLogged makes the GPU fault ERROR log fire once per process.
var ovGPUFaultLogged atomic.Bool

// ovGPUFaultObserver is the registered fault observer, or nil.
var ovGPUFaultObserver atomic.Pointer[func()]

// RegisterOpenVINOGPUFaultObserver registers fn to be told that the OpenVINO GPU
// fault latch tripped, and returns a function that unregisters it. The newest
// registration wins; the returned function clears only its own registration, so
// a stale unregister leaves a newer observer in place.
//
// fn is called at most once per process, from the goroutine whose call first
// returned the fault, possibly while that goroutine holds inference or
// orchestrator locks. It must not block: a leaf mutex held only for flag
// updates is fine.
func RegisterOpenVINOGPUFaultObserver(fn func()) (unregister func()) {
	p := &fn
	ovGPUFaultObserver.Store(p)
	return func() { ovGPUFaultObserver.CompareAndSwap(p, nil) }
}

// logOVGPUFaultOnce logs one ERROR the first time an OpenVINO classifier call
// returns an error wrapping ov.ErrGPUDeviceFault, tells the registered fault
// observer (if any) once, and returns err unchanged.
// Later failures of the models still on the GPU are reported by the existing
// inference failure accounting, not logged again here.
func logOVGPUFaultOnce(err error) error {
	if err == nil || !errors.Is(err, ov.ErrGPUDeviceFault) {
		return err
	}
	if !ovGPUFaultLogged.CompareAndSwap(false, true) {
		return err
	}
	_, cause := ov.GPUFault()
	logger.Global().Module("inference").Error(
		"OpenVINO GPU failed; GPU inference is stopped until restart, and models on the OpenVINO GPU fail until BirdNET-Go restarts or the OpenVINO device is set to CPU, unless an auto selection moves them to the CPU",
		logger.Error(cause))
	if obs := ovGPUFaultObserver.Load(); obs != nil && *obs != nil {
		(*obs)()
	}
	return err
}

// ovLargeAllocationsLogged makes the large allocations INFO log fire once per process.
var ovLargeAllocationsLogged atomic.Bool

// logOVLargeAllocationsUnsupportedOnce logs one INFO the first time it observes
// that the bound OpenVINO library rejected GPU_ENABLE_LARGE_ALLOCATIONS.
func logOVLargeAllocationsUnsupportedOnce() {
	if !ov.GPULargeAllocationsUnsupported() || !ovLargeAllocationsLogged.CompareAndSwap(false, true) {
		return
	}
	logger.Global().Module("inference").Info(
		"OpenVINO library rejects GPU_ENABLE_LARGE_ALLOCATIONS; GPU models that request it compile without it")
}

// OVPrecisionF32 is the INFERENCE_PRECISION_HINT for full f32 inference, used to
// override the f16 default where the GPU plugin miscompiles a model at f16.
const OVPrecisionF32 = ov.PrecisionF32

// OpenVINOClassifierOptions configures the OpenVINO species classifier.
type OpenVINOClassifierOptions struct {
	Labels        []string // species labels; required (validated against model output)
	Threads       int      // INFERENCE_NUM_THREADS; 0 = OpenVINO auto-tune (CPU only)
	PrecisionHint string   // INFERENCE_PRECISION_HINT; "" defaults to f16
	Device        string   // ov.DeviceCPU (default), ov.DeviceGPU or a concrete "GPU.<n>"
	OutputIndex   int      // logits output port index; 0 default, 3 for Perch v2
	// LargeAllocations requests GPU_ENABLE_LARGE_ALLOCATIONS on a GPU device only;
	// see ov.Options.LargeAllocations.
	LargeAllocations bool
}

type openvinoClassifier struct {
	c          ov.Classifier
	numSpecies int
}

// NewOpenVINOClassifier creates a Classifier backed by the native OpenVINO
// backend. InitOpenVINO must be called first; if the OpenVINO core is not
// initialized (or the backend is not compiled in), construction returns
// ov.ErrOpenVINOUnavailable, which the caller turns into an ONNX Runtime fallback or a refusal.
//
//nolint:gocritic // hugeParam: options are built once per model load
func NewOpenVINOClassifier(modelPath string, opts OpenVINOClassifierOptions) (Classifier, error) {
	if len(opts.Labels) == 0 {
		return nil, errors.Newf("OpenVINO classifier requires labels").Build()
	}
	prec := opts.PrecisionHint
	if prec == "" {
		prec = ov.DefaultPrecisionHint
	}
	threads := max(opts.Threads, 0)
	c, err := ov.NewClassifier(modelPath, ov.Options{
		PrecisionHint:    prec,
		Threads:          threads,
		Device:           opts.Device,
		OutputIndex:      opts.OutputIndex,
		LargeAllocations: opts.LargeAllocations,
	})
	logOVLargeAllocationsUnsupportedOnce()
	if err != nil {
		return nil, logOVGPUFaultOnce(err)
	}
	// Validate the model's real output dimension against the label count. The OV
	// backend reports NumClasses from the compiled model (not the label list), so
	// a mismatch is a genuine model/label inconsistency: reject it and let the
	// caller decide on ONNX Runtime. (Issue #1112: when numSpecies was len(labels) this
	// check was tautological and could never catch a wrong model or label file.)
	if n := c.NumClasses(); n != len(opts.Labels) {
		_ = c.Close()
		return nil, errors.Newf("OpenVINO model output dimension %d does not match label count %d", n, len(opts.Labels)).
			Category(errors.CategoryValidation).Build()
	}
	ovActiveClassifiers.Add(1)
	return &openvinoClassifier{c: c, numSpecies: c.NumClasses()}, nil
}

// OpenVINOHasDevice reports whether the named OpenVINO device (e.g. ov.DeviceGPU)
// is available. A GPU request matches by class: any enumerated "GPU" or "GPU.<n>"
// satisfies it, because a host with several GPUs lists only the indexed names.
// Other names must match exactly. It returns false on any error (backend not
// compiled in, core not initialized, or query failure), so callers can use it as
// a plain gate.
//
// It never enumerates devices in-process: ov_core_get_available_devices walks
// the vendor driver stack, and a fault there aborts the whole process (issue
// #4236). When the out-of-process probe has completed, its cached result
// answers. While a probe is in flight, and before any probe has run, it answers
// false. The GPU device planner runs the probe before building a classifier; a
// host that loaded the core without it (the explicit-CPU plan path) reads false
// here until EnsureOpenVINOProbe fills the cache.
func OpenVINOHasDevice(name string) bool {
	devs, status, err := cachedOVProbeDevices()
	if status != ovProbeCached {
		return false
	}
	if err != nil {
		return false
	}
	if name == OVDeviceGPU {
		return slices.ContainsFunc(devs, OpenVINOIsGPUDevice)
	}
	return slices.Contains(devs, name)
}

// EnsureOpenVINOProbe runs the out-of-process device probe for the library the
// loaded OpenVINO core came from, unless a probe verdict for it is already
// cached or a probe of it timed out recently, so later OpenVINOHasDevice calls
// answer from the probe. It is a no-op when this build has no OpenVINO backend or
// the core is not loaded (then no device is available anyway). It blocks while a
// probe child runs, at most the probe timeout plus a short wait for the child's
// output pipes per child unless it cannot be killed, so call it off request paths.
// A caller that joined a run which recorded neither a verdict nor a timeout goes
// round again, with its own child or one another caller started, so with several
// callers it can wait through several runs. The wait can also recur: after a
// timeout the next call past the cooldown probes again, after any other unrecorded
// failure the next call does. A failed probe degrades to "no device", as in device
// planning.
func EnsureOpenVINOProbe() {
	if !ov.Supported {
		return
	}
	ovInitMu.Lock()
	initialized, path := ovInitialized, ovInitPath
	ovInitMu.Unlock()
	if !initialized {
		return
	}
	if _, err := OpenVINOProbeDevices(path); err != nil {
		logOVProbeFailure(path, err)
	}
}

// ovProbeFailureWarned records the library paths whose probe failure has been
// logged at WARN (value: struct{}), so a failing probe is diagnosable from the
// log without a WARN line per call (a cached probe failure is returned to every
// caller, and a timeout to every caller in its cooldown).
//
//nolint:gochecknoglobals // process-wide once-per-path log guard
var ovProbeFailureWarned sync.Map

// logOVProbeFailure logs a failed device probe for libraryPath: WARN the first
// time for that path, DEBUG after. The error names the cause (a crashed child
// with its stderr excerpt, a timeout, or a missing completion marker).
func logOVProbeFailure(libraryPath string, err error) {
	log := logger.Global().Module("inference")
	if _, seen := ovProbeFailureWarned.LoadOrStore(libraryPath, struct{}{}); seen {
		log.Debug("OpenVINO device probe failed again",
			logger.String("library_path", libraryPath), logger.Error(err))
		return
	}
	log.Warn("OpenVINO device probe failed; treating the GPU as unavailable",
		logger.String("library_path", libraryPath), logger.Error(err))
}

func (c *openvinoClassifier) Predict(samples []float32) ([]float32, error) {
	if c.c == nil {
		return nil, ov.ErrOpenVINOUnavailable
	}
	out, err := c.c.PredictRaw(samples)
	return out, logOVGPUFaultOnce(err)
}

func (c *openvinoClassifier) NumSpecies() int { return c.numSpecies }

func (c *openvinoClassifier) Close() {
	if c.c != nil {
		_ = c.c.Close()
		c.c = nil
		ovActiveClassifiers.Add(-1)
	}
}

// OpenVINOEmbeddingExtractorOptions configures an OpenVINO-backed embedding
// extractor. Unlike OpenVINOClassifierOptions it carries no label list: the
// extractor reads a single non-logits output port (the embedding vector) and is
// validated against the consumer's expected embedding dimension rather than a
// species label count.
type OpenVINOEmbeddingExtractorOptions struct {
	Threads       int    // INFERENCE_NUM_THREADS; 0 = OpenVINO auto-tune (CPU only)
	PrecisionHint string // INFERENCE_PRECISION_HINT; "" defaults to f16
	Device        string // ov.DeviceCPU (default), ov.DeviceGPU or a concrete "GPU.<n>"
	OutputIndex   int    // embedding output port index (e.g. 1 for birdnet-v24-embeddings)
	ExpectedDim   int    // required embedding element count; validated against the model
}

// openvinoEmbeddingExtractor adapts a single-output ov.Classifier bound to a
// model's embedding port into an EmbeddingExtractor. The bat pipeline consumes
// only the embedding vector (the embedding model's logits are discarded), so the
// underlying classifier is compiled to read just the embedding output port. It is
// NOT goroutine-safe; callers serialize access.
type openvinoEmbeddingExtractor struct {
	c   ov.Classifier
	dim int
}

// NewOpenVINOEmbeddingExtractor creates an EmbeddingExtractor backed by the native
// OpenVINO backend that reads a model's embedding output port (opts.OutputIndex).
// InitOpenVINO must be called first; if the OpenVINO core is not initialized (or the
// backend is not compiled in), construction returns ov.ErrOpenVINOUnavailable, which
// the caller turns into an ONNX Runtime fallback or a refusal. The compiled embedding port's element count
// is validated against opts.ExpectedDim (the consumer's required embedding dimension):
// a mismatch (a wrong OutputIndex or an unexpected model) is rejected so the caller
// decides on ONNX Runtime rather than feeding a malformed embedding downstream.
func NewOpenVINOEmbeddingExtractor(modelPath string, opts OpenVINOEmbeddingExtractorOptions) (EmbeddingExtractor, error) {
	if opts.ExpectedDim <= 0 {
		return nil, errors.Newf("OpenVINO embedding extractor requires a positive ExpectedDim").
			Category(errors.CategoryValidation).Build()
	}
	prec := opts.PrecisionHint
	if prec == "" {
		prec = ov.DefaultPrecisionHint
	}
	threads := max(opts.Threads, 0)
	c, err := ov.NewClassifier(modelPath, ov.Options{
		PrecisionHint: prec,
		Threads:       threads,
		Device:        opts.Device,
		OutputIndex:   opts.OutputIndex,
	})
	if err != nil {
		return nil, logOVGPUFaultOnce(err)
	}
	// Validate the compiled embedding port dimension against the consumer's expected
	// embedding size (the bat classifier's input dim). The OV backend reports
	// NumClasses from the selected output port of the compiled model, so a mismatch is
	// a genuine model/port inconsistency: reject it and let the caller decide on ONNX Runtime.
	if n := c.NumClasses(); n != opts.ExpectedDim {
		_ = c.Close()
		return nil, errors.Newf("OpenVINO embedding output dimension %d does not match expected %d", n, opts.ExpectedDim).
			Category(errors.CategoryValidation).Build()
	}
	ovActiveClassifiers.Add(1)
	return &openvinoEmbeddingExtractor{c: c, dim: c.NumClasses()}, nil
}

// Predict satisfies the Classifier interface that EmbeddingExtractor embeds, but
// this extractor compiles only the model's embedding output port and so cannot
// produce the raw logits Predict is contracted to return. It returns an error rather
// than silently handing back an embedding vector in place of logits, so a caller
// using it through a generic Classifier reference fails loudly instead of consuming
// the wrong tensor. The bat pipeline calls PredictWithEmbeddings, never Predict.
func (e *openvinoEmbeddingExtractor) Predict(_ []float32) ([]float32, error) {
	return nil, errors.Newf("openvino embedding extractor does not produce logits; use PredictWithEmbeddings").
		Category(errors.CategoryValidation).Build()
}

// PredictWithEmbeddings runs one inference and returns the embedding vector as the
// embeddings result with nil logits. The compiled model exposes only the embedding
// output port (the native backend binds a single output per infer request) and the
// bat pipeline discards the logits, so logits are intentionally nil.
func (e *openvinoEmbeddingExtractor) PredictWithEmbeddings(samples []float32) (logits, embeddings []float32, err error) {
	if e.c == nil {
		return nil, nil, ov.ErrOpenVINOUnavailable
	}
	emb, err := e.c.PredictRaw(samples)
	if err != nil {
		return nil, nil, logOVGPUFaultOnce(err)
	}
	return nil, emb, nil
}

// NumSpecies returns the embedding element count. The extractor has no species
// output of its own (its logits port is not compiled in); this reports the embedding
// dimension so the value is non-zero and stable.
func (e *openvinoEmbeddingExtractor) NumSpecies() int { return e.dim }

// Close releases the underlying compiled model and decrements the active-classifier
// count. Idempotent.
func (e *openvinoEmbeddingExtractor) Close() {
	if e.c != nil {
		_ = e.c.Close()
		e.c = nil
		ovActiveClassifiers.Add(-1)
	}
}

// InitOpenVINO initializes the OpenVINO runtime (loads libopenvino_c and the
// process-global core). Safe to call repeatedly; retries after failure for
// hot-reload recovery. Mirrors InitONNXRuntime. On success it records the
// library path the loader actually used (which, with no configured path, may
// have been discovered) for the probes, and logs it once together with whether
// the bound library came from configuration.
func InitOpenVINO(libraryPath string) error {
	ovInitMu.Lock()
	defer ovInitMu.Unlock()
	if ovInitialized {
		return nil
	}
	if err := ovInit(libraryPath); err != nil {
		return err
	}
	loaded, _ := ovLoadedLibrary()
	if loaded == "" {
		loaded = ov.DefaultLibraryName
	}
	ovInitialized = true
	ovInitializedSnap.Store(true)
	ovInitPath = loaded
	logger.Global().Module("inference").Info("OpenVINO runtime loaded",
		logger.String("library_path", loaded),
		logger.Bool("configured", ovLoadedConfigured()))
	return nil
}

// OpenVINOLoadedLibraryPath returns the library path the OpenVINO core was
// loaded from, or "" when no core is loaded. Probes must use it instead of the
// configured path so they describe the library this process actually loaded.
func OpenVINOLoadedLibraryPath() string {
	ovInitMu.Lock()
	defer ovInitMu.Unlock()
	if !ovInitialized {
		return ""
	}
	return ovInitPath
}

// DestroyOpenVINO tears down the OpenVINO core. Call only on shutdown.
func DestroyOpenVINO() error {
	ovInitMu.Lock()
	defer ovInitMu.Unlock()
	if !ovInitialized {
		return nil
	}
	if err := ov.DestroyOV(); err != nil {
		return err
	}
	ovInitialized = false
	ovInitializedSnap.Store(false)
	ovInitPath = ""
	return nil
}

// IsOpenVINOInitialized reports whether the OpenVINO core is initialized.
func IsOpenVINOInitialized() bool {
	ovInitMu.Lock()
	defer ovInitMu.Unlock()
	return ovInitialized
}

// OpenVINOStatus describes whether the OpenVINO backend is compiled in and
// whether it is actually serving inference. It mirrors ORTStatus for the
// diagnostics surface. Supported distinguishes "not an openvino build" from
// "openvino build that fell back to ORT", which is the key signal for confirming
// an opt-in took effect.
type OpenVINOStatus struct {
	// Supported is true when this build links the OpenVINO backend (built with
	// the "openvino" tag).
	Supported bool `json:"supported"`
	// Active is true when at least one classifier is currently running on the
	// OpenVINO backend. This is deliberately NOT "core loaded": the device planner
	// loads the core just to enumerate devices even on hosts that then do not use
	// OpenVINO, so the core-loaded flag would falsely report OpenVINO as in use.
	Active bool `json:"active"`
}

// CheckOpenVINOAvailability reports the OpenVINO backend status. It never mutates
// global OpenVINO state (it does not attempt to load the library).
func CheckOpenVINOAvailability() OpenVINOStatus {
	return OpenVINOStatus{
		Supported: ov.Supported,
		Active:    ovActiveClassifiers.Load() > 0,
	}
}
