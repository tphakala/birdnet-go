package inference

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
)

// The worker never chooses the model or the path to the control file.
type GPUProbe struct {
	Cards                          map[string]string `json:"cards,omitempty"`
	GPU                            string            `json:"gpu"`
	Used, Total, Load, Temperature *int
	Kernels                        int     `json:"kernels"`
	MS                             float64 `json:"ms"`
	Embedding                      bool    `json:"embedding"`
}

// DriveSettings holds the policy used for the next audio window.
type DriveSettings struct {
	Mode                                  string
	AutoRetrySec, CudaRetrySec, TimeoutMS int
}

// DriveUpdate accepts mode-only clients without resetting custom timing.
type DriveUpdate struct {
	Mode         string `json:"mode"`
	AutoRetrySec *int   `json:"autoRetrySec"`
	CudaRetrySec *int   `json:"cudaRetrySec"`
	TimeoutMS    *int   `json:"timeoutMS"`
}

const (
	defaultTimeoutMS                 = 180
	minTimeoutMS, maxTimeoutMS       = 50, 1000
	minAutoRetrySec, maxAutoRetrySec = 5, 120
	minCudaRetrySec, maxCudaRetrySec = 1, 60
)

func defaultDriveSettings() DriveSettings {
	return DriveSettings{Mode: "auto", AutoRetrySec: 15, CudaRetrySec: 3, TimeoutMS: defaultTimeoutMS}
}

func (s DriveSettings) valid() bool {
	return validMode(s.Mode) && s.AutoRetrySec >= minAutoRetrySec && s.AutoRetrySec <= maxAutoRetrySec &&
		s.CudaRetrySec >= minCudaRetrySec && s.CudaRetrySec <= maxCudaRetrySec &&
		s.TimeoutMS >= minTimeoutMS && s.TimeoutMS <= maxTimeoutMS
}

// DriveStatus reports saved settings and telemetry for the active model.
type DriveStatus struct {
	DriveSettings
	GPUProbe
	Device, Model, Issue                              string
	Last, Calls, Failures, Fallbacks, Returns, Queued int64
	LatencyMS, Rate                                   float64
}

// Drive wraps a CPU classifier with an optional local GPU worker.
type Drive struct {
	EmbeddingExtractor
	socket, file string
	digest       [32]byte
	changed      func(string)
	mu           sync.Mutex
	state        DriveStatus
	retry        time.Time
	rateStart    time.Time
	rateCount    int64
	outstanding  atomic.Int64
	// workerDown outlives a CPU error, which replaces state.Issue for one window.
	workerDown bool
}

// Model reloads can overlap. Closing a rejected replacement must leave the
// previous live model reachable from the settings API.
var liveDrives struct {
	sync.Mutex
	models []*Drive
	active *Drive
}

// ActivateDrive publishes only a committed v2.4 model, never a warm-up candidate.
// A replacement with no worker clears the previous status immediately.
func ActivateDrive(classifier Classifier) {
	liveDrives.Lock()
	defer liveDrives.Unlock()
	d, _ := classifier.(*Drive)
	if d == nil || slices.Contains(liveDrives.models, d) {
		liveDrives.active = d
	}
}

func validMode(m string) bool { return m == "cpu" || m == "cuda" || m == "auto" }

// AttachDrive loads the timing policy and checks the model identity used by the worker.
func AttachDrive(cpu EmbeddingExtractor, model, socket, file string, changed func(string)) (*Drive, error) {
	if cpu.NumSpecies() != 6522 || !filepath.IsAbs(socket) || !filepath.IsAbs(file) {
		return nil, errors.NewStd("GPU Drive requires v2.4 and absolute paths")
	}
	f, err := os.Open(model)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return nil, err
	}
	d := &Drive{EmbeddingExtractor: cpu, socket: socket, file: file, changed: changed}
	copy(d.digest[:], h.Sum(nil))
	d.state = DriveStatus{DriveSettings: defaultDriveSettings(), Device: "CPU", Model: filepath.Base(model)}
	liveDrives.Lock()
	defer liveDrives.Unlock()
	raw, err := os.ReadFile(file)
	var saved DriveSettings
	switch {
	case err == nil && validMode(string(raw)):
		d.state.Mode = string(raw)
	case err == nil && json.Unmarshal(raw, &saved) == nil && saved.valid():
		d.state.DriveSettings = saved
	case !errors.Is(err, os.ErrNotExist):
		d.state.Mode = "cpu"
		d.state.Issue = "config"
	}
	liveDrives.models = append(liveDrives.models, d)
	return d, nil
}

