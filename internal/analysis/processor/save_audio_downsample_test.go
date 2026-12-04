package processor

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/conf/conftest"
	"github.com/tphakala/birdnet-go/internal/detection"
)

// makeSilentPCM16 creates a zero-filled 16-bit PCM byte slice with the given
// number of samples. Silence is valid PCM and compresses well, making it
// suitable for fast integration tests that only care about metadata.
func makeSilentPCM16(t *testing.T, sampleCount int) []byte {
	t.Helper()
	return make([]byte, sampleCount*2)
}

// TestSaveAudioAction_BirdExportedAt48kHz verifies that bird detections at high
// sample rates (e.g. 192kHz) are downsampled to 48kHz on export, and that bird
// audio already at 48kHz is written with a 48kHz header.
func TestSaveAudioAction_BirdExportedAt48kHz(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		sourceRate int
		wantRate   int
	}{
		{"192kHz is downsampled to 48kHz", 192000, conf.SampleRate},
		{"48kHz keeps its rate", 48000, 48000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tmpDir := t.TempDir()
			settings := conftest.NewTestSettings().
				WithAudioExport(tmpDir, "wav", "192k").
				Build()

			const durationSeconds = 3
			pcm := makeSilentPCM16(t, tt.sourceRate*durationSeconds)

			action := &SaveAudioAction{
				Settings:         settings,
				ClipName:         "bird.wav",
				pcmData:          pcm,
				sourceSampleRate: tt.sourceRate,
				modelName:        "BirdNET",
				CorrelationID:    "test-bird-export-rate",
			}

			require.NoError(t, action.Execute(t.Context(), nil))

			outputPath := filepath.Join(tmpDir, "bird.wav")
			assert.Equal(t, tt.wantRate, wavSampleRate(t, outputPath))
		})
	}
}

// TestResolveExportFormat verifies the naming rule shared by the DB clip-name
// path and the encoder's fallback for a name with no known extension: a bat/ultrasonic capture above the analysis
// rate resolves to Export.UltrasonicType; every other case (including a non-bat
// capture above the analysis rate, which resolveExportParams downsamples) resolves
// to Export.Type.
func TestResolveExportFormat(t *testing.T) {
	t.Parallel()

	exports := []*conf.ExportSettings{
		{Type: "mp3", UltrasonicType: "flac"},
		{Type: "wav", UltrasonicType: "wav"},
		{Type: "opus", UltrasonicType: "flac"},
		{Type: "flac", UltrasonicType: "wav"},
	}
	rates := []int{8000, 16000, 22050, 32000, 44100, 48000, 96000, 192000, 256000, 384000}

	for _, export := range exports {
		for _, rate := range rates {
			name := fmt.Sprintf("type=%s_ultra=%s_%dHz", export.Type, export.UltrasonicType, rate)

			t.Run("bat_"+name, func(t *testing.T) {
				t.Parallel()
				want := export.Type
				if rate > conf.SampleRate {
					want = export.UltrasonicType
				}
				assert.Equal(t, want, resolveExportFormat(true, rate, export),
					"a bat capture above the analysis rate uses UltrasonicType, otherwise Export.Type")
			})

			t.Run("nonbat_"+name, func(t *testing.T) {
				t.Parallel()
				assert.Equal(t, export.Type, resolveExportFormat(false, rate, export),
					"a non-bat capture always uses Export.Type regardless of source rate")
			})
		}
	}
}

// TestExportFormatForModel_BSGBatIsUltrasonic verifies that a BSG-BAT clip at its
// 384 kHz analysis rate exports as the configured lossless ultrasonic format, while
// a bird model at the same rate keeps the lossy Export.Type.
func TestExportFormatForModel_BSGBatIsUltrasonic(t *testing.T) {
	t.Parallel()

	export := &conf.ExportSettings{Type: "mp3", UltrasonicType: "flac"}
	const sourceRate = 384000

	assert.Equal(t, "flac", exportFormatForModel(detection.ModelNameBSGBat, "0.21", sourceRate, export),
		"a BSG-BAT capture above the analysis rate uses UltrasonicType")
	assert.Equal(t, "mp3", exportFormatForModel("BirdNET", "2.4", sourceRate, export),
		"a bird model keeps Export.Type whatever the rate")
}

// TestResolveExportFormat_Boundary pins the analysis-rate boundary with hardcoded
// expectations, independent of the re-derived table above, so an off-by-one in the
// production `sourceRate > conf.SampleRate` comparison is caught.
func TestResolveExportFormat_Boundary(t *testing.T) {
	t.Parallel()

	export := &conf.ExportSettings{Type: "mp3", UltrasonicType: "flac"}

	assert.Equal(t, "mp3", resolveExportFormat(true, conf.SampleRate, export),
		"a bat capture at exactly the analysis rate uses Export.Type (not ultrasonic)")
	assert.Equal(t, "flac", resolveExportFormat(true, conf.SampleRate+1, export),
		"a bat capture just above the analysis rate uses UltrasonicType")
	assert.Equal(t, "mp3", resolveExportFormat(false, 384000, export),
		"a non-bat capture never uses UltrasonicType, whatever the rate")
}

// TestReplaceExtension verifies the file extension replacement helper.
func TestReplaceExtension(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		path     string
		newExt   string
		expected string
	}{
		{"mp3_to_wav", "/audio/bird.mp3", ".wav", "/audio/bird.wav"},
		{"opus_to_wav", "/audio/bat.opus", ".wav", "/audio/bat.wav"},
		{"no_extension", "/audio/clip", ".wav", "/audio/clip.wav"},
		{"nested_path", "/data/2026/05/bat-256k.mp3", ".wav", "/data/2026/05/bat-256k.wav"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, replaceExtension(tt.path, tt.newExt))
		})
	}
}
