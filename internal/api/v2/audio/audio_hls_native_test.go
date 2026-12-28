// internal/api/v2/audio/audio_hls_native_test.go
// Tests for the native (FFmpeg-free) HLS serving path.
package audio

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	hls "github.com/tphakala/go-hls"
	"github.com/tphakala/go-hls/aachls"

	"github.com/tphakala/birdnet-go/internal/api/v2/apitest"
	"github.com/tphakala/birdnet-go/internal/audiocore"
	"github.com/tphakala/birdnet-go/internal/audiocore/engine"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/logger/logtest"
	"github.com/tphakala/birdnet-go/internal/testutil"
)

const (
	nativeTestRate     = 48000
	nativeTestChannels = 1

	// feedHoldTime is how long the fake feed holds the muxer before its last
	// write, in the fake time of a synctest bubble.
	feedHoldTime = 50 * time.Millisecond
)

// newNativeMux builds a muxer with the production codec and releases it through
// t.Cleanup, so a require failure mid-test cannot leak the encoder.
func newNativeMux(t *testing.T) *hls.Stream {
	t.Helper()

	mux, err := hls.New(&hls.Config{
		Codec:       aachls.AACLC(),
		SampleRate:  nativeTestRate,
		Channels:    nativeTestChannels,
		BitrateKbps: 128,
	})
	require.NoError(t, err)
	// assert, not require: this runs on the cleanup goroutine, where a
	// require failure would Goexit out of the remaining cleanups.
	t.Cleanup(func() { assert.NoError(t, mux.Close()) })
	return mux
}

// newEmptyNativeStream is for tests that never touch the media window, so they do
// not pay for encoding audio they will not read.
func newEmptyNativeStream(t *testing.T) *HLSStreamInfo {
	t.Helper()
	return &HLSStreamInfo{SourceID: "native_src", mux: newNativeMux(t)}
}

// newNativeTestStream builds a real muxer carrying real encoded audio, so the
// serving paths are exercised against genuine segments rather than stubs.
func newNativeTestStream(t *testing.T, seconds int) *HLSStreamInfo {
	t.Helper()

	mux := newNativeMux(t)

	// Feed in chunks that do not divide the 1024-sample access unit, so the
	// encoder's partial-frame buffering is exercised rather than sidestepped.
	const chunkSamples = 1200
	total := seconds * nativeTestRate
	epoch := time.Date(2026, 7, 23, 9, 0, 0, 0, time.UTC)
	silence := make([]byte, chunkSamples*nativeTestChannels*2)
	for written := 0; written < total; written += chunkSamples {
		n := min(chunkSamples, total-written)
		at := epoch.Add(time.Duration(written) * time.Second / nativeTestRate)
		require.NoError(t, mux.Write(silence[:n*nativeTestChannels*2], at))
	}

	return &HLSStreamInfo{SourceID: "native_src", mux: mux, streamEpoch: epoch}
}

// newNativeTestHandler builds a handler for the native path.
//
// Tests using this must NOT call t.Parallel(). apitest.NewCore publishes into
// the process-global settings snapshot, and Core.CurrentSettings prefers that
// global over the core's own copy, so parallel tests would observe each other's
// settings. The rest of this package follows the same rule.
func newNativeTestHandler(t *testing.T, opts ...apitest.CoreOption) (*Handler, *echo.Echo) {
	t.Helper()
	e := echo.New()
	return &Handler{Core: apitest.NewCore(t, append([]apitest.CoreOption{apitest.WithEcho(e)}, opts...)...)}, e
}

// TestEffectiveBitrateAppliesLimits pins how the configured live-stream bitrate
// is defaulted and clamped before it reaches the muxer.
//
// No t.Parallel: each case publishes a setting into the process-global snapshot.
func TestEffectiveBitrateAppliesLimits(t *testing.T) {
	tests := []struct {
		name    string
		setting int
		want    int
	}{
		{"unset selects the default", 0, nativeHLSDefaultBitrate},
		{"negative selects the default", -5, nativeHLSDefaultBitrate},
		{"below the floor clamps up", 4, hlsMinBitrate},
		{"above the ceiling clamps down", 9999, hlsMaxBitrate},
		{"in range passes through", 96, 96},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Publish the setting at construction rather than mutating a
			// snapshot afterwards, so the value under test is the one the
			// handler actually reads back.
			h, _ := newNativeTestHandler(t, apitest.WithSettingsFunc(func(s *conf.Settings) {
				s.WebServer.LiveStream.BitRate = tt.setting
			}))
			assert.Equal(t, tt.want, h.effectiveBitrateKbps())
		})
	}
}

