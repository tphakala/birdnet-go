package classifier

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/errors"
)

// reportProbeMessage is the text of captureReports' positive control.
const reportProbeMessage = "report capture probe"

// captureReports installs an error hook for the test and returns a function that
// hands back, and clears, the errors reported since its last call. Not for parallel
// tests: error hooks are package state in internal/errors.
func captureReports(t *testing.T) (take func() []*errors.EnhancedError) {
	t.Helper()
	var (
		mu       sync.Mutex
		captured []*errors.EnhancedError
	)
	errors.AddErrorHook(func(ee *errors.EnhancedError) {
		mu.Lock()
		defer mu.Unlock()
		captured = append(captured, ee)
	})
	t.Cleanup(errors.ClearErrorHooks)
	take = func() []*errors.EnhancedError {
		mu.Lock()
		defer mu.Unlock()
		out := captured
		captured = nil
		return out
	}
	// Positive control: a built error reaches the hook, so an empty result later
	// means nothing was reported rather than that the hook cannot fire here.
	_ = errors.Newf(reportProbeMessage).
		Component("classifier-test").
		Category(errors.CategoryValidation).
		Context("operation", "report_capture_probe").
		Build()
	require.Len(t, take(), 1, "the hook must fire for a built error")
	return take
}
