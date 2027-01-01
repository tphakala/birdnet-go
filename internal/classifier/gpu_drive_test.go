package classifier

import (
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/inference"
)

// driveCPUFake is the CPU session behind a GPU drive.
type driveCPUFake struct{ inference.EmbeddingExtractor }

func (driveCPUFake) NumSpecies() int { return inference.DriveSpecies }
func (driveCPUFake) Close()          {}
func (driveCPUFake) PredictWithEmbeddings([]float32) (predictions, embeddings []float32, err error) {
	return make([]float32, inference.DriveSpecies), nil, nil
}

func newDriveForTest(t *testing.T, name, socket string) *inference.Drive {
	t.Helper()
	dir := t.TempDir()
	model := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(model, []byte(name), 0o600))
	d, err := inference.AttachDrive(driveCPUFake{}, model, socket, filepath.Join(dir, "settings"), nil)
	require.NoError(t, err)
	t.Cleanup(d.Close)
	return d
}

func newBirdNETWithDrive(d *inference.Drive) *BirdNET {
	settings := &conf.Settings{}
	settings.BirdNET.Labels = make([]string, inference.DriveSpecies)
	bn := &BirdNET{
		classifier:       d,
		Settings:         settings,
		confidenceBuffer: make([]float32, inference.DriveSpecies),
		resultsBuffer:    make([]datastore.Results, inference.DriveSpecies),
	}
	bn.setRuntimeInfo(deviceCPU, BackendONNX, "FP32")
	return bn
}

// Not parallel: these tests publish the process-global active drive.

func TestReloadActivatesReplacementDrive(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "missing")
	first, second := newDriveForTest(t, "first.onnx", socket), newDriveForTest(t, "second.onnx", socket)
	o := newSnapshotTestOrchestrator(t, 2, []string{RegistryIDBSG}, "")
	require.NoError(t, o.LoadModel(RegistryIDBSG))
	inference.ActivateDrive(first)

	swapped, err := o.reloadEntry(RegistryIDBSG, func(*Orchestrator, *conf.Settings, int) (ModelInstance, error) {
		return newBirdNETWithDrive(second), nil
	}, reloadOpts{threads: 1})
	require.NoError(t, err)
	require.True(t, swapped)
	first.Close()
	require.NotNil(t, inference.CurrentDrive())
	assert.Equal(t, "second.onnx", inference.CurrentDrive().Model)
}

func TestReloadOfForeignEntryKeepsActiveDrive(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "missing")
	current, orphan := newDriveForTest(t, "current.onnx", socket), newDriveForTest(t, "orphan.onnx", socket)
	o := newSnapshotTestOrchestrator(t, 2, []string{RegistryIDBSG}, "")
	require.NoError(t, o.LoadModel(RegistryIDBSG))

	_, err := o.reloadEntry(RegistryIDBSG, func(o *Orchestrator, _ *conf.Settings, _ int) (ModelInstance, error) {
		o.publishModelRuntime(&modelEntry{}, nil, &ModelRuntimeSnapshot{RegistryID: RegistryIDBSG})
		inference.ActivateDrive(current)
		return newBirdNETWithDrive(orphan), nil
	}, reloadOpts{threads: 1})
	require.NoError(t, err)
	require.NotNil(t, inference.CurrentDrive())
	assert.Equal(t, "current.onnx", inference.CurrentDrive().Model)
}

// The cadence plan must hold when the worker disappears, so the probe never asks it.
func TestLatencyProbeMeasuresCPUSession(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "peer")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()

	drive := newDriveForTest(t, "probe.onnx", socket)
	inference.ActivateDrive(drive)
	bn := newBirdNETWithDrive(drive)
	require.Same(t, drive, gpuDrive(bn))
	require.Nil(t, gpuDrive(&runtimeSnapFake{}))

	o := &Orchestrator{}
	runs := 0
	_, ok := o.probeLatency("Probe_Model", bn, [][]float32{make([]float32, 144_000)}, true, func(run func()) bool {
		runs++
		run()
		return true
	})
	require.True(t, ok)
	assert.Equal(t, 1+cadenceProbeRuns, runs, "one untimed run precedes the samples")
	require.NoError(t, listener.SetDeadline(time.Now().Add(50*time.Millisecond)))
	_, err = listener.Accept()
	require.Error(t, err, "the probe must not connect to the worker")
	assert.Zero(t, inference.CurrentDrive().Calls)
}

// Run with -race: a probe can look up the drive while a reload deletes the model.
func TestGPUDriveLookupDuringDelete(t *testing.T) {
	bn := newBirdNETWithDrive(newDriveForTest(t, "delete.onnx", filepath.Join(t.TempDir(), "missing")))
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		_ = gpuDrive(bn)
	})
	wg.Go(func() {
		<-start
		bn.Delete()
	})
	close(start)
	wg.Wait()
	assert.Nil(t, gpuDrive(bn))
}