// TestServeNativeContentRejectsNonFlatNames covers the reason this path needs
// none of the securefs machinery the disk path uses: every name it serves is a
// single flat element, so rejecting separators makes traversal unreachable.
func TestServeNativeContentRejectsNonFlatNames(t *testing.T) {
	bad := []string{
		"",
		"../../etc/passwd",
		"sub/init.mp4",
		`sub\init.mp4`,
		"/init.mp4",
	}
	for _, name := range bad {
		t.Run(name, func(t *testing.T) {
			h, e := newNativeTestHandler(t)
			stream := newEmptyNativeStream(t)

			rec := httptest.NewRecorder()
			ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/", http.NoBody), rec)
			_ = h.serveNativeContent(ctx, stream, name)

			assert.Equal(t, http.StatusBadRequest, rec.Code,
				"a name that is not a single flat element must be rejected")
		})
	}
}

// TestServeNativeContentRejectsNonCanonicalSegmentNames pins that exactly one
// name maps to each segment. Accepting leading zeros would let a client mint
// unlimited distinct cache keys for the same body.
func TestServeNativeContentRejectsNonCanonicalSegmentNames(t *testing.T) {
	bad := []string{"segment.m4s", "segmentX.m4s", "segment007.m4s", "segment+1.m4s", "segment1.ts", "playlist.m3u8"}
	for _, name := range bad {
		t.Run(name, func(t *testing.T) {
			h, e := newNativeTestHandler(t)
			stream := newEmptyNativeStream(t)

			rec := httptest.NewRecorder()
			ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/", http.NoBody), rec)
			_ = h.serveNativeContent(ctx, stream, name)

			assert.Equal(t, http.StatusBadRequest, rec.Code)
		})
	}
}

func TestServeNativeContentServesInitSegment(t *testing.T) {
	h, e := newNativeTestHandler(t)
	stream := newNativeTestStream(t, 1)

	rec := httptest.NewRecorder()
	ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/", http.NoBody), rec)
	require.NoError(t, h.serveNativeContent(ctx, stream, hls.InitSegmentName))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "audio/mp4", rec.Header().Get("Content-Type"))
	body := rec.Body.Bytes()
	require.GreaterOrEqual(t, len(body), 8)
	assert.Equal(t, "ftyp", string(body[4:8]), "an init segment starts with ftyp")
	assert.Equal(t, stream.mux.InitSegment(), body)
}

func TestServeNativeContentServesMediaSegment(t *testing.T) {
	h, e := newNativeTestHandler(t)
	stream := newNativeTestStream(t, 5)
	require.True(t, stream.mux.Ready(1), "five seconds must produce at least one segment")

	rec := httptest.NewRecorder()
	ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/", http.NoBody), rec)
	require.NoError(t, h.serveNativeContent(ctx, stream, hls.SegmentName(0)))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "video/iso.segment", rec.Header().Get("Content-Type"))
	body := rec.Body.Bytes()
	require.GreaterOrEqual(t, len(body), 8)
	assert.Equal(t, "styp", string(body[4:8]), "a media segment starts with styp")
}

