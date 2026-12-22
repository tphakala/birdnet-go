package transcode

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	aaccodec "github.com/tphakala/go-aac"
	m4a "github.com/tphakala/go-m4a"

	"github.com/tphakala/birdnet-go/internal/audiocore/audioformat"
	"github.com/tphakala/birdnet-go/internal/errors"
)

const (
	// m4aMidFileFrame is a start well after the pre-roll of any early unit.
	m4aMidFileFrame = 40000
	// noisyM4AWindowSeconds is the length of the noisy-window clip.
	noisyM4AWindowSeconds = 3.0
	noisyM4ANoiseAmp      = 0.2
	noisyM4AToneAmp       = 0.2
	noisyM4ASeed          = 11
	// noisyM4ABitrateKbps is low enough for the encoder to use perceptual noise
	// substitution, which it does not at 64 kbit/s and above.
	noisyM4ABitrateKbps = 32
	// hugeEncoderDelay is the largest media_time a version 0 edit list can carry.
	hugeEncoderDelay = math.MaxInt32
)

// m4aInfoOf reads the container info of the m4a file at path.
func m4aInfoOf(t *testing.T, path string) m4a.Info {
	t.Helper()
	f, err := os.Open(path) //nolint:gosec // G304: a test fixture path
	require.NoError(t, err)
	defer func() { assert.NoError(t, f.Close()) }()
	rd, err := m4a.NewReader(f)
	require.NoError(t, err)
	return rd.Info()
}

// cleanM4ABytes writes a mono tone as m4a and returns the file's bytes.
func cleanM4ABytes(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "clean.m4a")
	writeEncoded(t, audioformat.AAC, lossyBitrateKbps, path, tone(testRate, 1, testSeconds, testToneHz, testAmp), testRate)
	return readFile(t, path)
}

func TestDecode_M4AWindowsMatchTheLinearDecode(t *testing.T) {
	t.Parallel()

	path, _ := writeFixture(t, fixtureNamed(t, "m4a"), testRate, testSeconds)
	delay := m4aInfoOf(t, path).EncoderDelay
	total := int64(decodedFrames(t, path))

	// Positions in the decoder's output (priming included), converted to window
	// starts. They cover a start inside the first access units, exact unit
	// boundaries (with two units of pre-roll, 2*FrameSize is the first whose
	// pre-roll is not clamped to unit 0), one frame past a boundary, mid-file, and
	// the last frame.
	positions := []int64{
		delay + 1,
		aaccodec.FrameSize,
		2 * aaccodec.FrameSize,
		3 * aaccodec.FrameSize,
		3*aaccodec.FrameSize + 1,
		delay + m4aMidFileFrame,
	}
	var starts []int64
	for _, pos := range positions {
		if start := pos - delay; start >= 1 {
			starts = append(starts, start)
		}
	}
	starts = append(starts, total-1)
	assertWindowsMatchLinear(t, path, starts)
}

// The AAC writer also runs at 44.1 kHz, where a frame index does not map to a
// whole number of nanoseconds, so the seek's time rounding must still land on
// the frame the forward path discards to.
func TestDecode_M4AWindowsMatchTheLinearDecodeAt44k(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "cd.m4a")
	writeEncoded(t, audioformat.AAC, lossyBitrateKbps, path, tone(referenceCDRate, 1, testSeconds, testToneHz, testAmp), referenceCDRate)
	total := int64(decodedFrames(t, path))
	assertWindowsMatchLinear(t, path, []int64{1, aaccodec.FrameSize + 1, m4aMidFileFrame + 1, total - 1})
}

// A seek to the end of the track reports a frame below the target, which
// positionSource turns into an empty range, rather than an error.
func TestOpenM4A_SeekPastTheEndLandsShort(t *testing.T) {
	t.Parallel()

	path, _ := writeFixture(t, fixtureNamed(t, "m4a"), testRate, testSeconds)
	src := openTestSource(t, path)
	require.Positive(t, src.totalFrames)
	landed, err := src.seek(src.totalFrames + 1)
	require.NoError(t, err)
	assert.Less(t, landed, src.totalFrames+1)
}

// Offsets of the first entry's fields in a version 0 elst box, from its type.
const (
	elstEditDurationOffset = 12 // after the type, version, flags and entry count
	elstMediaTimeOffset    = elstEditDurationOffset + 4
)