// Close removes this model from the settings API before releasing its CPU session.
func (d *Drive) Close() {
	liveDrives.Lock()
	if liveDrives.active == d {
		liveDrives.active = nil
	}
	i := slices.Index(liveDrives.models, d)
	if i >= 0 {
		liveDrives.models = slices.Delete(liveDrives.models, i, i+1)
	}
	liveDrives.Unlock()
	if i >= 0 {
		d.EmbeddingExtractor.Close()
	}
}

// CurrentDrive returns a snapshot, or nil when the active model has no worker.
func CurrentDrive() *DriveStatus {
	liveDrives.Lock()
	defer liveDrives.Unlock()
	d := liveDrives.active
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.state
	s.Cards = maps.Clone(s.Cards)
	s.Queued = max(0, d.outstanding.Load()-1)
	return &s
}

// ChangeDrive switches mode without modifying the timing policy.
func ChangeDrive(mode string) error {
	return ConfigureDrive(DriveUpdate{Mode: mode})
}

// ErrNoDrive indicates that the active model has no GPU worker.
var ErrNoDrive = errors.NewStd("GPU worker unavailable")

// ErrDriveSettings identifies an invalid or empty policy update.
var ErrDriveSettings = errors.NewStd("invalid GPU settings")

// ConfigureDrive validates and atomically persists the complete policy before applying it.
func ConfigureDrive(update DriveUpdate) error {
	liveDrives.Lock()
	defer liveDrives.Unlock()
	d := liveDrives.active
	if d == nil {
		return ErrNoDrive
	}
	if update == (DriveUpdate{}) {
		return ErrDriveSettings
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	next := d.state.DriveSettings
	if update.Mode != "" {
		next.Mode = update.Mode
	}
	if update.AutoRetrySec != nil {
		next.AutoRetrySec = *update.AutoRetrySec
	}
	if update.CudaRetrySec != nil {
		next.CudaRetrySec = *update.CudaRetrySec
	}
	if update.TimeoutMS != nil {
		next.TimeoutMS = *update.TimeoutMS
	}
	if !next.valid() {
		return ErrDriveSettings
	}
	// Preserve the plain-text format when timing is at its defaults.
	defaults := defaultDriveSettings()
	defaults.Mode = next.Mode
	data := []byte(next.Mode)
	if next != defaults {
		encoded, err := json.Marshal(next)
		if err != nil {
			return err
		}
		data = encoded
	}
	f, e := os.CreateTemp(filepath.Dir(d.file), ".gpu-*")
	if e != nil {
		return e
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, e = f.Write(data)
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil || closeErr != nil {
		return errors.Join(e, closeErr)
	}
	if e := os.Rename(f.Name(), d.file); e != nil {
		return e
	}
	for _, other := range liveDrives.models {
		if other == d || other.file != d.file {
			continue
		}
		other.mu.Lock()
		other.state.DriveSettings = next
		other.retry = time.Time{}
		other.state.Issue = ""
		other.workerDown = false
		other.mu.Unlock()
	}
	d.state.DriveSettings = next
	d.retry = time.Time{}
	d.state.Issue = ""
	d.workerDown = false
	return nil
}
func (d *Drive) Predict(x []float32) ([]float32, error) {
	y, _, err := d.PredictWithEmbeddings(x)
	return y, err
}
func (d *Drive) PredictWithEmbeddings(x []float32) (y, z []float32, err error) {
	start := time.Now()
	d.outstanding.Add(1)
	defer d.outstanding.Add(-1)
	d.mu.Lock()
	settings := d.state.DriveSettings
	try := settings.Mode != "cpu" && !start.Before(d.retry)
	d.mu.Unlock()
	var probe GPUProbe
	gpu := false
	if try && len(x) == 144000 {
		y, z, probe, err = d.request(x, settings.TimeoutMS)
		gpu = err == nil
	}
	fault := err
	if !gpu {
		y, z, err = d.EmbeddingExtractor.PredictWithEmbeddings(x)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	s := &d.state
	previous := s.Device
	s.Device = "CPU"
	s.GPUProbe = GPUProbe{Cards: s.Cards} // Inventory survives CPU fallback, live readings do not.
	if fault != nil {
		s.Failures++
	}
	if fault != nil && settings == s.DriveSettings {
		if !d.workerDown {
			s.Fallbacks++
			logger.Global().Module("inference").Warn("GPU Drive switching to CPU", logger.Error(fault))
		}
		d.workerDown = true
		s.Issue = "worker"
		delay := settings.AutoRetrySec
		if settings.Mode == "cuda" {
			delay = settings.CudaRetrySec
		}
		d.retry = time.Now().Add(time.Duration(delay) * time.Second)
	}
	if gpu {
		if d.workerDown {
			s.Returns++
			logger.Global().Module("inference").Info("GPU Drive recovered")
		}
		d.workerDown = false
		s.Device = "CUDA:0"
		s.Issue = ""
		s.GPUProbe = probe
	}
	if err != nil {
		s.Issue = "cpu"
		if fault == nil {
			s.Failures++
		}
	} else if s.Issue == "cpu" {
		s.Issue = ""
		if d.workerDown {
			s.Issue = "worker"
		}
	}
	if previous != s.Device && d.changed != nil {
		d.changed(s.Device)
	}
	now := time.Now()
	s.Calls++
	s.LatencyMS = float64(now.Sub(start)) / 1e6
	if d.rateStart.IsZero() || now.Sub(d.rateStart) > 30*time.Second {
		d.rateStart = now
		d.rateCount = 0
		s.Rate = 0
	} else {
		d.rateCount++
		if elapsed := now.Sub(d.rateStart); elapsed >= 5*time.Second {
			s.Rate = float64(d.rateCount) / elapsed.Seconds()
			d.rateStart = now
			d.rateCount = 0
		}
	}
	s.Last = now.UnixMilli()
	return y, z, err
}
func (d *Drive) request(x []float32, timeoutMS int) (predictions, embeddings []float32, p GPUProbe, err error) {
	c, e := net.DialTimeout("unix", d.socket, 40*time.Millisecond)
	if e != nil {
		return nil, nil, p, e
	}
	defer func() { _ = c.Close() }()
	if e := c.SetDeadline(time.Now().Add(time.Duration(timeoutMS) * time.Millisecond)); e != nil {
		return nil, nil, p, e
	}
	buf := make([]byte, 36+4*len(x))
	copy(buf, "JIG1")
	copy(buf[4:], d.digest[:])
	if _, e = binary.Encode(buf[36:], binary.LittleEndian, x); e != nil {
		return nil, nil, p, e
	}
	if _, e = c.Write(buf); e != nil {
		return nil, nil, p, e
	}
	var size uint32
	if e := binary.Read(c, binary.LittleEndian, &size); e != nil {
		return nil, nil, p, e
	}
	if size == 0 || size > 4096 {
		return nil, nil, p, errors.NewStd("invalid GPU header")
	}
	meta := buf[:size]
	if _, e = io.ReadFull(c, meta); e != nil {
		return nil, nil, p, e
	}
	if e = json.Unmarshal(meta, &p); e != nil {
		return nil, nil, p, fmt.Errorf("invalid GPU probe: %w", e)
	}
	if p.Kernels <= 0 || p.MS <= 0 {
		return nil, nil, p, errors.NewStd("GPU probe reports no CUDA execution")
	}
	n := 6522
	if p.Embedding {
		n += 1024
	}
	data := make([]float32, n)
	if e := binary.Read(c, binary.LittleEndian, data); e != nil {
		return nil, nil, p, e
	}
	for _, v := range data {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, nil, p, errors.NewStd("invalid GPU value")
		}
	}
	if p.Embedding {
		return data[:6522], data[6522:], p, nil
	}
	return data, nil, p, nil
}