// TestServeNativeContentReportsEvictedSegmentAsGone is what a client that fell
// too far behind should see, and it must be a 404 rather than an empty 200.
func TestServeNativeContentReportsEvictedSegmentAsGone(t *testing.T) {
	h, e := newNativeTestHandler(t)
	stream := newNativeTestStream(t, 1)

	rec := httptest.NewRecorder()
	ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/", http.NoBody), rec)
	_ = h.serveNativeContent(ctx, stream, hls.SegmentName(9999))

	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestServeNativePlaylistRendersFromMemory(t *testing.T) {
	h, e := newNativeTestHandler(t)
	stream := newNativeTestStream(t, 5)

	rec := httptest.NewRecorder()
	ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/", http.NoBody), rec)
	require.NoError(t, h.serveNativePlaylist(ctx, "native_src", stream))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/vnd.apple.mpegurl", rec.Header().Get("Content-Type"))

	body := rec.Body.String()
	assert.Contains(t, body, "#EXTM3U")
	assert.Contains(t, body, `#EXT-X-MAP:URI="`+hls.InitSegmentName+`"`)
	assert.Contains(t, body, hls.SegmentName(0))
	assert.Contains(t, body, "#EXT-X-PROGRAM-DATE-TIME:2026-07-23T09:00:00.000Z",
		"PDT must be anchored to the capture timestamp, not to when the playlist was rendered")
	assert.Empty(t, rec.Header().Get("Retry-After"), "a ready stream needs no retry hint")
}

// TestServeNativePlaylistHintsRetryBeforeFirstSegment covers the join case: a
// client polling before any segment exists still gets a valid playlist naming
// the init segment, plus a hint for when to come back.
func TestServeNativePlaylistHintsRetryBeforeFirstSegment(t *testing.T) {
	h, e := newNativeTestHandler(t)
	mux, err := hls.New(&hls.Config{
		Codec:       aachls.AACLC(),
		SampleRate:  nativeTestRate,
		Channels:    nativeTestChannels,
		BitrateKbps: 128,
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, mux.Close()) })
	stream := &HLSStreamInfo{SourceID: "native_src", mux: mux}

	rec := httptest.NewRecorder()
	ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/", http.NoBody), rec)
	require.NoError(t, h.serveNativePlaylist(ctx, "native_src", stream))

	assert.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "#EXTM3U")
	assert.Contains(t, body, `#EXT-X-MAP:URI="`+hls.InitSegmentName+`"`,
		"the init segment must be advertised before any media exists so a player can prefetch it")
	assert.NotContains(t, body, "#EXTINF")
	assert.Equal(t, strconv.Itoa(h.getEffectiveSegmentLength()), rec.Header().Get("Retry-After"),
		"the hint must be the real segment length; a regression yielding \"0\" is non-empty too")
}

// TestNativeFeedLoopAnchorsPDTToCaptureTime is the test for the item the design
// flagged as most likely to be missed. The router's frame.Timestamp has to
// survive the hop through the channel and reach the muxer, because that is what
// EXT-X-PROGRAM-DATE-TIME is anchored to. If the timestamp were dropped and the
// timeline derived from the sample count instead, a source that stalls and
// resumes would report wall-clock times that never happened.
func TestNativeFeedLoopAnchorsPDTToCaptureTime(t *testing.T) {
	h, _ := newNativeTestHandler(t)
	mux := newNativeMux(t)
	stream := &HLSStreamInfo{SourceID: "native_src", mux: mux}

	// A capture time deliberately unrelated to now, so a "used time.Now()"
	// implementation cannot accidentally pass.
	epoch := time.Date(2019, 3, 4, 5, 6, 7, 0, time.UTC)

	const chunkSamples = 1200
	ch := make(chan audioChunk, 512)
	silence := make([]byte, chunkSamples*nativeTestChannels*2)
	for written := 0; written < 5*nativeTestRate; written += chunkSamples {
		ch <- audioChunk{
			data:      silence,
			timestamp: epoch.Add(time.Duration(written) * time.Second / nativeTestRate),
		}
	}
	close(ch)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// The loop returns when the channel closes.
	h.runNativeAudioFeedLoop(ctx, "native_src", stream, &audioFeedResources{
		feed:    &audioFeed{ch: ch},
		cleanup: func() {},
	})

	require.True(t, mux.Ready(1), "the feed loop must have produced segments")
	seg, ok := mux.Segment(0)
	require.True(t, ok)
	assert.Equal(t, epoch, seg.PDT,
		"the first segment's program-date-time must be the capture time of its first sample")

	assert.Equal(t, epoch.UnixNano(), stream.firstDataTime.Load(),
		"first-data diagnostics must record the capture time, not the processing time")

}

// TestNativeFeedLoopFallsBackWhenCaptureTimeMissing covers a source that does
// not stamp its frames. Forwarding the zero time would put every segment in
// year 1, which a monitoring UI renders as nonsense.
func TestNativeFeedLoopFallsBackWhenCaptureTimeMissing(t *testing.T) {
	h, _ := newNativeTestHandler(t)
	mux := newNativeMux(t)
	stream := &HLSStreamInfo{SourceID: "native_src", mux: mux}

	const chunkSamples = 1200
	ch := make(chan audioChunk, 512)
	silence := make([]byte, chunkSamples*nativeTestChannels*2)
	for written := 0; written < 3*nativeTestRate; written += chunkSamples {
		ch <- audioChunk{data: silence} // no timestamp
	}
	close(ch)

	before := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	h.runNativeAudioFeedLoop(ctx, "native_src", stream, &audioFeedResources{
		feed:    &audioFeed{ch: ch},
		cleanup: func() {},
	})

	require.True(t, mux.Ready(1))
	seg, ok := mux.Segment(0)
	require.True(t, ok)
	assert.False(t, seg.PDT.IsZero(), "an unstamped frame must not produce a zero program-date-time")
	assert.False(t, seg.PDT.Before(before.Add(-time.Minute)),
		"the fallback must land on the real timeline, near now")
	assert.False(t, seg.PDT.After(time.Now().Add(time.Minute)),
		"a far-future fallback is just as wrong as a zero one")

}

