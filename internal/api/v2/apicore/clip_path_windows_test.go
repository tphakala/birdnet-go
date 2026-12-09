//go:build windows

package apicore

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestNormalizeClipPathStrict_RejectsWindowsDeviceNamesAndStreams pins the
// Windows branch of isUnsafePath: filepath.IsLocal rejects reserved device names
// and any colon (alternate data streams), which the platform-neutral checks
// before it do not catch.
func TestNormalizeClipPathStrict_RejectsWindowsDeviceNamesAndStreams(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"CON", "LPT1", "secure.mp3:Zone.Identifier"} {
		t.Run(p, func(t *testing.T) {
			t.Parallel()
			normalized, ok := NormalizeClipPathStrict(p, "clips/")
			assert.False(t, ok, "%q must be rejected on Windows", p)
			assert.Empty(t, normalized)
		})
	}
}
