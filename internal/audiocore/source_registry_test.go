package audiocore

import (
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Named RTSP transport values for tests.
const (
	transportTCP = "tcp"
	transportUDP = "udp"
)

// newTestRegistry creates a SourceRegistry with the package logger for tests.
func newTestRegistry(t *testing.T) *SourceRegistry {
	t.Helper()
	return NewSourceRegistry(GetLogger())
}

// TestSourceRegistry_RegisterAndGet verifies that a registered source can be
// retrieved by both ID and connection string.
func TestSourceRegistry_RegisterAndGet(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	cfg := &SourceConfig{
		ConnectionString: "rtsp://192.168.1.10/stream",
		SampleRate:       48000,
		BitDepth:         16,
		Channels:         1,
	}

	src, err := r.Register(cfg)
	require.NoError(t, err)
	require.NotNil(t, src)
	assert.NotEmpty(t, src.ID)
	assert.Equal(t, SourceTypeRTSP, src.Type)
	assert.Equal(t, 48000, src.SampleRate)
	assert.Equal(t, 16, src.BitDepth)
	assert.Equal(t, 1, src.Channels)

	// Retrieve by ID
	got, ok := r.Get(src.ID)
	require.True(t, ok)
	assert.Equal(t, src.ID, got.ID)

	// Retrieve by connection string
	gotByConn, ok := r.GetByConnection(cfg.ConnectionString)
	require.True(t, ok)
	assert.Equal(t, src.ID, gotByConn.ID)
}

// TestSourceRegistry_RegisterDuplicate verifies that registering the same
// connection string twice returns the existing source.
func TestSourceRegistry_RegisterDuplicate(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	cfg := &SourceConfig{
		ConnectionString: "rtsp://192.168.1.20/cam1",
	}

	first, err := r.Register(cfg)
	require.NoError(t, err)

	second, err := r.Register(cfg)
	require.NoError(t, err)

	assert.Equal(t, first.ID, second.ID, "duplicate registration must return existing source")

	// Should still be only one source in the registry
	list := r.List()
	assert.Len(t, list, 1)
}

// TestSourceRegistry_Unregister verifies that a source can be removed.
func TestSourceRegistry_Unregister(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	src, err := r.Register(&SourceConfig{ConnectionString: "rtsp://192.168.1.30/stream"})
	require.NoError(t, err)

	err = r.Unregister(src.ID)
	require.NoError(t, err)

	_, ok := r.Get(src.ID)
	assert.False(t, ok, "source should no longer exist after unregister")

	_, ok = r.GetByConnection("rtsp://192.168.1.30/stream")
	assert.False(t, ok, "connection map should be cleaned up after unregister")
}

// TestSourceRegistry_UnregisterNotFound verifies that unregistering a
// non-existent ID returns ErrSourceNotFound.
func TestSourceRegistry_UnregisterNotFound(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	err := r.Unregister("nonexistent-id")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrSourceNotFound)
}

// TestSourceRegistry_List verifies that List returns all sources in sorted order.
func TestSourceRegistry_List(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	conns := []string{
		"rtsp://cam3.example.com/stream",
		"rtsp://cam1.example.com/stream",
		"rtsp://cam2.example.com/stream",
	}
	for _, c := range conns {
		_, err := r.Register(&SourceConfig{ConnectionString: c})
		require.NoError(t, err)
	}

	list := r.List()
	assert.Len(t, list, 3)

	// Verify sorted by DisplayName
	names := make([]string, len(list))
	for i, s := range list {
		names[i] = s.DisplayName
	}
	assert.True(t, slices.IsSorted(names), "List() should return sources sorted by DisplayName")
}

