package inference

import (
	"encoding/binary"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type driveCPU struct{ EmbeddingExtractor }

func (*driveCPU) Close() {}
func (*driveCPU) PredictWithEmbeddings(x []float32) (predictions, embeddings []float32, err error) {
	return x, []float32{2}, nil
}

func (*driveCPU) NumSpecies() int { return 6522 }
func TestDrivePersistence(t *testing.T) {
	dir := t.TempDir()
	model := filepath.Join(dir, "model")
	file := filepath.Join(dir, "mode")
	require.NoError(t, os.WriteFile(model, []byte("sample"), 0o600))
	d, e := AttachDrive(&driveCPU{}, model, filepath.Join(dir, "missing"), file, func(string) {})
	require.NoError(t, e)
	defer d.Close()
	ActivateDrive(d)
	require.Error(t, ChangeDrive("invalid"))
	x := make([]float32, 144000)
	y, z, e := d.PredictWithEmbeddings(x)
	require.NoError(t, e)
	require.Equal(t, x, y)
	require.Equal(t, []float32{2}, z)
	require.EqualValues(t, 1, CurrentDrive().Fallbacks)
	require.NoError(t, ChangeDrive("cpu"))
	d2, e := AttachDrive(&driveCPU{}, model, d.socket, file, func(string) {})
	require.NoError(t, e)
	defer d2.Close()
	require.Equal(t, "cpu", CurrentDrive().Mode)
	_, e = d2.Predict(x)
	require.NoError(t, e)
	require.EqualValues(t, 1, CurrentDrive().Failures) // the candidate has not been published
	require.NoError(t, ChangeDrive("cuda"))
	d2.Close()
	require.Equal(t, "cuda", CurrentDrive().Mode)
	require.EqualValues(t, 1, CurrentDrive().Failures)
}
func TestDrivePaired(t *testing.T) {
	sock := os.Getenv("DRIVE_TEST_SOCKET")
	if sock == "" {
		t.Skip("requires private worker and 13 PCM windows")
	}
	model := os.Getenv("BIRDNET_TEST_MODEL")
	require.NoError(t, InitONNXRuntime(os.Getenv("BIRDNET_TEST_CPU_ORT")))
	defer func() { _ = DestroyONNXRuntime() }()
	classifier, e := NewONNXClassifier(model, ONNXClassifierOptions{Threads: 2, SkipLabelValidation: true})
	require.NoError(t, e)
	cpu, ok := classifier.(EmbeddingExtractor)
	require.True(t, ok)
	d, e := AttachDrive(cpu, model, sock, filepath.Join(t.TempDir(), "mode"), func(string) {})
	require.NoError(t, e)
	defer d.Close()
	ActivateDrive(d)
	x := make([]float32, 144000)
	sigmoid := func(x float32) float64 { return 1 / (1 + math.Exp(-float64(x))) }
	var peak, ms, worker, cpuMS float64
	for i := range 13 {
		require.NoError(t, binary.Read(os.Stdin, binary.LittleEndian, x))
		start := time.Now()
		a, b, e := cpu.PredictWithEmbeddings(x)
		elapsed := float64(time.Since(start)) / float64(time.Millisecond)
		require.NoError(t, e)
		y, z, e := d.PredictWithEmbeddings(x)
		require.NoError(t, e)
		s := CurrentDrive()
		require.Equal(t, "CUDA:0", s.Device)
		require.Positive(t, s.Kernels)
		require.Len(t, z, len(b))
		require.Len(t, y, len(a))
		require.Equal(t, slices.Index(a, slices.Max(a)), slices.Index(y, slices.Max(y)))
		for j, v := range a {
			u, w := sigmoid(v), sigmoid(y[j])
			peak = max(peak, math.Abs(u-w))
			for _, threshold := range []float64{.30, .50, .85} {
				require.Equal(t, u >= threshold, w >= threshold,
					"threshold drift: window %d species %d", i, j)
			}
		}
		if i > 0 {
			cpuMS += elapsed
			t.Logf("window=%d cpu_ms=%.4f roundtrip_ms=%.4f worker_ms=%.4f", i+1, elapsed, s.LatencyMS, s.MS)
			ms += s.LatencyMS
			worker += s.MS
		}
	}
	t.Log("cpu", cpuMS/12, "ms", ms/12, "worker", worker/12, "peak", peak, "kernels", CurrentDrive().Kernels)
	require.Less(t, peak, .001)
	d.socket = sock + ".down"
	_, e = d.Predict(x)
	require.NoError(t, e)
	require.Equal(t, "CPU", CurrentDrive().Device)
	d.socket = sock
	d.retry = time.Now().Add(-time.Second)
	_, e = d.Predict(x)
	require.NoError(t, e)
	require.EqualValues(t, 1, CurrentDrive().Returns)
}

type brokenCPU struct{ driveCPU }

func (*brokenCPU) PredictWithEmbeddings([]float32) (predictions, embeddings []float32, err error) {
	return nil, nil, os.ErrInvalid
}

func TestDrivePublication(t *testing.T) {
	dir := t.TempDir()
	attach := func(name string) *Drive {
		model := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(model, []byte(name), 0o600))
		d, err := AttachDrive(&brokenCPU{}, model, filepath.Join(dir, "missing"), filepath.Join(dir, "settings"), nil)
		require.NoError(t, err)
		t.Cleanup(d.Close)
		return d
	}
	first := attach("first")
	require.Nil(t, CurrentDrive())
	ActivateDrive(first)
	_, err := first.Predict(make([]float32, 144000))
	require.Error(t, err)
	require.EqualValues(t, 1, CurrentDrive().Failures)
	candidate := attach("rejected")
	require.Equal(t, "first", CurrentDrive().Model)
	candidate.Close()
	replacement := attach("next")
	require.NoError(t, ChangeDrive("cpu"))
	ActivateDrive(replacement)
	first.Close()
	require.Equal(t, "next", CurrentDrive().Model)
	require.Equal(t, "cpu", CurrentDrive().Mode)
	ActivateDrive(nil)
	require.Nil(t, CurrentDrive())
}