// TestNativeFeedLoopStopsOnContextCancel proves the loop honours cancellation,
// which is what stops the goroutine when a stream is torn down.
func TestNativeFeedLoopStopsOnContextCancel(t *testing.T) {
	h, _ := newNativeTestHandler(t)
	stream := newNativeTestStream(t, 1)

	cleanupCalled := false
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	h.runNativeAudioFeedLoop(ctx, "native_src", stream, &audioFeedResources{
		feed:    &audioFeed{ch: make(chan audioChunk)},
		cleanup: func() { cleanupCalled = true },
	})

	assert.True(t, cleanupCalled, "the route must be unregistered when the loop exits")
}

// TestCloseNativeMuxIsSafeOnBothPaths guards the teardown helper that every
// cleanup path calls, including the ones that bypass performHLSCleanup.
func TestCloseNativeMuxIsSafeOnBothPaths(t *testing.T) {
	assert.NotPanics(t, func() {
		closeNativeMux("src", &HLSStreamInfo{SourceID: "src"})
	}, "a stream with no muxer must be a safe no-op to close")

	stream := newNativeTestStream(t, 1)
	assert.NotPanics(t, func() {
		closeNativeMux("src", stream)
		closeNativeMux("src", stream)
	}, "close must be idempotent; several teardown paths can reach the same stream")

	// Assert the muxer actually closed, not merely that nothing panicked.
	// Without this, replacing closeNativeMux's body with a bare return leaves
	// the test green while every teardown path silently stops releasing the
	// encoder.
	require.Error(t, stream.mux.Write(make([]byte, 2), time.Now()),
		"a closed muxer must refuse further writes; if this passes, the close never happened")
}

// TestCloseNativeMuxWaitsForTheFeed pins the ordering that keeps a clean stop
// from looking like a failure.
//
// Cancelling only makes the feed's ctx.Done() arm ready; Go picks uniformly
// among ready arms, so without this wait a queued chunk lets the feed write to a
// muxer that teardown just closed. go-hls rejects that write through
// internal/errors, whose Build() forwards to telemetry, so the race would fire a
// spurious Sentry event on roughly half of all clean stops.
func TestCloseNativeMuxWaitsForTheFeed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stream := newEmptyNativeStream(t)
		stream.feedDone = make(chan struct{})

		// writeErr is read only after feedDone is closed, which happens after
		// the write, so the read is ordered after the store.
		var writeErr error
		go func() {
			// Hold the muxer briefly, as a feed goroutine mid-write would, then
			// land one last write before announcing that the feed has stopped.
			time.Sleep(feedHoldTime)
			writeErr = stream.mux.Write(make([]byte, 2), time.Now())
			close(stream.feedDone)
		}()

		closeNativeMux("src", stream)

		select {
		case <-stream.feedDone:
		default:
			require.FailNow(t, "closeNativeMux returned before the feed signalled it had stopped")
		}
		require.NoError(t, writeErr,
			"the feed's last write must land before the muxer closes")
		require.Error(t, stream.mux.Write(make([]byte, 2), time.Now()),
			"the muxer must be closed once closeNativeMux returns")
	})
}

// TestCloseNativeMuxGivesUpOnAWedgedFeed proves the wait is bounded, so a feed
// goroutine that never returns cannot block shutdown forever, and that it lasts
// the full drain timeout, so a slow feed is not cut off early.
func TestCloseNativeMuxGivesUpOnAWedgedFeed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stream := newEmptyNativeStream(t)
		stream.feedDone = make(chan struct{}) // never closed

		start := time.Now()
		done := make(chan struct{})
		go func() {
			closeNativeMux("src", stream)
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(nativeFeedDrainTimeout + 5*time.Second):
			require.FailNow(t, "closeNativeMux blocked past its drain timeout on a wedged feed")
		}
		// The bubble's clock advances only when every goroutine is blocked, so the
		// elapsed time is exactly how long closeNativeMux waited.
		require.GreaterOrEqual(t, time.Since(start), nativeFeedDrainTimeout,
			"closeNativeMux must wait the full drain timeout before giving up on the feed")
		require.Error(t, stream.mux.Write(make([]byte, 2), time.Now()),
			"the muxer must still be closed after the drain timeout expires")
	})
}