// TestSourceRegistry_EventListeners verifies that SourceAdded and SourceRemoved
// events fire when a source is registered and unregistered.
func TestSourceRegistry_EventListeners(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	var mu sync.Mutex
	var received []SourceEvent

	r.AddListener(func(e SourceEvent) {
		mu.Lock()
		defer mu.Unlock()
		received = append(received, e)
	})

	src, err := r.Register(&SourceConfig{ConnectionString: "rtsp://events.example.com/stream"})
	require.NoError(t, err)

	err = r.Unregister(src.ID)
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()

	require.Len(t, received, 2)
	assert.Equal(t, SourceAdded, received[0].Type)
	assert.Equal(t, src.ID, received[0].SourceID)
	assert.Equal(t, SourceRemoved, received[1].Type)
	assert.Equal(t, src.ID, received[1].SourceID)
}

// TestSourceRegistry_UpdateState verifies that UpdateState changes the source
// state and fires a SourceStateChanged event.
func TestSourceRegistry_UpdateState(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	var mu sync.Mutex
	var received []SourceEvent

	r.AddListener(func(e SourceEvent) {
		mu.Lock()
		defer mu.Unlock()
		received = append(received, e)
	})

	src, err := r.Register(&SourceConfig{ConnectionString: "rtsp://state.example.com/stream"})
	require.NoError(t, err)

	err = r.UpdateState(src.ID, SourceRunning)
	require.NoError(t, err)

	// Verify state was updated
	got, ok := r.Get(src.ID)
	require.True(t, ok)
	assert.Equal(t, SourceRunning, got.State)

	mu.Lock()
	defer mu.Unlock()

	// First event is SourceAdded, second is SourceStateChanged
	require.Len(t, received, 2)
	assert.Equal(t, SourceStateChanged, received[1].Type)
	assert.Equal(t, src.ID, received[1].SourceID)
}

// TestSourceRegistry_UpdateState_NotFound verifies that UpdateState returns
// ErrSourceNotFound for an unknown ID.
func TestSourceRegistry_UpdateState_NotFound(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	err := r.UpdateState("nonexistent-id", SourceRunning)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrSourceNotFound)
}

// TestSourceRegistry_ConcurrentAccess verifies the registry is safe under
// concurrent goroutines with the race detector.
func TestSourceRegistry_ConcurrentAccess(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	const goroutines = 20
	var wg sync.WaitGroup

	for i := range goroutines {
		wg.Go(func() {
			conn := fmt.Sprintf("rtsp://cam%d.example.com/stream", i)
			src, err := r.Register(&SourceConfig{ConnectionString: conn})
			if err != nil {
				return
			}
			_ = r.List()
			_, _ = r.Get(src.ID)
			_, _ = r.GetByConnection(conn)
		})
	}
	wg.Wait()

	list := r.List()
	assert.LessOrEqual(t, len(list), goroutines)
}

// TestSourceRegistry_RegisterCopiesGain verifies that the Gain field from SourceConfig
// is correctly copied into the registered AudioSource.
func TestSourceRegistry_RegisterCopiesGain(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	cfg := &SourceConfig{
		ConnectionString: "hw:1,0",
		Type:             SourceTypeAudioCard,
		SampleRate:       48000,
		BitDepth:         16,
		Channels:         1,
		Gain:             6.5,
	}

	src, err := r.Register(cfg)
	require.NoError(t, err)
	require.NotNil(t, src)
	assert.InDelta(t, 6.5, src.Gain, 1e-9, "registered AudioSource.Gain must match SourceConfig.Gain")
}

// TestSourceRegistry_RegisterDefaultGain verifies that Gain defaults to 0 when not set.
func TestSourceRegistry_RegisterDefaultGain(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	cfg := &SourceConfig{
		ConnectionString: "rtsp://192.168.1.50/stream",
		SampleRate:       48000,
		BitDepth:         16,
		Channels:         1,
	}

	src, err := r.Register(cfg)
	require.NoError(t, err)
	require.NotNil(t, src)
	assert.InDelta(t, 0.0, src.Gain, 1e-9, "Gain should default to 0 when not specified")
}

