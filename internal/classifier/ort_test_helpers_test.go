package classifier

import (
	"testing"

	"github.com/tphakala/birdnet-go/internal/inference"
)

// requireORTLoads skips the test unless ONNX Runtime loads in this process.
//
// A library file on disk is not enough. inference.CheckORTAvailability reports a
// library whose file name carries no version as available on purpose and leaves
// the verdict to the real load, so an installed runtime that is too old for this
// build passes that check and only fails when it is initialized. The helper runs
// that load itself and skips with the runtime's own error.
//
// A failed load leaves the runtime uninitialized, and a later call retries it. A
// successful load stays in place for the rest of the test binary: the code under
// test initializes the runtime the same way, so a test that needs it does not
// depend on it being uninitialized.
func requireORTLoads(t *testing.T) {
	t.Helper()
	if err := inference.InitONNXRuntime(""); err != nil {
		t.Skipf("ONNX Runtime does not load: %v", err)
	}
}