// TestNativeFeedLoopAccumulatesSubSampleChunks is the assertion with teeth.
//
// Every chunk here is shorter than one sample frame, so it carries no whole
// sample at all. Carrying the remainder accumulates them into real samples and
// the stream plays; dropping the remainder (the obvious "just truncate to an
// even length" fix) discards every chunk entirely and the stream produces
// nothing, forever, while looking healthy.
//
// This shape is what makes the test able to fail. Feeding merely odd-length
// chunks cannot distinguish the two: segments quantize to 1024-sample access
// units, so the one byte lost per chunk stays invisible until it accumulates
// past a whole unit, and byte-misalignment is undetectable in the silence a
// test would otherwise feed.
func TestNativeFeedLoopAccumulatesSubSampleChunks(t *testing.T) {
	h, _ := newNativeTestHandler(t)

	// Short segments so half a second of audio still cuts one. Feeding the
	// default 2 s target byte by byte would need a multi-megabyte channel, on a
	// project that targets 512 MB boards and runs this in CI.
	mux, err := hls.New(&hls.Config{
		Codec:           aachls.AACLC(),
		SampleRate:      nativeTestRate,
		Channels:        nativeTestChannels,
		BitrateKbps:     128,
		SegmentDuration: 200 * time.Millisecond,
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, mux.Close()) })
	stream := &HLSStreamInfo{SourceID: "native_src", mux: mux}

	epoch := time.Date(2026, 7, 23, 9, 0, 0, 0, time.UTC)
	// Half a second of audio, delivered one byte at a time.
	const singleBytes = nativeTestRate * nativeHLSBytesPerSample / 2
	ch := make(chan audioChunk, singleBytes+1)
	one := []byte{0x11}
	for i := range singleBytes {
		ch <- audioChunk{data: one, timestamp: epoch.Add(time.Duration(i/nativeHLSBytesPerSample) * time.Second / nativeTestRate)}
	}
	close(ch)

	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	h.runNativeAudioFeedLoop(ctx, "native_src", stream, &audioFeedResources{
		feed: &audioFeed{ch: ch}, cleanup: func() {},
	})

	assert.False(t, stream.mux.Stats().Failed, "sub-sample chunks are not an encoder failure")
	require.True(t, stream.mux.Ready(1),
		"single-byte chunks must accumulate into samples; if no segment exists, the remainder was discarded instead of carried")
}

// The tests below exercise the isNative() guard on the readiness and cleanup
// entry points, so a stream that never obtained a muxer is handled without
// dereferencing a nil one.

// TestCheckHLSPlaylistReadyDispatchesOnNative proves the readiness gate reads the
// muxer and is nil-safe for a stream that has none.
func TestCheckHLSPlaylistReadyDispatchesOnNative(t *testing.T) {
	h, _ := newNativeTestHandler(t)

	ready := newNativeTestStream(t, 6)
	assert.True(t, h.checkHLSPlaylistReady(ready),
		"six seconds at the default segment length must satisfy the two-segment gate")

	assert.False(t, h.checkHLSPlaylistReady(newEmptyNativeStream(t)),
		"a native stream with no segments is not ready")
	assert.False(t, h.checkHLSPlaylistReady(nil), "a nil stream is never ready")

	// A stream with no muxer reports not ready rather than dereferencing a nil
	// muxer.
	assert.False(t, h.checkHLSPlaylistReady(&HLSStreamInfo{SourceID: "x"}),
		"a stream without a muxer is not ready")
}

// TestPerformHLSCleanupClosesTheNativeMuxer covers the teardown branch. The
// muxer owns an encoder, so a dispatch regression here is a leak per stream.
func TestPerformHLSCleanupClosesTheNativeMuxer(t *testing.T) {
	h, _ := newNativeTestHandler(t)

	stream := newNativeTestStream(t, 1)
	ctx, cancel := context.WithCancel(t.Context())
	stream.ctx, stream.cancel = ctx, cancel
	stream.feedDone = make(chan struct{})
	close(stream.feedDone) // no feed goroutine in this test

	h.performHLSCleanup("native_src", stream, "test")

	require.Error(t, stream.mux.Write(make([]byte, 2), time.Now()),
		"performHLSCleanup must close the muxer on the native path")
	assert.Error(t, ctx.Err(), "cleanup must cancel the stream context")
}

