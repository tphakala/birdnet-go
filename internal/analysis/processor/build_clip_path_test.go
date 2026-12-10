package processor

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/diskmanager"
	"github.com/tphakala/birdnet-go/internal/logger/logtest"
)

// noLockedClipsDB is a diskmanager.Interface with no locked clips.
type noLockedClipsDB struct{}

func (noLockedClipsDB) GetLockedNotesClipPaths() ([]string, error)        { return nil, nil }
func (noLockedClipsDB) ClearNoteClipPathsByNames([]string) (int64, error) { return 0, nil }
func (noLockedClipsDB) RetainNoteSpectrogramsByClipNames([]string) (int64, error) {
	return 0, nil
}

// newProcessorWithExportType returns a minimal Processor suitable for
// exercising buildClipPath in isolation. Only the fields buildClipPath
// reads are populated.
func newProcessorWithExportType(t *testing.T, exportType string) *Processor {
	t.Helper()
	return &Processor{
		Settings: &conf.Settings{
			Realtime: conf.RealtimeSettings{
				Audio: conf.AudioSettings{
					Export: conf.ExportSettings{
						Type: exportType,
					},
				},
			},
		},
	}
}

func TestBuildClipPath_EmptyTypeFallsBackToWav(t *testing.T) {
	// Resets the package-level sync.Once so this test is order-independent.
	resetBuildClipPathFallbackOnce()
	t.Cleanup(resetBuildClipPathFallbackOnce)

	p := newProcessorWithExportType(t, "")
	ts := time.Date(2026, 3, 14, 9, 37, 1, 0, time.UTC)

	got := p.buildClipPath(p.Settings, "Strix aluco", 0.94, 15, ts)

	assert.True(t, strings.HasSuffix(got, ".wav"),
		"empty Type should fall back to .wav, got %q", got)
	assert.False(t, strings.HasSuffix(got, "."),
		"path must never end in a bare dot, got %q", got)
}

// TestBuildClipPath_ExtensionForUnusualExportTypes checks the extension of the
// path for Export.Type values other than the plain format names: whitespace
// falls back to wav, an unrecognized name is used as it is, and aac is stored
// as m4a. The empty type is covered by TestBuildClipPath_EmptyTypeFallsBackToWav.
func TestBuildClipPath_ExtensionForUnusualExportTypes(t *testing.T) {
	resetBuildClipPathFallbackOnce()
	t.Cleanup(resetBuildClipPathFallbackOnce)

	tests := []struct {
		name       string
		exportType string
		wantExt    string
	}{
		{"whitespace falls back to wav", " ", ".wav"},
		{"unrecognized type is used as it is", "garbage", ".garbage"},
		{"aac is stored as m4a", "aac", ".m4a"},
	}
	ts := time.Date(2026, 3, 14, 9, 37, 1, 0, time.UTC)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newProcessorWithExportType(t, tt.exportType)
			got := p.buildClipPath(p.Settings, "Strix aluco", 0.94, 15, ts)
			assert.Equal(t, tt.wantExt, path.Ext(got), "type=%q, got %q", tt.exportType, got)
		})
	}
}

// TestBuildClipPath_FallbackWarnsOnlyOnce pins the log, not a flag: ten
// concurrent callers that all take the empty-extension fallback with the same
// Export.Type must leave exactly one warning line, so a guard that lets every
// caller through floods the log.
//
// It replaces the global logger, so it must not run in parallel.
func TestBuildClipPath_FallbackWarnsOnlyOnce(t *testing.T) {
	logs := logtest.CaptureBuffer(t)
	resetBuildClipPathFallbackOnce()
	t.Cleanup(resetBuildClipPathFallbackOnce)

	// Drive the fallback path 10 times in quick succession.
	p := newProcessorWithExportType(t, "")
	ts := time.Date(2026, 3, 14, 9, 37, 1, 0, time.UTC)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			_ = p.buildClipPath(p.Settings, "Strix aluco", 0.94, 15, ts)
		})
	}
	wg.Wait()

	assert.Equal(t, 1, countLines(t, logs.String(), "buildClipPath_fallback"),
		"concurrent callers with the same bad Export.Type must produce one warning")
}

// TestBuildClipPath_PerchSoundClassRoundTrip proves that a clip path built for a
// full Perch sound-class label (underscores and parentheses) is read back by the
// diskmanager scanner with the same species stem, confidence and extension.
func TestBuildClipPath_PerchSoundClassRoundTrip(t *testing.T) {
	tests := []struct {
		name  string
		label string
		want  string
	}{
		{"parentheses", "Bathtub_(filling_or_washing)", "bathtub_(filling_or_washing)"},
		{"many underscores", "Domestic_sounds_and_home_sounds", "domestic_sounds_and_home_sounds"},
		{"single underscore", "Power_tool", "power_tool"},
	}
	ts := time.Date(2026, 3, 14, 9, 37, 1, 0, time.UTC)
	for _, tt := range tests {
		for _, duration := range []int{0, 15} {
			t.Run(fmt.Sprintf("%s/duration=%d", tt.name, duration), func(t *testing.T) {
				p := newProcessorWithExportType(t, "wav")
				rel := p.buildClipPath(p.Settings, tt.label, 0.94, duration, ts)

				dir := t.TempDir()
				full := filepath.Join(dir, filepath.FromSlash(rel))
				require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
				require.NoError(t, os.WriteFile(full, []byte("x"), 0o600))

				files, err := diskmanager.GetAudioFiles(dir, []string{".wav"}, noLockedClipsDB{})
				require.NoError(t, err)
				require.Len(t, files, 1)
				assert.Equal(t, tt.want, files[0].Species)
				assert.Equal(t, 94, files[0].Confidence)
			})
		}
	}
}