// patchEncoderDelay rewrites the media_time of the first elst entry.
func patchEncoderDelay(t *testing.T, data []byte, mediaTime uint32) []byte {
	t.Helper()
	return patchElst(t, data, elstMediaTimeOffset, mediaTime)
}

// patchEditDuration rewrites the segment_duration of the first elst entry.
func patchEditDuration(t *testing.T, data []byte, duration uint32) []byte {
	t.Helper()
	return patchElst(t, data, elstEditDurationOffset, duration)
}

// patchElst rewrites the 32-bit field at offset from the type of a version 0 elst
// box.
func patchElst(t *testing.T, data []byte, offset int, value uint32) []byte {
	t.Helper()
	const elstTypeLen = 4
	idx := bytes.Index(data, []byte("elst"))
	require.GreaterOrEqual(t, idx, 0, "the fixture carries an edit list")
	require.Zero(t, data[idx+elstTypeLen], "only version 0 edit lists are patched")
	out := bytes.Clone(data)
	binary.BigEndian.PutUint32(out[idx+offset:], value)
	return out
}

// patchSttsDelta rewrites the sample_delta of the first stts entry, which
// inflates the media length the file declares.
func patchSttsDelta(t *testing.T, data []byte, delta uint32) []byte {
	t.Helper()
	const (
		sttsTypeLen  = 4
		versionFlags = 4
		entryCount   = 4
		sampleCount  = 4
	)
	idx := bytes.Index(data, []byte("stts"))
	require.GreaterOrEqual(t, idx, 0, "the fixture carries a time-to-sample table")
	out := bytes.Clone(data)
	binary.BigEndian.PutUint32(out[idx+sttsTypeLen+versionFlags+entryCount+sampleCount:], delta)
	return out
}

// go-m4a clamps an edit list media_time to the media length the file declares,
// so the fixture also declares a media length far beyond its real access units:
// the raw delay then reaches openM4A, which must bound it by the units it can
// decode.
func TestOpenM4A_ClampsAHugeEncoderDelay(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "huge-delay.m4a")
	writeBytes(t, path, patchSttsDelta(t, patchEncoderDelay(t, cleanM4ABytes(t), hugeEncoderDelay), math.MaxInt32))
	info := m4aInfoOf(t, path)
	require.Equal(t, int64(hugeEncoderDelay), info.EncoderDelay, "the patch must reach Info.EncoderDelay")

	opened := openTestSource(t, path)
	assert.LessOrEqual(t, opened.skipFrames, int64(info.FrameCount)*aaccodec.FrameSize, "the priming skip is bounded by the decoded length")

	_, err := decode(t.Context(), path, &window{Start: 1, Duration: 1}, 0)
	require.Error(t, err)
	assert.Truef(t, errors.Is(err, ErrEmptyRange) || errors.Is(err, ErrUndecodableSource), "got %v", err)
}

// A noisy clip at a low bitrate is coded with perceptual noise substitution,
// whose noise generator runs across the whole stream. A seek must carry its state
// along for the window to equal the linear decode.
func TestDecode_M4ANoisyWindowsMatchTheLinearDecode(t *testing.T) {
	t.Parallel()

	src := noisePlusTone(noisyM4ASeed, testRate, int(noisyM4AWindowSeconds*testRate), 0, noisyM4ANoiseAmp, noisyM4AToneAmp)
	path := filepath.Join(t.TempDir(), "noisy.m4a")
	writeEncoded(t, audioformat.AAC, noisyM4ABitrateKbps, path, src, testRate)
	assertWindowsMatchLinear(t, path, []int64{1, 5 * aaccodec.FrameSize, m4aMidFileFrame, int64(decodedFrames(t, path)) - 1})
}

// An edit list that presents nothing leaves the length unknown, so the clip
// decodes to its end instead of being reported as empty.
func TestOpenM4A_EmptyEditKeepsTheLengthUnknown(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "empty-edit.m4a")
	writeBytes(t, path, patchEditDuration(t, cleanM4ABytes(t), 0))
	require.Zero(t, m4aInfoOf(t, path).PresentedSamples, "the patch must reach Info.PresentedSamples")

	assert.Equal(t, int64(unknownFrames), openTestSource(t, path).totalFrames)
	whole, err := decode(t.Context(), path, nil, 0)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, whole.Frames(), int(testSeconds*testRate), "all of the audio is decoded")
}