// TestSourceRegistry_UpdateDisplayName verifies that UpdateDisplayName changes
// the display name, fires SourceReconfigured, and returns true.
func TestSourceRegistry_UpdateDisplayName(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	var mu sync.Mutex
	var received []SourceEvent

	r.AddListener(func(e SourceEvent) {
		mu.Lock()
		defer mu.Unlock()
		received = append(received, e)
	})

	src, err := r.Register(&SourceConfig{
		DisplayName:      "Old Name",
		ConnectionString: "hw:0,0",
		Type:             SourceTypeAudioCard,
	})
	require.NoError(t, err)

	updated := r.UpdateDisplayName(src.ID, "New Name")
	assert.True(t, updated, "should return true when name changes")

	got, ok := r.Get(src.ID)
	require.True(t, ok)
	assert.Equal(t, "New Name", got.DisplayName)

	mu.Lock()
	defer mu.Unlock()

	// Events: SourceAdded + SourceReconfigured
	require.Len(t, received, 2)
	assert.Equal(t, SourceReconfigured, received[1].Type)
	assert.Equal(t, src.ID, received[1].SourceID)
	assert.Equal(t, "New Name", received[1].Source.DisplayName)
}

// TestSourceRegistry_UpdateDisplayName_NoOp verifies that UpdateDisplayName
// returns false and fires no event when the name is unchanged.
func TestSourceRegistry_UpdateDisplayName_NoOp(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	var mu sync.Mutex
	var received []SourceEvent

	r.AddListener(func(e SourceEvent) {
		mu.Lock()
		defer mu.Unlock()
		received = append(received, e)
	})

	src, err := r.Register(&SourceConfig{
		DisplayName:      "Same Name",
		ConnectionString: "hw:1,0",
		Type:             SourceTypeAudioCard,
	})
	require.NoError(t, err)

	updated := r.UpdateDisplayName(src.ID, "Same Name")
	assert.False(t, updated, "should return false when name is unchanged")

	mu.Lock()
	defer mu.Unlock()

	// Only SourceAdded, no SourceReconfigured
	assert.Len(t, received, 1)
	assert.Equal(t, SourceAdded, received[0].Type)
}

// TestSourceRegistry_UpdateDisplayName_NotFound verifies that UpdateDisplayName
// returns false for an unknown source ID.
func TestSourceRegistry_UpdateDisplayName_NotFound(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	updated := r.UpdateDisplayName("nonexistent-id", "Any Name")
	assert.False(t, updated)
}

// TestSourceRegistry_ConnectionStringByID verifies that ConnectionStringByID
// returns the raw connection string while Get still strips it.
func TestSourceRegistry_ConnectionStringByID(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	const rawURL = "rtsp://admin:secret@192.168.1.10/stream"

	src, err := r.Register(&SourceConfig{ConnectionString: rawURL})
	require.NoError(t, err)

	// ConnectionStringByID returns the raw URL (credentials included)
	connStr, ok := r.ConnectionStringByID(src.ID)
	require.True(t, ok)
	assert.Equal(t, rawURL, connStr)

	// Get returns a safe copy with the connection string stripped
	safeCopy, ok := r.Get(src.ID)
	require.True(t, ok)
	safeConn, err := safeCopy.GetConnectionString()
	require.Error(t, err, "safe copy should return an error for empty connection string")
	assert.Empty(t, safeConn)
}

// TestSourceRegistry_ConnectionStringByID_NotFound verifies that
// ConnectionStringByID returns false for an unknown source ID.
func TestSourceRegistry_ConnectionStringByID_NotFound(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	connStr, ok := r.ConnectionStringByID("nonexistent-id")
	assert.False(t, ok)
	assert.Empty(t, connStr)
}

// TestGenerateSourceID_Deterministic verifies that the same inputs always produce the same ID.
func TestGenerateSourceID_Deterministic(t *testing.T) {
	t.Parallel()

	id1 := generateSourceID(SourceTypeRTSP, "rtsp://192.168.1.10/stream")
	id2 := generateSourceID(SourceTypeRTSP, "rtsp://192.168.1.10/stream")
	assert.Equal(t, id1, id2, "same connection string must produce the same ID")
}