// TestPerformHLSCleanupHandlesStreamWithoutMuxer covers cleanup of a stream that
// failed before its muxer was attached: it must cancel the context without
// dereferencing a nil muxer.
func TestPerformHLSCleanupHandlesStreamWithoutMuxer(t *testing.T) {
	h, _ := newNativeTestHandler(t)

	ctx, cancel := context.WithCancel(t.Context())
	stream := &HLSStreamInfo{SourceID: "no_mux_src", ctx: ctx, cancel: cancel}

	assert.NotPanics(t, func() {
		h.performHLSCleanup("no_mux_src", stream, "test")
	}, "a stream with no muxer must not be dereferenced during cleanup")
	assert.Error(t, ctx.Err())
}

// TestHandleNativeWriteError covers the feed loop's write-error classifier: the
// two clean-stop branches (a cancelled context and a muxer already closed under
// us) must stop the feed WITHOUT counting a rejected chunk, and a plain
// per-chunk rejection against a healthy muxer must drop the chunk and continue.
// This is the code that exists to keep a normal stream stop from firing a
// spurious telemetry event, so leaving it untested would let that regress green.
func TestHandleNativeWriteError(t *testing.T) {
	h, _ := newNativeTestHandler(t)

	t.Run("cancelled context stops cleanly, not as a rejection", func(t *testing.T) {
		stream := newEmptyNativeStream(t) // healthy muxer, Stats().Failed == false
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // teardown in flight

		var rejected int64
		var lastLog time.Time
		stop := h.handleNativeWriteError(ctx, "src", stream, fmt.Errorf("write during teardown"), &rejected, &lastLog)

		assert.True(t, stop, "a cancelled context must stop the feed")
		assert.Zero(t, rejected, "a clean teardown must not be counted as a rejected chunk")
	})

	t.Run("hls.ErrClosed stops cleanly, not as a rejection", func(t *testing.T) {
		stream := newEmptyNativeStream(t)

		var rejected int64
		var lastLog time.Time
		// Live context, but the muxer was closed under the feed loop: the classic
		// teardown race the ErrClosed branch exists to absorb.
		stop := h.handleNativeWriteError(t.Context(), "src", stream, hls.ErrClosed, &rejected, &lastLog)

		assert.True(t, stop, "hls.ErrClosed must stop the feed")
		assert.Zero(t, rejected, "a close under the feed must not be counted as a rejected chunk")
	})

	t.Run("non-latching rejection drops the chunk and continues", func(t *testing.T) {
		stream := newEmptyNativeStream(t) // healthy muxer: not latched failed

		var rejected int64
		var lastLog time.Time
		stop := h.handleNativeWriteError(t.Context(), "src", stream, fmt.Errorf("malformed chunk"), &rejected, &lastLog)

		assert.False(t, stop, "a non-latching rejection must not stop the feed")
		assert.Equal(t, int64(1), rejected, "the dropped chunk must be counted")
	})
}

// TestWaitForHLSPlaylistDispatchesOnNative pins that /start does not block on a
// playlist file the native path never writes. Before the dispatch existed this
// waited out the full 20 s timeout and then reported failure.
func TestWaitForHLSPlaylistDispatchesOnNative(t *testing.T) {
	h, e := newNativeTestHandler(t)
	stream := newNativeTestStream(t, 6)

	hlsMgr.streamsMu.Lock()
	hlsMgr.streams["native_src"] = stream
	hlsMgr.streamsMu.Unlock()
	t.Cleanup(func() {
		hlsMgr.streamsMu.Lock()
		delete(hlsMgr.streams, "native_src")
		hlsMgr.streamsMu.Unlock()
	})

	ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/", http.NoBody), httptest.NewRecorder())

	start := time.Now()
	ok := h.waitForHLSPlaylist(ctx, "native_src", stream)
	elapsed := time.Since(start)

	assert.True(t, ok, "a native stream with segments must be reported ready")
	assert.Less(t, elapsed, hlsPlaylistWaitTimeout,
		"readiness must come from the muxer, not from waiting out the file-poll timeout")
}

