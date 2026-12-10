package processor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/audiocore/audioformat"
	"github.com/tphakala/birdnet-go/internal/audiocore/clipenc"
	"github.com/tphakala/birdnet-go/internal/conf"
)

// A shape go-mp3 accepts is encoded natively and the written file is a bare MP3
// frame stream (no ID3 or container).
func TestEncodeClip_MP3EncodesNatively(t *testing.T) {
	a := newExportTestAction(t, "96k")

	out := filepath.Join(t.TempDir(), "clip.mp3")
	encoder, err := a.encodeClip(t.Context(), conf.SampleRate, audioformat.MP3, out)
	require.NoError(t, err)
	assert.Equal(t, clipenc.NativeMP3, encoder.Encoder, "the clip must record which encoder ran")
	assert.Equal(t, 96, encoder.BitrateKbps, "the recorded bitrate must be the effective one")

	b, err := os.ReadFile(out) //nolint:gosec // test-controlled path
	require.NoError(t, err)
	require.Greater(t, len(b), 4, "MP3 stream truncated")
	assert.Equal(t, byte(0xFF), b[0], "native MP3 output must start with a frame sync byte")
	assert.Equal(t, byte(0xE0), b[1]&0xE0, "second byte must carry the 11-bit frame sync")
}

// A native MP3 clip encoded at a non-MPEG-1 configured bitrate records the rounded
// bitrate that was actually used, so the encoding log matches the file on disk.
func TestEncodeClip_NativeMP3RoundsBitrate(t *testing.T) {
	a := newExportTestAction(t, "100k")
	out := filepath.Join(t.TempDir(), "clip.mp3")
	encoder, err := a.encodeClip(t.Context(), conf.SampleRate, audioformat.MP3, out)
	require.NoError(t, err)
	assert.Equal(t, clipenc.NativeMP3, encoder.Encoder, "100k is rounded, so the clip stays native MP3")
	assert.Equal(t, 96, encoder.BitrateKbps, "100k rounds to the nearest MPEG-1 rate, 96k")
}