type flakyCPU struct {
	driveCPU
	fail bool
}

func (c *flakyCPU) PredictWithEmbeddings(x []float32) (predictions, embeddings []float32, err error) {
	if c.fail {
		return nil, nil, os.ErrInvalid
	}
	return c.driveCPU.PredictWithEmbeddings(x)
}

func TestDriveKeepsWorkerFaultAcrossCPUError(t *testing.T) {
	dir := t.TempDir()
	model := filepath.Join(dir, "model")
	require.NoError(t, os.WriteFile(model, []byte("sample"), 0o600))
	socket := filepath.Join(dir, "peer")
	cpu := &flakyCPU{fail: true}
	d, err := AttachDrive(cpu, model, socket, filepath.Join(dir, "mode"), nil)
	require.NoError(t, err)
	defer d.Close()
	ActivateDrive(d)
	x := make([]float32, 144000)

	_, err = d.Predict(x)
	require.Error(t, err)
	require.Equal(t, "cpu", CurrentDrive().Issue)
	require.EqualValues(t, 1, CurrentDrive().Fallbacks)

	cpu.fail = false
	_, err = d.Predict(x)
	require.NoError(t, err)
	require.Equal(t, "worker", CurrentDrive().Issue)

	listener, err := net.Listen("unix", socket)
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()
	stop := make(chan struct{})
	defer close(stop)
	go serveFakeWorker(listener, "ok", stop)
	d.retry = time.Time{}
	d.state.TimeoutMS = maxTimeoutMS
	_, err = d.Predict(x)
	require.NoError(t, err)
	require.Equal(t, "CUDA:0", CurrentDrive().Device)
	require.Empty(t, CurrentDrive().Issue)
	require.EqualValues(t, 1, CurrentDrive().Returns)
	require.EqualValues(t, 1, CurrentDrive().Fallbacks)
}

func TestDriveKeepsConfigIssueAcrossCPUError(t *testing.T) {
	dir := t.TempDir()
	model, file := filepath.Join(dir, "model"), filepath.Join(dir, "mode")
	require.NoError(t, os.WriteFile(model, []byte("sample"), 0o600))
	require.NoError(t, os.WriteFile(file, []byte("broken"), 0o600))
	cpu := &flakyCPU{fail: true}
	d, err := AttachDrive(cpu, model, filepath.Join(dir, "peer"), file, nil)
	require.NoError(t, err)
	defer d.Close()
	ActivateDrive(d)
	x := make([]float32, driveSamples)
	_, err = d.Predict(x)
	require.Error(t, err)
	require.Equal(t, issueCPU, CurrentDrive().Issue)
	cpu.fail = false
	_, err = d.Predict(x)
	require.NoError(t, err)
	require.Equal(t, issueConfig, CurrentDrive().Issue)
	require.NoError(t, ChangeDrive(modeCPU))
	require.Empty(t, CurrentDrive().Issue)
}

func TestDriveHoldCPUSkipsWorkerAndTelemetry(t *testing.T) {
	dir := t.TempDir()
	model := filepath.Join(dir, "model")
	require.NoError(t, os.WriteFile(model, []byte("sample"), 0o600))
	d, err := AttachDrive(&driveCPU{}, model, filepath.Join(dir, "missing"), filepath.Join(dir, "mode"), nil)
	require.NoError(t, err)
	defer d.Close()
	ActivateDrive(d)
	x := make([]float32, driveSamples)
	release := d.HoldCPU()
	_, err = d.Predict(x)
	require.NoError(t, err)
	require.Zero(t, CurrentDrive().Calls)
	require.Zero(t, CurrentDrive().Failures)
	require.Zero(t, CurrentDrive().AgeMS)
	release()
	_, err = d.Predict(x)
	require.NoError(t, err)
	require.EqualValues(t, 1, CurrentDrive().Failures)
	d.state.Last = time.Now().Add(-time.Minute).UnixMilli()
	require.InDelta(t, 60_000, CurrentDrive().AgeMS, 5_000)
}
