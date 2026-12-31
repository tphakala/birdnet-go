package analysis

import (
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/tphakala/birdnet-go/internal/audiocore"
	"github.com/tphakala/birdnet-go/internal/audiocore/buffer"
	"github.com/tphakala/birdnet-go/internal/classifier"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/logger"
)

// Named RTSP transport values for tests, so the diff/resolution cases avoid raw
// magic strings.
const (
	transportTCP = "tcp"
	transportUDP = "udp"
)

func TestSourceNeedsReconfigure(t *testing.T) {
	t.Parallel()

	// estimateTestRate is the high (bat) source rate shared by the estimated-marker
	// cases below; a named constant keeps the running and desired fixtures from
	// diverging.
	const estimateTestRate = 250000

	tests := []struct {
		name     string
		running  *audiocore.AudioSource
		desired  *audiocore.SourceConfig
		expected bool
	}{
		{
			name: "same config, no reconfigure needed",
			running: &audiocore.AudioSource{
				SampleRate: 48000,
				BitDepth:   16,
				Channels:   1,
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000,
				BitDepth:   16,
				Channels:   1,
			},
			expected: false,
		},
		{
			// A fresh probe confirming the rate clears the estimate marker, so the
			// same-rate estimated->fresh transition must reconfigure to stop the
			// forced resampling (#4350).
			name: "estimate confirmed by fresh same-rate probe reconfigures",
			running: &audiocore.AudioSource{
				SampleRate: estimateTestRate, SourceSampleRate: estimateTestRate, SourceSampleRateEstimated: true,
				BitDepth: 16, Channels: 1,
			},
			desired: &audiocore.SourceConfig{
				SampleRate: estimateTestRate, SourceSampleRate: estimateTestRate, SourceSampleRateEstimated: false,
				BitDepth: 16, Channels: 1,
			},
			expected: true,
		},
		{
			// A probe blipping during an unrelated hot-reload must NOT restart a
			// healthy stream just to enter estimated mode (avoids reconfigure churn).
			name: "same-rate probe blip re-estimating does not reconfigure",
			running: &audiocore.AudioSource{
				SampleRate: estimateTestRate, SourceSampleRate: estimateTestRate, SourceSampleRateEstimated: false,
				BitDepth: 16, Channels: 1,
			},
			desired: &audiocore.SourceConfig{
				SampleRate: estimateTestRate, SourceSampleRate: estimateTestRate, SourceSampleRateEstimated: true,
				BitDepth: 16, Channels: 1,
			},
			expected: false,
		},
		{
			name: "same-rate both estimated is a no-op",
			running: &audiocore.AudioSource{
				SampleRate: estimateTestRate, SourceSampleRate: estimateTestRate, SourceSampleRateEstimated: true,
				BitDepth: 16, Channels: 1,
			},
			desired: &audiocore.SourceConfig{
				SampleRate: estimateTestRate, SourceSampleRate: estimateTestRate, SourceSampleRateEstimated: true,
				BitDepth: 16, Channels: 1,
			},
			expected: false,
		},
		{
			// Both types accept the same URL, so an edit of the type alone reaches
			// the diff.
			name: "stream type changed",
			running: &audiocore.AudioSource{
				Type: audiocore.SourceTypeHTTP, SampleRate: 48000, BitDepth: 16, Channels: 1,
			},
			desired: &audiocore.SourceConfig{
				Type: audiocore.SourceTypeHLS, SampleRate: 48000, BitDepth: 16, Channels: 1,
			},
			expected: true,
		},
		{
			// The registry holds the detected type, which an empty desired type can
			// never match.
			name: "empty desired type keeps the current type",
			running: &audiocore.AudioSource{
				Type: audiocore.SourceTypeHTTP, SampleRate: 48000, BitDepth: 16, Channels: 1,
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000, BitDepth: 16, Channels: 1,
			},
			expected: false,
		},
		{
			name: "unknown desired type keeps the current type",
			running: &audiocore.AudioSource{
				Type: audiocore.SourceTypeHTTP, SampleRate: 48000, BitDepth: 16, Channels: 1,
			},
			desired: &audiocore.SourceConfig{
				Type: audiocore.SourceTypeUnknown, SampleRate: 48000, BitDepth: 16, Channels: 1,
			},
			expected: false,
		},
		{
			name: "sample rate changed",
			running: &audiocore.AudioSource{
				SampleRate: 48000,
				BitDepth:   16,
				Channels:   1,
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 96000,
				BitDepth:   16,
				Channels:   1,
			},
			expected: true,
		},
		{
			name: "bit depth changed",
			running: &audiocore.AudioSource{
				SampleRate: 48000,
				BitDepth:   16,
				Channels:   1,
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000,
				BitDepth:   32,
				Channels:   1,
			},
			expected: true,
		},
		{
			name: "channels changed",
			running: &audiocore.AudioSource{
				SampleRate: 48000,
				BitDepth:   16,
				Channels:   1,
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000,
				BitDepth:   16,
				Channels:   2,
			},
			expected: true,
		},
		{
			// Unset and explicit "downmix" produce identical FFmpeg args, so the
			// transition must not trigger a stream restart.
			name: "channel mode unset to downmix is a no-op",
			running: &audiocore.AudioSource{
				SampleRate: 48000, BitDepth: 16, Channels: 1, ChannelMode: "",
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000, BitDepth: 16, Channels: 1, ChannelMode: string(conf.ChannelModeDownmix),
			},
			expected: false,
		},
		{
			name: "channel mode downmix to left changes",
			running: &audiocore.AudioSource{
				SampleRate: 48000, BitDepth: 16, Channels: 2, ChannelMode: string(conf.ChannelModeDownmix),
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000, BitDepth: 16, Channels: 2, ChannelMode: string(conf.ChannelModeLeft),
			},
			expected: true,
		},
		{
			name: "channel mode left to right changes",
			running: &audiocore.AudioSource{
				SampleRate: 48000, BitDepth: 16, Channels: 2, ChannelMode: string(conf.ChannelModeLeft),
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000, BitDepth: 16, Channels: 2, ChannelMode: string(conf.ChannelModeRight),
			},
			expected: true,
		},
		{
			// Unset and explicit "full-stream" produce identical FFmpeg args (the
			// default is full-stream), so the transition must not restart the stream.
			name: "media mode unset to full-stream is a no-op",
			running: &audiocore.AudioSource{
				SampleRate: 48000, BitDepth: 16, Channels: 1, MediaMode: "",
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000, BitDepth: 16, Channels: 1, MediaMode: string(conf.MediaModeFullStream),
			},
			expected: false,
		},
		{
			name: "media mode full-stream to auto changes",
			running: &audiocore.AudioSource{
				SampleRate: 48000, BitDepth: 16, Channels: 1, MediaMode: string(conf.MediaModeFullStream),
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000, BitDepth: 16, Channels: 1, MediaMode: string(conf.MediaModeAuto),
			},
			expected: true,
		},
		{
			name: "media mode unset to audio-only changes",
			running: &audiocore.AudioSource{
				SampleRate: 48000, BitDepth: 16, Channels: 1, MediaMode: "",
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000, BitDepth: 16, Channels: 1, MediaMode: string(conf.MediaModeAudioOnly),
			},
			expected: true,
		},
		{
			// Both sides carry the resolved concrete transport, so equal values
			// are a no-op. This is the common case after buildSourceConfigsWithModels
			// resolves the transport.
			name: "transport unchanged is a no-op",
			running: &audiocore.AudioSource{
				SampleRate: 48000, BitDepth: 16, Channels: 1, Transport: transportTCP,
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000, BitDepth: 16, Channels: 1, Transport: transportTCP,
			},
			expected: false,
		},
		{
			// Non-RTSP sources carry no transport on either side; empty vs empty
			// must not be seen as a change.
			name: "empty transport both sides is a no-op",
			running: &audiocore.AudioSource{
				SampleRate: 48000, BitDepth: 16, Channels: 1, Transport: "",
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000, BitDepth: 16, Channels: 1, Transport: "",
			},
			expected: false,
		},
		{
			// The issue #4240 hot-reload path: a stream running on the global "udp"
			// (resolved to a concrete "udp" on both sides) edited to explicit "tcp"
			// MUST restart. A hardcoded empty->tcp canonicalization would mask this.
			name: "transport udp to tcp changes",
			running: &audiocore.AudioSource{
				SampleRate: 48000, BitDepth: 16, Channels: 1, Transport: transportUDP,
			},
			desired: &audiocore.SourceConfig{
				SampleRate: 48000, BitDepth: 16, Channels: 1, Transport: transportTCP,
			},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := sourceNeedsReconfigure(tt.running, tt.desired)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// newModelTestBufferManager creates a buffer.Manager with analysis buffers allocated
// for the given (sourceID, modelID) pairs. Each buffer is allocated with
// minimal dimensions suitable for testing.
func newModelTestBufferManager(t *testing.T, pairs [][2]string) *buffer.Manager {
	t.Helper()
	mgr := buffer.NewManager(logger.NewSlogLogger(io.Discard, logger.LogLevelError, time.UTC))
	for _, p := range pairs {
		err := mgr.AllocateAnalysis(p[0], p[1], 1024, 0, 512)
		assert.NoError(t, err)
	}
	return mgr
}

func TestSourceModelsChanged(t *testing.T) {
	t.Parallel()

	const (
		src       = "rtsp_abc123"
		birdnetID = "BirdNET_V2.4"
		perchID   = "Perch_V2"
	)

	loaded := map[string]classifier.ModelInfo{
		birdnetID: {ID: birdnetID},
		perchID:   {ID: perchID},
	}

	tests := []struct {
		name             string
		currentModels    [][2]string // (sourceID, modelID) pairs for buffer allocation
		desiredConfigIDs []string
		defaultIDs       []string // DefaultTargets() IDs a fallback source resolves to
		expected         bool
	}{
		{
			name:             "no change, single model",
			currentModels:    [][2]string{{src, birdnetID}},
			desiredConfigIDs: []string{"birdnet"},
			defaultIDs:       []string{birdnetID},
			expected:         false,
		},
		{
			name:             "no change, both models",
			currentModels:    [][2]string{{src, birdnetID}, {src, perchID}},
			desiredConfigIDs: []string{"birdnet", "perch_v2"},
			defaultIDs:       []string{birdnetID},
			expected:         false,
		},
		{
			name:             "perch added",
			currentModels:    [][2]string{{src, birdnetID}},
			desiredConfigIDs: []string{"birdnet", "perch_v2"},
			defaultIDs:       []string{birdnetID},
			expected:         true,
		},
		{
			name:             "perch removed",
			currentModels:    [][2]string{{src, birdnetID}, {src, perchID}},
			desiredConfigIDs: []string{"birdnet"},
			defaultIDs:       []string{birdnetID},
			expected:         true,
		},
		{
			name:             "model swapped",
			currentModels:    [][2]string{{src, birdnetID}},
			desiredConfigIDs: []string{"perch_v2"},
			defaultIDs:       []string{birdnetID},
			expected:         true,
		},
		{
			name:             "empty desired falls back to defaults, no change",
			currentModels:    [][2]string{{src, birdnetID}},
			desiredConfigIDs: []string{},
			defaultIDs:       []string{birdnetID},
			expected:         false,
		},
		{
			name:             "empty desired falls back to defaults, perch stale",
			currentModels:    [][2]string{{src, birdnetID}, {src, perchID}},
			desiredConfigIDs: []string{},
			defaultIDs:       []string{birdnetID},
			expected:         true,
		},
		{
			name:             "unknown config ID ignored, no effective change",
			currentModels:    [][2]string{{src, birdnetID}},
			desiredConfigIDs: []string{"birdnet", "unknown_model"},
			defaultIDs:       []string{birdnetID},
			expected:         false,
		},
		{
			// Multi-model defaults (Phase 4): a fallback source resolves to every
			// default target, so both default buffers present is unchanged. Before
			// PR 1 this would have stormed (defaults were a single model).
			name:             "multi-model defaults, both default buffers present, no change",
			currentModels:    [][2]string{{src, birdnetID}, {src, perchID}},
			desiredConfigIDs: nil,
			defaultIDs:       []string{birdnetID, perchID},
			expected:         false,
		},
		{
			name:             "multi-model defaults, one default buffer missing, changed",
			currentModels:    [][2]string{{src, birdnetID}},
			desiredConfigIDs: nil,
			defaultIDs:       []string{birdnetID, perchID},
			expected:         true,
		},
		{
			// Phase 4 preserves I1: an unresolvable non-empty list falls back to the
			// first default only (v2.4), never fanning out to a loaded secondary.
			name:             "unresolvable list falls back to v2.4 only, matching a v2.4 source",
			currentModels:    [][2]string{{src, birdnetID}},
			desiredConfigIDs: []string{"unknown_model"},
			defaultIDs:       []string{birdnetID, perchID},
			expected:         false,
		},
		{
			name:             "unresolvable list does not fan out; the stale perch buffer is a change",
			currentModels:    [][2]string{{src, birdnetID}, {src, perchID}},
			desiredConfigIDs: []string{"unknown_model"},
			defaultIDs:       []string{birdnetID, perchID},
			expected:         true,
		},
		{
			name:             "no defaults and no buffers, no change",
			currentModels:    nil,
			desiredConfigIDs: nil,
			defaultIDs:       nil,
			expected:         false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			mgr := newModelTestBufferManager(t, tt.currentModels)
			result := sourceModelsChanged(mgr, src, tt.desiredConfigIDs, loaded, tt.defaultIDs)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestResolveDesiredModelSet(t *testing.T) {
	t.Parallel()

	loaded := map[string]classifier.ModelInfo{
		"BirdNET_V2.4": {ID: "BirdNET_V2.4"},
		"Perch_V2":     {ID: "Perch_V2"},
	}
	defaults := []string{"BirdNET_V2.4"}

	t.Run("resolves known loaded models", func(t *testing.T) {
		t.Parallel()
		set := resolveDesiredModelSet([]string{"birdnet", "perch_v2"}, loaded, defaults)
		assert.True(t, set["BirdNET_V2.4"])
		assert.True(t, set["Perch_V2"])
		assert.Len(t, set, 2)
	})

	t.Run("skips unknown config IDs", func(t *testing.T) {
		t.Parallel()
		set := resolveDesiredModelSet([]string{"birdnet", "unknown"}, loaded, defaults)
		assert.True(t, set["BirdNET_V2.4"])
		assert.Len(t, set, 1)
	})

	t.Run("skips unloaded models", func(t *testing.T) {
		t.Parallel()
		onlyBirdnet := map[string]classifier.ModelInfo{
			"BirdNET_V2.4": {ID: "BirdNET_V2.4"},
		}
		set := resolveDesiredModelSet([]string{"birdnet", "perch_v2"}, onlyBirdnet, defaults)
		assert.True(t, set["BirdNET_V2.4"])
		assert.Len(t, set, 1)
	})

	t.Run("empty config falls back to a single default", func(t *testing.T) {
		t.Parallel()
		set := resolveDesiredModelSet(nil, loaded, defaults)
		assert.True(t, set["BirdNET_V2.4"])
		assert.Len(t, set, 1)
	})

	t.Run("empty config falls back to every default target", func(t *testing.T) {
		t.Parallel()
		set := resolveDesiredModelSet(nil, loaded, []string{"BirdNET_V2.4", "Perch_V2"})
		assert.True(t, set["BirdNET_V2.4"])
		assert.True(t, set["Perch_V2"])
		assert.Len(t, set, 2)
	})

	t.Run("unresolvable non-empty list falls back to the first default only", func(t *testing.T) {
		t.Parallel()
		set := resolveDesiredModelSet([]string{"unknown"}, loaded, []string{"BirdNET_V2.4", "Perch_V2"})
		assert.True(t, set["BirdNET_V2.4"])
		assert.False(t, set["Perch_V2"], "an unresolvable list must not gain a secondary (I1)")
		assert.Len(t, set, 1)
	})

	t.Run("empty config with no defaults yields an empty set with no phantom key", func(t *testing.T) {
		t.Parallel()
		set := resolveDesiredModelSet(nil, loaded, nil)
		assert.Empty(t, set)
		assert.NotContains(t, set, "")
	})
}

func TestSourceModelsChanged_UnloadedModelIgnored(t *testing.T) {
	t.Parallel()

	const src = "rtsp_abc123"

	// Only BirdNET is loaded; Perch is not.
	loadedOnlyBirdnet := map[string]classifier.ModelInfo{
		"BirdNET_V2.4": {ID: "BirdNET_V2.4"},
	}

	mgr := newModelTestBufferManager(t, [][2]string{{src, "BirdNET_V2.4"}})

	// Config requests perch_v2 but it's not loaded: should NOT report a
	// change so we avoid a spurious rebuild on every hot-reload tick.
	changed := sourceModelsChanged(mgr, src, []string{"birdnet", "perch_v2"}, loadedOnlyBirdnet, []string{"BirdNET_V2.4"})
	assert.False(t, changed, "unloaded model in desired config should be ignored")
}