// TestNativeStreamIsDroppedWhenRouterRemovesRoutes is the end-to-end form of
// #5255: a source restart makes the engine remove the source's routes, and the
// live stream built on them must be cancelled and unregistered instead of
// serving stale segments until the container restarts.
func TestNativeStreamIsDroppedWhenRouterRemovesRoutes(t *testing.T) {
	// Not in the registry either, as after the source has been removed.
	h, stream := newStreamForSource(t, "", 2)
	eng, sourceID := h.Engine.Load(), stream.SourceID
	require.True(t, eng.Router().HasConsumers(sourceID), "the stream must have registered its route")

	eng.Router().RemoveAllRoutes(sourceID)

	testutil.WaitForChannel(t, stream.ctx.Done(), testutil.DefaultTestTimeout,
		"the stream must be cancelled once the router removes its route")
	require.Eventually(t, func() bool {
		hlsMgr.streamsMu.RLock()
		defer hlsMgr.streamsMu.RUnlock()
		_, registered := hlsMgr.streams[sourceID]
		return !registered
	}, testutil.DefaultTestTimeout, 10*time.Millisecond, "the cancelled stream must be unregistered")
}

// newStreamForSource registers a source of the given type and creates its live
// stream, so a test sees the settings production derives from the source type. An
// empty type leaves the source out of the registry.
func newStreamForSource(t *testing.T, sourceType audiocore.SourceType, segmentLength int) (*Handler, *HLSStreamInfo) {
	t.Helper()

	h, _ := newNativeTestHandler(t, apitest.WithSettingsFunc(func(s *conf.Settings) {
		s.WebServer.LiveStream.SegmentLength = segmentLength
	}))
	eng := engine.New(t.Context(), &engine.Config{}, nil)
	t.Cleanup(eng.Stop)
	h.Engine.Store(eng)

	sourceID := "native_" + string(sourceType)
	if sourceType != "" {
		_, err := eng.Registry().Register(&audiocore.SourceConfig{
			ID:               sourceID,
			DisplayName:      "test source",
			Type:             sourceType,
			ConnectionString: "test://" + string(sourceType),
			SampleRate:       nativeTestRate,
			BitDepth:         conf.BitDepth,
			Channels:         nativeTestChannels,
		})
		require.NoError(t, err)
	}

	stream, err := h.createNativeHLSStream(sourceID)
	require.NoError(t, err)
	t.Cleanup(func() {
		// Out of the manager first, so that the context watcher leaves the
		// cleanup to this goroutine.
		_ = removeStreamFromManager(sourceID)
		cleanupStream(stream, sourceID)
	})
	return h, stream
}

// TestCreateNativeHLSStreamWithoutEngine covers a stream requested before the
// audio engine exists, which has to be an error and not a panic.
func TestCreateNativeHLSStreamWithoutEngine(t *testing.T) {
	h, _ := newNativeTestHandler(t)

	stream, err := h.createNativeHLSStream("native_src")
	require.Error(t, err)
	assert.Nil(t, stream)
}

// TestNativeStreamDeclaresOnlyLostAudio pins which arrival patterns break the
// timeline of the live stream. An HLS source delivers one burst per source
// segment, and the wait for the next one is not lost audio.
func TestNativeStreamDeclaresOnlyLostAudio(t *testing.T) {
	tests := []struct {
		name       string
		sourceType audiocore.SourceType
		opening    time.Duration // audio in the first arrival, if not interval
		interval   time.Duration // between arrivals, each delivering that much audio
		arrivals   int
		loss       time.Duration // audio missing halfway through
		want       uint64
	}{
		{"HLS source with 6 s segments", audiocore.SourceTypeHLS, 0, 6 * time.Second, 5, 0, 0},
		{"HLS source with 10 s segments", audiocore.SourceTypeHLS, 0, 10 * time.Second, 3, 0, 0},
		// One late refresh of the source playlist looks like this after hours of
		// 10 s bursts, when the published times are half a burst behind.
		{"HLS source 16 s late", audiocore.SourceTypeHLS, 0, 10 * time.Second, 2, 16 * time.Second, 0},
		// FFmpeg starts with the last three segments of the source.
		{"HLS source losing 30 s after an opening burst", audiocore.SourceTypeHLS, 18 * time.Second, 6 * time.Second, 4, 30 * time.Second, 1},
		{"RTSP source losing 5 s", audiocore.SourceTypeRTSP, 0, 100 * time.Millisecond, 100, 5 * time.Second, 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, stream := newStreamForSource(t, tt.sourceType, 2)

			// One decoded AAC frame per write, all stamped on arrival, which is
			// how the FFmpeg reader delivers a segment.
			const writeSamples = 1024
			silence := make([]byte, writeSamples*nativeHLSBytesPerSample)
			arrival := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
			for i := range tt.arrivals {
				if i == tt.arrivals/2 {
					arrival = arrival.Add(tt.loss)
				}
				length := tt.interval
				if i == 0 {
					length = max(length, tt.opening)
				}
				for left := int(length.Seconds() * nativeTestRate); left > 0; left -= writeSamples {
					n := min(left, writeSamples)
					require.NoError(t, stream.mux.Write(silence[:n*nativeHLSBytesPerSample], arrival))
				}
				arrival = arrival.Add(tt.interval)
			}

			// A break is counted when the segment after it is cut, which Close does.
			require.NoError(t, stream.mux.Close())
			assert.Equal(t, tt.want, stream.mux.Stats().Discontinuities)
		})
	}
}

