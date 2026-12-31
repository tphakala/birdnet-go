package system

import (
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/inference"
)

// GetGPUDrive returns the GPU settings and telemetry of the active model, or null
// when that model has no worker.
func (c *Handler) GetGPUDrive(ctx echo.Context) error {
	return ctx.JSON(http.StatusOK, inference.CurrentDrive())
}

// UpdateGPUDrive saves the given GPU settings and returns the resulting status.
func (c *Handler) UpdateGPUDrive(ctx echo.Context) error {
	var update inference.DriveUpdate
	if err := ctx.Bind(&update); err != nil {
		return c.HandleError(ctx, err, "Invalid GPU settings payload", http.StatusBadRequest)
	}
	err := inference.ConfigureDrive(update)
	switch {
	case err == nil:
		return ctx.JSON(http.StatusOK, inference.CurrentDrive())
	case errors.Is(err, inference.ErrNoDrive):
		return c.HandleError(ctx, err, "GPU worker unavailable", http.StatusServiceUnavailable)
	case errors.Is(err, inference.ErrDriveSettings):
		return c.HandleError(ctx, err, "Invalid GPU settings", http.StatusBadRequest)
	default:
		return c.HandleError(ctx, err, "Could not persist GPU settings", http.StatusInternalServerError)
	}
}
