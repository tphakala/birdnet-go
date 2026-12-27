package inference

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDriveSettings(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "mode")
	model := filepath.Join(dir, "model")
	require.NoError(t, os.WriteFile(model, []byte("sample"), 0o600))
	require.NoError(t, os.WriteFile(file, []byte("cuda"), 0o600))
	attach := func() *Drive {
		d, err := AttachDrive(&driveCPU{}, model, filepath.Join(dir, "unavailable"), file, func(string) {})
		require.NoError(t, err)
		t.Cleanup(d.Close)
		ActivateDrive(d)
		return d
	}
	d := attach()
	want := DriveSettings{Mode: "cuda", AutoRetrySec: 15, CudaRetrySec: 3, TimeoutMS: 180}
	require.Equal(t, want, CurrentDrive().DriveSettings)
	var update DriveUpdate
	require.NoError(t, json.Unmarshal([]byte(`{"mode":"auto","autoRetrySec":120,"cudaRetrySec":1,"timeoutMS":50}`), &update))
	require.NoError(t, ConfigureDrive(update))
	want = DriveSettings{Mode: "auto", AutoRetrySec: 120, CudaRetrySec: 1, TimeoutMS: 50}
	require.Equal(t, want, CurrentDrive().DriveSettings)
	checkRetry := func(d *Drive, delay time.Duration) {
		t.Helper()
		start := time.Now()
		_, err := d.Predict(make([]float32, 144000))
		require.NoError(t, err)
		require.Equal(t, "CPU", CurrentDrive().Device)
		require.Equal(t, "worker", CurrentDrive().Issue)
		require.False(t, d.retry.Before(start.Add(delay)))
		require.False(t, d.retry.After(time.Now().Add(delay)))
	}
	checkRetry(d, 120*time.Second)
	require.NoError(t, ChangeDrive("cuda"))
	want.Mode = "cuda"
	require.Equal(t, want, CurrentDrive().DriveSettings)
	checkRetry(d, time.Second)
	require.Error(t, ConfigureDrive(DriveUpdate{}))
	require.NoError(t, ConfigureDrive(DriveUpdate{TimeoutMS: new(250)}))
	want.TimeoutMS = 250
	require.Equal(t, want, CurrentDrive().DriveSettings)
	for _, bad := range []DriveUpdate{
		{Mode: "cpu", AutoRetrySec: new(4)}, {Mode: "cpu", AutoRetrySec: new(121)},
		{Mode: "cpu", CudaRetrySec: new(0)}, {Mode: "cpu", CudaRetrySec: new(61)},
		{Mode: "cpu", TimeoutMS: new(49)}, {Mode: "cpu", TimeoutMS: new(1001)},
	} {
		require.Error(t, ConfigureDrive(bad))
		require.Equal(t, want, CurrentDrive().DriveSettings)
	}
	d2 := attach()
	require.Equal(t, want, CurrentDrive().DriveSettings)
	d2.file = filepath.Join(dir, "missing", "mode")
	require.Error(t, ChangeDrive("cpu"))
	require.Equal(t, want, CurrentDrive().DriveSettings)
	require.NoError(t, os.WriteFile(file, []byte(`{"Mode":"cuda","TimeoutMS":-1}`), 0o600))
	attach()
	require.Equal(t, "cpu", CurrentDrive().Mode)
	require.Equal(t, "config", CurrentDrive().Issue)
	require.NoError(t, ChangeDrive("auto"))
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "auto", string(raw))
	require.Equal(t, defaultDriveSettings(), CurrentDrive().DriveSettings)
}