// TestCheckNativeStreamFreshnessAllowsForBursts pins when a stream is reported
// as stale. The published times of a healthy HLS source can be behind by up to
// its stall limit, those of other sources cannot.
func TestCheckNativeStreamFreshnessAllowsForBursts(t *testing.T) {
	tests := []struct {
		name       string
		sourceType audiocore.SourceType
		age        time.Duration // of the newest segment; three segments are 6 s
		want       bool
	}{
		{"HLS source that is behind", audiocore.SourceTypeHLS, 20 * time.Second, false},
		{"HLS source that stopped", audiocore.SourceTypeHLS, 30 * time.Second, true},
		{"RTSP source that stopped", audiocore.SourceTypeRTSP, 10 * time.Second, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, stream := newStreamForSource(t, tt.sourceType, 2)
			lastFreshnessCheck.Delete(stream.SourceID) // the check is rate limited per source
			logs := logtest.CaptureBufferAt(t, slog.LevelWarn)

			h.checkNativeStreamFreshness(stream.SourceID, &hls.Stats{LastSegmentPDT: time.Now().Add(-tt.age)})

			assert.Equal(t, tt.want, strings.Contains(logs.String(), "Stale native HLS segments"))
		})
	}
}

// TestNativeStreamKeepsWholeBurstOfHLSSource sends two 10 s source segments
// through the router at once. That arrives much faster than it is encoded or
// polled, so the feed queue and the playlist both have to hold all of it.
func TestNativeStreamKeepsWholeBurstOfHLSSource(t *testing.T) {
	for _, segmentLength := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d s segments", segmentLength), func(t *testing.T) {
			h, stream := newStreamForSource(t, audiocore.SourceTypeHLS, segmentLength)

			// Few enough frames to fit in the route inbox, so it cannot be what
			// loses any of them.
			const (
				frameSamples = 16000
				frames       = 60 // 20 s
			)
			require.Less(t, frames, audiocore.RouteInboxCapacity)

			// The burst starts late in a segment, so it needs one more of them. With
			// less than 94 percent of a segment before it, the burst does not fill the
			// last segment that the test waits for.
			const percentBefore = 97
			before := make([]byte, segmentLength*nativeTestRate*percentBefore/100*nativeHLSBytesPerSample)
			now := time.Now()
			require.NoError(t, stream.mux.Write(before, now))
			for range frames {
				h.Engine.Load().Router().Dispatch(audiocore.AudioFrame{
					SourceID:   stream.SourceID,
					Data:       make([]byte, frameSamples*nativeHLSBytesPerSample),
					SampleRate: nativeTestRate,
					BitDepth:   conf.BitDepth,
					Channels:   nativeTestChannels,
					Timestamp:  now,
				})
			}

			// Segments are cut slightly short, so this fills the last one as well.
			wantSegments := frames*frameSamples/(segmentLength*nativeTestRate) + 1
			require.Eventually(t, func() bool {
				return stream.mux.Stats().Segments >= uint64(wantSegments)
			}, testutil.DefaultTestTimeout, 10*time.Millisecond, "part of the burst never reached the muxer")
			assert.Contains(t, stream.mux.Playlist(), hls.SegmentName(0),
				"the start of the burst must still be in the playlist")
		})
	}
}
