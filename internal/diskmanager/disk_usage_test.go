package diskmanager

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/errors"
)

// TestDiskReadingsRejectInvalidPath verifies that every disk reading returns an error
// for a path the operating system cannot take, on all platforms.
func TestDiskReadingsRejectInvalidPath(t *testing.T) {
	t.Parallel()
	const path = "clips\x00"

	_, err := GetDetailedDiskUsage(path)
	require.Error(t, err)
	_, err = GetDiskUsage(path)
	require.Error(t, err)
	_, err = GetAvailableSpace(path)
	require.Error(t, err)
}

// TestErrorContextOmitsDirectory verifies that errors about the clips directory do not carry
// its path in their context. Telemetry scrubbing is a safety net that misses some paths.
func TestErrorContextOmitsDirectory(t *testing.T) {
	t.Parallel()
	const dirName = "john.doe-clips"

	tests := []struct {
		name string
		run  func(t *testing.T, dir string) error
	}{
		{"disk reading of a missing directory", func(_ *testing.T, dir string) error {
			_, err := GetDetailedDiskUsage(dir)
			return err
		}},
		{"clip scan of a missing directory", func(_ *testing.T, dir string) error {
			_, err := GetAudioFiles(dir, allowedFileTypes, &MockDB{})
			return err
		}},
		{"clip scan without a parseable clip", func(t *testing.T, dir string) error {
			t.Helper()
			writeClip(t, dir, "bubo_bubo_xxp_20200101T000000Z.wav")
			_, err := GetAudioFiles(dir, allowedFileTypes, &MockDB{})
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.run(t, filepath.Join(t.TempDir(), dirName))
			var enhanced *errors.EnhancedError
			require.ErrorAs(t, err, &enhanced)
			context := fmt.Sprint(enhanced.GetContext())
			assert.NotContains(t, context, "john")
			assert.NotContains(t, context, "doe")
		})
	}
}