// TestGenerateSourceID_DifferentInputs verifies that different connection strings produce different IDs.
func TestGenerateSourceID_DifferentInputs(t *testing.T) {
	t.Parallel()

	id1 := generateSourceID(SourceTypeRTSP, "rtsp://192.168.1.10/stream1")
	id2 := generateSourceID(SourceTypeRTSP, "rtsp://192.168.1.10/stream2")
	assert.NotEqual(t, id1, id2, "different connection strings must produce different IDs")
}

// TestGenerateSourceID_Format verifies the ID format is {type}_{8 hex chars}.
func TestGenerateSourceID_Format(t *testing.T) {
	t.Parallel()

	id := generateSourceID(SourceTypeRTSP, "rtsp://192.168.1.10/stream")
	assert.Regexp(t, `^rtsp_[0-9a-f]{8}$`, id, "ID must match format {type}_{8 hex chars}")
}

// TestGenerateSourceID_IncludesType verifies that the ID prefix matches the source type.
func TestGenerateSourceID_IncludesType(t *testing.T) {
	t.Parallel()

	id := generateSourceID(SourceTypeAudioCard, "hw:1,0")
	assert.Regexp(t, `^audio_card_[0-9a-f]{8}$`, id, "ID must include the source type prefix")
}

// TestSourceRegistry_TypeDetection verifies that source types are detected from connection strings.
func TestSourceRegistry_TypeDetection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		conn     string
		wantType SourceType
	}{
		{"RTSP", "rtsp://192.168.1.1/stream", SourceTypeRTSP},
		{"RTSPS", "rtsps://192.168.1.1/stream", SourceTypeRTSP},
		{"HTTP", "http://example.com/audio.mp3", SourceTypeHTTP},
		{"HTTPS", "https://example.com/audio.mp3", SourceTypeHTTP},
		{"HLS", "https://example.com/playlist.m3u8", SourceTypeHLS},
		{"RTMP", "rtmp://rtmp.example.com/live", SourceTypeRTMP},
		{"UDP", "udp://239.0.0.1:1234", SourceTypeUDP},
		{"AudioCard", "hw:0,0", SourceTypeAudioCard},
		{"Default", "default", SourceTypeAudioCard},
		{"File", "/path/to/audio.wav", SourceTypeFile},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newTestRegistry(t)
			src, err := r.Register(&SourceConfig{ConnectionString: tt.conn})
			require.NoError(t, err)
			assert.Equal(t, tt.wantType, src.Type)
		})
	}
}

