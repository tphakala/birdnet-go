package system

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/inference"
)

type gpuDriveCPU struct{ inference.EmbeddingExtractor }

func (gpuDriveCPU) NumSpecies() int { return inference.DriveSpecies }
func (gpuDriveCPU) Close()          {}

// Not parallel: it publishes the process-global active drive.
func TestGPUDriveEndpoints(t *testing.T) {
	e, controller := setupSystemTestEnvironment(t)
	call := func(handler echo.HandlerFunc, method, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v2/system/gpu-drive", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		require.NoError(t, handler(e.NewContext(req, rec)))
		return rec
	}

	rec := call(controller.GetGPUDrive, http.MethodGet, "")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "null", strings.TrimSpace(rec.Body.String()))
	assert.Equal(t, http.StatusServiceUnavailable, call(controller.UpdateGPUDrive, http.MethodPut, `{"mode":"cpu"}`).Code)

	dir := t.TempDir()
	model, state := filepath.Join(dir, "model.onnx"), filepath.Join(dir, "state")
	require.NoError(t, os.WriteFile(model, []byte("sample"), 0o600))
	require.NoError(t, os.Mkdir(state, 0o700))
	drive, err := inference.AttachDrive(gpuDriveCPU{}, model, filepath.Join(dir, "missing"), filepath.Join(state, "settings"), nil)
	require.NoError(t, err)
	t.Cleanup(drive.Close)
	inference.ActivateDrive(drive)

	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"saves", `{"mode":"cuda","timeoutMS":250}`, http.StatusOK},
		{"malformed", `{"timeoutMS":"fast"}`, http.StatusBadRequest},
		{"out of range", `{"timeoutMS":49}`, http.StatusBadRequest},
		{"unknown mode", `{"mode":"tpu"}`, http.StatusBadRequest},
		{"empty", `{}`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.status, call(controller.UpdateGPUDrive, http.MethodPut, tc.body).Code)
			assert.Equal(t, "cuda", inference.CurrentDrive().Mode)
			assert.Equal(t, 250, inference.CurrentDrive().TimeoutMS)
		})
	}
	assert.Contains(t, call(controller.GetGPUDrive, http.MethodGet, "").Body.String(), `"TimeoutMS":250`)

	require.NoError(t, os.RemoveAll(state))
	assert.Equal(t, http.StatusInternalServerError, call(controller.UpdateGPUDrive, http.MethodPut, `{"mode":"cpu"}`).Code)
	assert.Equal(t, "cuda", inference.CurrentDrive().Mode, "a failed save must not change the policy")
}