// TestSourceRegistry_SyncReconfiguredParams verifies the reconfigure write-back:
// the mode fields are always overwritten and the probed source-shape fields are
// only overwritten when the new value is non-zero. Without this write-back a
// mode-only edit would re-trigger reconfigure on every later cycle and
// quiet-hours resume would rebuild the stream from a stale entry.
func TestSourceRegistry_SyncReconfiguredParams(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	src, err := r.Register(&SourceConfig{
		ConnectionString: "rtsp://sync.example.com/stream",
		ChannelMode:      "downmix",
		MediaMode:        "auto",
		Transport:        transportTCP,
		SourceSampleRate: 48000,
		SourceChannels:   2,
	})
	require.NoError(t, err)

	// New type/mode/transport plus non-zero shape overwrites all fields, including the
	// estimated marker, which tracks the rate it describes (#4350).
	ok := r.SyncReconfiguredParams(src.ID, SourceTypeHLS, "left", "full-stream", transportUDP, 44100, 1, true)
	require.True(t, ok)

	got, ok := r.Get(src.ID)
	require.True(t, ok)
	assert.Equal(t, SourceTypeHLS, got.Type, "type must be written back")
	assert.Equal(t, "left", got.ChannelMode, "channel mode must be written back")
	assert.Equal(t, "full-stream", got.MediaMode, "media mode must be written back")
	assert.Equal(t, transportUDP, got.Transport, "transport must be written back so a later reload does not re-trigger reconfigure")
	assert.Equal(t, 44100, got.SourceSampleRate, "non-zero source sample rate must be written back")
	assert.Equal(t, 1, got.SourceChannels, "non-zero source channels must be written back")
	assert.True(t, got.SourceSampleRateEstimated, "estimated marker must be written back with a non-zero rate")

	// Zero-valued shape and an unset type must NOT clobber the known values (mirrors the
	// "desired != 0" guard in sourceNeedsReconfigure); modes/transport are always
	// written. The estimated marker must not be cleared either, since it belongs to
	// the retained rate.
	ok = r.SyncReconfiguredParams(src.ID, "", "right", "audio-only", transportTCP, 0, 0, false)
	require.True(t, ok)

	got, ok = r.Get(src.ID)
	require.True(t, ok)
	assert.Equal(t, SourceTypeHLS, got.Type, "an empty type must not clobber the known one")
	assert.Equal(t, "right", got.ChannelMode)
	assert.Equal(t, "audio-only", got.MediaMode)
	assert.Equal(t, transportTCP, got.Transport)
	assert.Equal(t, 44100, got.SourceSampleRate, "zero source sample rate must not clobber the known value")
	assert.Equal(t, 1, got.SourceChannels, "zero source channels must not clobber the known value")
	assert.True(t, got.SourceSampleRateEstimated, "estimated marker must not be cleared when the rate is not rewritten")

	// A subsequent successful re-probe (non-zero rate, estimated=false) must clear
	// the marker, so a recovered source stops force-resampling.
	ok = r.SyncReconfiguredParams(src.ID, SourceTypeUnknown, "right", "audio-only", transportTCP, 96000, 2, false)
	require.True(t, ok)

	got, ok = r.Get(src.ID)
	require.True(t, ok)
	assert.Equal(t, SourceTypeHLS, got.Type, "an unknown type must not clobber the known one")
	assert.Equal(t, 96000, got.SourceSampleRate, "successful re-probe must write the new rate")
	assert.False(t, got.SourceSampleRateEstimated, "successful re-probe must clear the estimated marker")
}

// TestSourceRegistry_SyncReconfiguredParams_NotFound verifies the write-back
// reports false for an unknown source ID.
func TestSourceRegistry_SyncReconfiguredParams_NotFound(t *testing.T) {
	t.Parallel()
	r := newTestRegistry(t)

	assert.False(t, r.SyncReconfiguredParams("nonexistent-id", SourceTypeRTSP, "left", "full-stream", transportTCP, 48000, 1, false))
}

// TestSourceRegistry_TransitionState pins the compare-and-set contract: the
// state changes and an event fires only when the current state equals from.
func TestSourceRegistry_TransitionState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		current   SourceState
		from      SourceState
		to        SourceState
		wantOK    bool
		wantState SourceState
	}{
		{"matching from applies", SourceStarting, SourceStarting, SourceRunning, true, SourceRunning},
		{"to is honoured", SourceRunning, SourceRunning, SourceStopped, true, SourceStopped},
		{"non-matching from is ignored", SourceStopped, SourceStarting, SourceRunning, false, SourceStopped},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := newTestRegistry(t)

			var mu sync.Mutex
			var received []SourceEvent
			r.AddListener(func(e SourceEvent) {
				mu.Lock()
				defer mu.Unlock()
				received = append(received, e)
			})

			src, err := r.Register(&SourceConfig{ConnectionString: "rtsp://cas-" + tt.name + ".example.com/stream"})
			require.NoError(t, err)
			require.NoError(t, r.UpdateState(src.ID, tt.current))
			mu.Lock()
			received = received[:0]
			mu.Unlock()

			assert.Equal(t, tt.wantOK, r.TransitionState(src.ID, tt.from, tt.to))

			got, ok := r.Get(src.ID)
			require.True(t, ok)
			assert.Equal(t, tt.wantState, got.State)

			mu.Lock()
			defer mu.Unlock()
			if tt.wantOK {
				require.Len(t, received, 1)
				assert.Equal(t, SourceStateChanged, received[0].Type)
			} else {
				assert.Empty(t, received)
			}
		})
	}

	t.Run("unknown ID returns false", func(t *testing.T) {
		t.Parallel()
		r := newTestRegistry(t)
		assert.False(t, r.TransitionState("missing", SourceStarting, SourceRunning))
	})
}
