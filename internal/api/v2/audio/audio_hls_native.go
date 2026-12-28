package audio

// Native HLS: the in-process path that is the only live HLS encoder.
//
// It lives in its own file rather than folded into audio_hls.go because the
// muxer feed and the serving logic share almost nothing with the handler's
// routing and lifecycle plumbing. There is no subprocess, no FIFO, no output
// directory and no securefs here: PCM goes straight from the audio router into
// github.com/tphakala/go-hls, and the playlist and segments are served out of
// memory. audio_hls.go owns the routes, tokens, client tracking and cleanup.

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	hls "github.com/tphakala/go-hls"
	"github.com/tphakala/go-hls/aachls"

	"github.com/tphakala/birdnet-go/internal/api/v2/apicore"
	"github.com/tphakala/birdnet-go/internal/audiocore"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/privacy"
)

const (
	// nativeHLSSampleRate is the output rate the native path pins, regardless of
	// what the source or the live-stream setting says.
	//
	// Pinning is a real trade, not a shortcut. go-aac accepts only 44100 and
	// 48000, so an arbitrary source rate cannot be followed anyway, and a fixed
	// output rate removes a whole class of rate-mismatch playback bugs. The cost
	// is that a source at some other rate now goes through a resampler the
	// router would not otherwise have created, which is real CPU per listener.
	// That trade is accepted; what is not acceptable is doing it silently, so
	// createNativeHLSStream warns when the configured rate disagrees.
	nativeHLSSampleRate = 48000

	// nativeHLSChannels is the output channel count. It must equal
	// hlsConsumerChannels, which is what setupAudioCallback declares to the
	// router; see the compile-time assertion there, and the note on why a
	// mismatch is silently wrong rather than loudly rejected.
	nativeHLSChannels = 1

	// nativeHLSBytesPerSample is the width of one sample of one channel. The
	// capture pipeline is 16-bit end to end, which go-hls also assumes.
	nativeHLSBytesPerSample = 2

	// nativeHLSFeedQueueBytes is the byte budget for the PCM queued between the
	// router and the feed loop. At nativeHLSSampleRate, nativeHLSChannels and
	// nativeHLSBytesPerSample it is 5.4 seconds of audio.
	//
	// For a source that delivers steadily, the depth only has to cover the
	// encoder falling behind, and it does not fall behind: encoding costs about
	// 2.5 ms of CPU per second of audio, so this is a margin of about 2000x over
	// the steady state and still absorbs a multi-second scheduling stall on a
	// loaded ARM board. Depth past that is unusable rather than merely
	// unnecessary. A live listener sits about 4 seconds behind the edge (hls.js
	// keeps liveSyncDurationCount segments of buffer), so audio queued deeper
	// than this would be encoded into segments nobody will request. An HLS source
	// is not steady; see hlsSourceFeedQueueBytes.
	//
	// The bound is in bytes because chunk size belongs to the producer: RTSP
	// ingest delivers 32 KiB frames, a directly captured sound card delivers
	// miniaudio's 10 ms period, and a resampled route delivers something else
	// again. See audioFeed.
	nativeHLSFeedQueueBytes = 512 * 1024

	// hlsSourceMaxStallGap is hls.Config.MaxStallGap for an HLS source. Such a
	// source delivers one burst per source segment, often 6 s apart, and a limit
	// that is too short takes the wait for the next burst for lost audio and breaks
	// the timeline.
	//
	// 17 s leaves room for a late refresh of the source playlist, after which two
	// segments arrive together. With source segments of 10 s, a very late one can
	// still exceed it. Above 18 s, a loss of 30 s would be hidden by the 18 s that
	// FFmpeg delivers first from a source with 6 s segments. It is also above half
	// of hlsMaxSegmentLen, the most that the go-hls default can be.
	//
	// The cost is that a shorter loss is not declared, nor is a longer one that is
	// hidden by audio that arrived early (see hls.Stream.Write), and that the
	// published times are behind for an hour or more after it.
	hlsSourceMaxStallGap = 17 * time.Second

	// hlsSourceMaxBurst is how much audio at once the feed queue and the playlist
	// hold for an HLS source: two segments of 10 s. A burst arrives much faster than
	// it is encoded, and is encoded much faster than a player polls, so what does
	// not fit is lost to the listener.
	//
	// FFmpeg delivers the last three segments at once when it starts, which with
	// 10 s segments is more than this. The part that does not fit is the oldest,
	// and a listener from before a restart has mostly heard it already.
	hlsSourceMaxBurst = 20 * time.Second

	// hlsSourceFeedQueueBytes replaces nativeHLSFeedQueueBytes for an HLS source:
	// hlsSourceMaxBurst of PCM, 1.9 MB, in use only while a burst is encoded.
	hlsSourceFeedQueueBytes = int64(hlsSourceMaxBurst/time.Second) *
		nativeHLSSampleRate * nativeHLSChannels * nativeHLSBytesPerSample

	// nativeHLSDefaultBitrate is the target in kbps when the setting is unset.
	nativeHLSDefaultBitrate = 128

	// nativeFeedDrainTimeout bounds how long teardown waits for the feed
	// goroutine to stop before closing the muxer anyway. The wait exists to make
	// a write-after-close impossible; the bound exists so a wedged goroutine
	// cannot block shutdown.
	//
	// It must exceed the router's own drainerStopTimeout (5s). The feed
	// goroutine's first deferred action is res.cleanup(), which calls
	// RemoveRoute and blocks there for up to that long, so a shorter bound here
	// would expire during an ordinary stop and report a wedged feed that is
	// merely inside a teardown with a larger budget.
	nativeFeedDrainTimeout = 8 * time.Second

	// nativeFeedHeartbeatInterval is how often the feed loop emits a debug-level
	// throughput-and-muxer-health snapshot while running. It exists purely for
	// troubleshooting a live stream that is up but misbehaving (a source running
	// slow, segments drifting). The 30s cadence keeps it free on a Pi Zero 2: the
	// snapshot is built once per interval per stream, not per audio chunk.
	nativeFeedHeartbeatInterval = 30 * time.Second
)

// isNative reports whether this stream has a constructed in-process muxer. It
// stays as the guard for a fully published stream (mux is written once before
// publish and never cleared), and as a nil-safe check on teardown paths.
func (s *HLSStreamInfo) isNative() bool { return s != nil && s.mux != nil }

// closeNativeMux stops the feed goroutine and closes the in-process muxer.
//
// It is safe to call more than once, since the go-hls Stream.Close is
// idempotent. Every teardown path must call it: the muxer owns an encoder, and
// the paths that delete a stream from the registry themselves (a force restart,
// the inactivity sweep) bypass the context watcher that would otherwise do the
// cleanup.
//
// Waiting for the feed goroutine before closing is load-bearing, not politeness.
// Every caller cancels the stream context first, but cancellation only makes the
// ctx.Done() arm of the feed's select ready; Go picks uniformly between ready
// arms, so a queued chunk would otherwise let the feed call Write on a muxer
// this function just closed. go-hls rejects that write and reports it through
// internal/errors, whose Build() forwards to telemetry, so the race would fire a
// spurious Sentry event on roughly half of all clean stream stops.
func closeNativeMux(sourceID string, stream *HLSStreamInfo) {
	if !stream.isNative() {
		return
	}

	if stream.feedDone != nil {
		select {
		case <-stream.feedDone:
		case <-time.After(nativeFeedDrainTimeout):
			apicore.GetLogger().Warn("Native HLS feed did not stop before the drain timeout; closing the muxer anyway",
				logger.String("source_id", privacy.SanitizeRTSPUrl(sourceID)),
				logger.String("timeout", nativeFeedDrainTimeout.String()))
		}
	}

	closeNativeMuxGuarded(sourceID, stream)
}

// closeNativeMuxGuarded closes the muxer, containing a panic from the encoder.
//
// Close flushes the encoder tail and releases the encoder, which runs codec code
// on whatever goroutine tears the stream down (the context watcher, or the
// inactivity sweep). The feed goroutine's recover() does not cover those, so a
// panic there would take the process down. go-hls skips the flush once a write
// has failed or panicked, but the first panic can just as well be in the flush.
func closeNativeMuxGuarded(sourceID string, stream *HLSStreamInfo) {
	defer func() {
		if r := recover(); r != nil {
			apicore.GetLogger().Error("Native HLS muxer panicked while closing; abandoning it",
				logger.String("source_id", privacy.SanitizeRTSPUrl(sourceID)),
				logger.Any("panic", r),
				logger.String("stack", string(debug.Stack())))
		}
	}()

	if err := stream.mux.Close(); err != nil {
		apicore.GetLogger().Warn("Native HLS muxer close reported an error",
			logger.String("source_id", privacy.SanitizeRTSPUrl(sourceID)),
			logger.Error(err))
	}
}

// effectiveBitrateKbps resolves the configured live-stream bitrate, applying the
// default and clamp before it is handed to the muxer.
func (c *Handler) effectiveBitrateKbps() int {
	bitrate := c.CurrentSettings().WebServer.LiveStream.BitRate
	switch {
	case bitrate <= 0:
		return nativeHLSDefaultBitrate
	case bitrate < hlsMinBitrate:
		return hlsMinBitrate
	case bitrate > hlsMaxBitrate:
		return hlsMaxBitrate
	default:
		return bitrate
	}
}

// createNativeHLSStream builds a stream served by the in-process muxer.
func (c *Handler) createNativeHLSStream(sourceID string) (*HLSStreamInfo, error) {
	sanitizedID := privacy.SanitizeRTSPUrl(sourceID)
	apicore.GetLogger().Info("Creating new HLS stream (native encoder)",
		logger.String("source_id", sanitizedID))

	// The configured sample rate cannot be honoured here (see nativeHLSSampleRate).
	// Say so rather than letting a setting the UI accepts, and which triggers a
	// disruptive restart of every live stream when edited, quietly do nothing.
	if configured := c.CurrentSettings().WebServer.LiveStream.SampleRate; configured > 0 && configured != nativeHLSSampleRate {
		apicore.GetLogger().Warn("Configured live-stream sample rate is ignored by the native encoder",
			logger.String("source_id", sanitizedID),
			logger.Int("configured_rate", configured),
			logger.Int("effective_rate", nativeHLSSampleRate))
	}

	segmentDuration := time.Duration(c.getEffectiveSegmentLength()) * time.Second
	bitrate := c.effectiveBitrateKbps()

	var maxStallGap time.Duration // zero selects half a segment
	windowSize := hlsListSize
	feedQueueBytes := int64(nativeHLSFeedQueueBytes)
	if c.isHLSSource(sourceID) {
		maxStallGap = hlsSourceMaxStallGap
		// One more, since segments are cut slightly short of segmentDuration.
		windowSize = max(windowSize, int(hlsSourceMaxBurst/segmentDuration)+1)
		feedQueueBytes = hlsSourceFeedQueueBytes
	}

	mux, err := hls.New(&hls.Config{
		Codec:           aachls.AACLC(),
		SampleRate:      nativeHLSSampleRate,
		Channels:        nativeHLSChannels,
		BitrateKbps:     bitrate,
		SegmentDuration: segmentDuration,
		WindowSize:      windowSize,
		MaxStallGap:     maxStallGap,
	})
	if err != nil {
		// Plain wrap, not another errors.Build(): go-hls already terminated this
		// error with Build(), which reported it to telemetry. Rebuilding would
		// fire the reporter a second time for one failure, under a different
		// component and category.
		return nil, fmt.Errorf("create native HLS muxer: %w", err)
	}

	// Derive from the controller lifecycle, not the HTTP request: the stream
	// must outlive the /start call that created it.
	streamCtx, streamCancel := context.WithCancel(c.Context())

	// Register the audio route before publishing the stream, so PCM is already
	// buffering by the time a client can ask for a playlist.
	feed, err := c.prepareNativeAudioFeed(sourceID, feedQueueBytes)
	if err != nil {
		streamCancel()
		if closeErr := mux.Close(); closeErr != nil {
			apicore.GetLogger().Warn("Failed to close native HLS muxer after feed setup failure",
				logger.String("source_id", sanitizedID), logger.Error(closeErr))
		}
		return nil, errors.New(err).
			Component("api").
			Category(errors.CategoryAudio).
			Context("operation", "prepare_native_audio_feed").
			Build()
	}

	stream := &HLSStreamInfo{
		SourceID:    sourceID,
		mux:         mux,
		feedDone:    make(chan struct{}),
		ctx:         streamCtx,
		cancel:      streamCancel,
		streamEpoch: time.Now(),
	}

	c.publishHLSStream(sourceID, stream)

	go func() {
		// The encoder now runs in this process rather than in an FFmpeg
		// subprocess, so the process boundary that used to contain a codec crash
		// is gone. An unrecovered panic in go-aac, go-m4a or go-hls would take
		// down detection and the web server along with the stream, so it is
		// contained here and turned into a stream teardown.
		defer func() {
			if r := recover(); r != nil {
				apicore.GetLogger().Error("Native HLS feed panicked; tearing down the stream",
					logger.String("source_id", sanitizedID),
					logger.Any("panic", r))
			}
			close(stream.feedDone)
			if stream.ctx.Err() == nil {
				// Every exit that leaves the context live (a failed write, the router
				// closing the feed on a source restart) has already logged its cause.
				apicore.GetLogger().Debug("Native audio feed exited, cancelling stream",
					logger.String("source_id", sanitizedID))
				stream.cancel()
			}
		}()
		c.runNativeAudioFeedLoop(stream.ctx, sourceID, stream, feed)
	}()

	c.watchHLSStreamContext(sourceID, stream)

	apicore.GetLogger().Info("Native HLS stream created",
		logger.String("source_id", sanitizedID),
		logger.String("codec", "aac-lc"),
		logger.Int("sample_rate", nativeHLSSampleRate),
		logger.Int("channels", nativeHLSChannels),
		logger.Int("bitrate_kbps", bitrate),
		logger.String("segment_duration", segmentDuration.String()),
		logger.Int("window_size", windowSize))

	return stream, nil
}

// isHLSSource reports whether the audio of sourceID comes from an HLS stream.
func (c *Handler) isHLSSource(sourceID string) bool {
	eng := c.Engine.Load()
	if eng == nil {
		return false
	}
	src, ok := eng.Registry().Get(sourceID)
	return ok && src.Type == audiocore.SourceTypeHLS
}

// prepareNativeAudioFeed registers the audio route. maxQueuedBytes is the byte
// budget of its feed queue; see audioFeed. There is no FIFO to open and no secure
// filesystem to hold, so the resources are just the feed queue and the route
// cleanup.
func (c *Handler) prepareNativeAudioFeed(sourceID string, maxQueuedBytes int64) (*audioFeedResources, error) {
	feed, callbackCleanup, err := c.setupAudioCallback(sourceID, nativeHLSSampleRate, maxQueuedBytes)
	if err != nil {
		return nil, err
	}
	return &audioFeedResources{
		feed:    feed,
		cleanup: callbackCleanup,
	}, nil
}

// runNativeAudioFeedLoop pumps PCM from the router into the muxer until the
// stream context is cancelled, the muxer latches a failure, or the router closes
// the feed (a source restart or reconfigure removing its routes).
func (c *Handler) runNativeAudioFeedLoop(ctx context.Context, sourceID string, stream *HLSStreamInfo, res *audioFeedResources) {
	defer res.cleanup()

	sanitizedID := privacy.SanitizeRTSPUrl(sourceID)
	apicore.GetLogger().Debug("Native audio feed loop starting", logger.String("source_id", sanitizedID))

	const frameBytes = nativeHLSChannels * nativeHLSBytesPerSample

	var (
		dataWritten   bool
		framesWritten int64
		bytesWritten  int64
		realigned     int64
		rejected      int64
		lastRejectLog time.Time

		// carry holds the bytes of a partial sample frame left over from the
		// previous chunk, and joined is the scratch buffer the join happens in.
		//
		// Since the PCM alignment fix in audiocore, the FFmpeg reader and the
		// router both deliver whole samples on PCM16 routes, so for the in-tree
		// producers this carry is a second line of defence rather than the
		// primary fix. It stays because this loop must not depend on every
		// current and future producer honouring that contract: truncating the
		// odd byte would be worse than useless, because the dropped half of a
		// sample desynchronises every following byte and the audio becomes
		// noise. Carrying it into the next chunk keeps the sample stream
		// aligned.
		carry  []byte
		joined []byte
	)

	defer func() {
		apicore.GetLogger().Debug("Native audio feed stats on exit",
			logger.String("source_id", sanitizedID),
			logger.Int64("frames_written", framesWritten),
			logger.Int64("bytes_written", bytesWritten),
			logger.Int64("frames_realigned", realigned),
			logger.Int64("chunks_rejected", rejected))
	}()

	// Heartbeat: a coarse periodic snapshot of throughput and muxer health, so a
	// stream that is up but misbehaving is diagnosable without waiting for the
	// stall warning or a client complaint. lastHeartbeatSegments lets each tick
	// report segments cut in the interval rather than only the running total.
	heartbeat := time.NewTicker(nativeFeedHeartbeatInterval)
	defer heartbeat.Stop()
	var lastHeartbeatSegments uint64

	for {
		select {
		case <-ctx.Done():
			apicore.GetLogger().Debug("Native audio feed stopped due to context cancellation",
				logger.String("source_id", sanitizedID))
			return
		case <-heartbeat.C:
			stats := stream.mux.Stats()
			apicore.GetLogger().Debug("Native HLS feed heartbeat",
				logger.String("source_id", sanitizedID),
				logger.Int64("frames_written", framesWritten),
				logger.Int64("bytes_written", bytesWritten),
				logger.Int64("chunks_rejected", rejected),
				logger.Uint64("segments_total", stats.Segments),
				logger.Uint64("segments_since_last", stats.Segments-lastHeartbeatSegments),
				logger.Int("segments_retained", stats.Retained),
				logger.Uint64("discontinuities", stats.Discontinuities),
				logger.String("drift_correction", stats.DriftCorrection.Round(time.Millisecond).String()),
				logger.Bool("encode_failed", stats.Failed))
			lastHeartbeatSegments = stats.Segments
		case chunk, ok := <-res.feed.ch:
			if !ok {
				// The router removed this route, so no audio will ever arrive. The
				// goroutine's exit handler cancels the stream, which drops it and lets
				// the next Play build a fresh one on the restarted source.
				apicore.GetLogger().Debug("Audio channel closed by the router", logger.String("source_id", sanitizedID))
				return
			}
			// Report the dequeue before anything can return early, so the
			// producer's byte accounting cannot leak on a mid-loop exit.
			res.feed.release(len(chunk.data))

			// A frame with no capture time would anchor program-date-time to the
			// zero instant, putting every segment in year 1. Falling back to now
			// is slightly wrong for a delayed frame but stays on the real
			// timeline, which is what a monitoring UI needs.
			ts := chunk.timestamp
			if ts.IsZero() {
				ts = time.Now()
			}

			data := chunk.data
			if len(carry) > 0 {
				joined = append(joined[:0], carry...)
				joined = append(joined, data...)
				data = joined
				carry = carry[:0]
			}
			if rem := len(data) % frameBytes; rem != 0 {
				realigned++
				carry = append(carry[:0], data[len(data)-rem:]...)
				data = data[:len(data)-rem]
			}
			if len(data) == 0 {
				continue
			}

			if err := stream.mux.Write(data, ts); err != nil {
				if c.handleNativeWriteError(ctx, sanitizedID, stream, err, &rejected, &lastRejectLog) {
					return
				}
				continue
			}
			framesWritten++
			bytesWritten += int64(len(data))

			if !dataWritten {
				stream.firstDataTime.Store(ts.UnixNano())
				apicore.GetLogger().Debug("First audio data encoded",
					logger.String("source_id", sanitizedID),
					logger.String("first_data_time", ts.UTC().Format(time.RFC3339Nano)))
				dataWritten = true
			}
		}
	}
}

// handleNativeWriteError classifies a muxer write failure and reports whether
// the feed must stop.
//
// Only two of the muxer's Write rejections latch the stream (an encoder error and a
// failed segment cut); the rest are per-call validation rejections that leave the
// muxer able to accept the next well-formed chunk. Treating all of them as fatal
// would let one malformed chunk destroy a live stream and force the client to
// reconnect, so a non-latching rejection drops that chunk and continues.
func (c *Handler) handleNativeWriteError(
	ctx context.Context, sanitizedID string, stream *HLSStreamInfo,
	err error, rejected *int64, lastRejectLog *time.Time,
) (stop bool) {
	// One lock-free snapshot for the whole decision, so the Failed guard and its
	// log do not each rebuild it.
	stats := stream.mux.Stats()
	switch {
	case ctx.Err() != nil:
		// Teardown in flight. Reaching a rejected write here is the expected
		// shape of a clean stop, not a failure.
		apicore.GetLogger().Debug("Native audio feed stopped during teardown",
			logger.String("source_id", sanitizedID))
		return true

	case errors.Is(err, hls.ErrClosed):
		// The muxer was closed under us during teardown, before ctx cancellation
		// propagated to this loop. Stop cleanly rather than logging a spurious
		// rejected-chunk warning for what is a normal stop.
		apicore.GetLogger().Debug("Native audio feed stopped after muxer close",
			logger.String("source_id", sanitizedID))
		return true

	case stats.Failed:
		apicore.GetLogger().Error("Native HLS encode failed, stopping feed",
			logger.String("source_id", sanitizedID),
			logger.Error(err),
			logger.Uint64("segments_cut", stats.Segments),
			logger.Uint64("discontinuities", stats.Discontinuities),
			logger.String("last_segment_pdt", stats.LastSegmentPDT.UTC().Format(time.RFC3339Nano)))
		return true

	default:
		*rejected++
		// Rate limited: a persistently malformed producer would otherwise log
		// once per audio frame.
		if now := time.Now(); now.Sub(*lastRejectLog) >= hlsDropLogInterval {
			*lastRejectLog = now
			apicore.GetLogger().Warn("Native HLS rejected a PCM chunk; dropping it and continuing",
				logger.String("source_id", sanitizedID),
				logger.Int64("rejected_total", *rejected),
				logger.Error(err))
		}
		return false
	}
}

// serveNativePlaylist writes the muxer's current media playlist.
//
// There is no PDT rewriting: go-hls takes program-date-time from the capture
// timestamps, so there is nothing to correct after the fact. That does not make
// the times exact. The timestamps of an HLS source are the arrival times of its
// bursts, and the published times can be many seconds ahead of the wall clock or
// behind it; see hls.Stream.Write.
func (c *Handler) serveNativePlaylist(ctx echo.Context, sourceID string, stream *HLSStreamInfo) error {
	c.setHLSHeaders(ctx)
	ctx.Response().Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	ctx.Response().Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")

	// One snapshot for both, rather than a Playlist call and a Stats call that
	// could land either side of a segment cut. Retained is then exactly the
	// segment count of the playlist being served, not a count from a
	// neighbouring instant that the Retry-After decision below would have to
	// treat as a bound.
	playlist, stats := stream.mux.PlaylistAndStats()

	c.checkNativeStreamFreshness(sourceID, &stats)

	// Tell a client polling before the first segment how long to wait.
	if stats.Retained == 0 {
		ctx.Response().Header().Set("Retry-After", strconv.Itoa(c.getEffectiveSegmentLength()))
	}

	return ctx.String(http.StatusOK, playlist)
}

// checkNativeStreamFreshness warns when a stream has stopped producing segments.
//
// It keys on LastSegmentPDT rather than on Stats.Failed, because Failed reports
// only a latched encode error. The failure this exists to catch is the opposite
// one: a source that goes quiet produces no error at all, so the muxer stays
// healthy while the playlist silently stops advancing.
func (c *Handler) checkNativeStreamFreshness(sourceID string, stats *hls.Stats) {
	if stats.LastSegmentPDT.IsZero() {
		return // no segment cut yet; the stream is still starting up
	}

	// Rate limited through the shared lastFreshnessCheck map, so a polling client
	// cannot turn this into a per-request warning.
	now := time.Now()
	if last, ok := lastFreshnessCheck.Load(sourceID); ok {
		if lastTime, isTime := last.(time.Time); isTime && now.Sub(lastTime) < hlsFreshnessCheckInterval {
			return
		}
	}
	lastFreshnessCheck.Store(sourceID, now)

	staleAfter := time.Duration(c.getEffectiveSegmentLength()*hlsSegmentFreshnessMultiplier) * time.Second
	if c.isHLSSource(sourceID) {
		// Its published times can be this far behind while audio still arrives.
		staleAfter += hlsSourceMaxStallGap
	}
	if age := now.Sub(stats.LastSegmentPDT); age > staleAfter {
		apicore.GetLogger().Warn("Stale native HLS segments detected (source may have stopped delivering audio)",
			logger.String("source_id", privacy.SanitizeRTSPUrl(sourceID)),
			logger.String("newest_segment_age", age.Round(time.Second).String()),
			logger.String("stale_threshold", staleAfter.String()),
			logger.Uint64("segments_cut", stats.Segments),
			// These two help to tell a source that has stopped from one that is
			// losing audio. A rising discontinuity count means that audio is lost
			// or very late, or that the clock was stepped. Drift is what the muxer
			// absorbed without a break: clock differences, losses it did not
			// declare, and audio that arrived far ahead of its time, such as the
			// first burst of an HLS source.
			logger.String("drift_correction", stats.DriftCorrection.Round(time.Millisecond).String()),
			logger.Uint64("discontinuities", stats.Discontinuities),
			logger.Bool("encode_failed", stats.Failed))
	}
}

// serveNativeContent writes the init segment or one media segment from memory.
func (c *Handler) serveNativeContent(ctx echo.Context, stream *HLSStreamInfo, requestPath string) error {
	// Traversal is unreachable here because nothing below this line touches a
	// filesystem: the name is either matched against a literal or parsed to a
	// sequence number and looked up in an in-memory segment window. That, not
	// the check immediately below, is what makes securefs unnecessary. The separator
	// rejection is defence in depth, and a reminder that any future branch which
	// did resolve a name against disk would need securefs rather than this.
	if requestPath == "" || strings.ContainsAny(requestPath, `/\`) {
		return c.HandleError(ctx, nil, "Invalid segment path", http.StatusBadRequest)
	}

	if requestPath == hls.InitSegmentName {
		return c.serveNativeBytes(ctx, requestPath, stream.mux.InitSegment(), stream.streamEpoch)
	}

	seq, ok := hls.ParseSegmentName(requestPath)
	if !ok {
		return c.HandleError(ctx, nil, "Invalid segment path", http.StatusBadRequest)
	}

	segment, ok := stream.mux.Segment(seq)
	if !ok {
		// The segment has scrolled out of the window (or is not cut yet), which is
		// what a client that fell too far behind should see. Logged at debug so a
		// client that keeps requesting evicted segments is diagnosable.
		apicore.GetLogger().Debug("Native HLS segment not available (client fell behind the window)",
			logger.String("source_id", privacy.SanitizeRTSPUrl(stream.SourceID)),
			logger.Uint64("requested_seq", seq),
			logger.Uint64("segments_total", stream.mux.Stats().Segments))
		return c.HandleError(ctx, nil, "Segment no longer available", http.StatusNotFound)
	}

	// Validate on the stream epoch, not segment.PDT. PDT is the SOURCE's capture
	// clock, and sequence numbers restart at zero on every stream restart, so a
	// client holding segment0 from a previous stream could send If-Modified-Since
	// with a newer PDT and get a 304 for different audio. The epoch is this
	// process's own monotonic-enough per-stream value and cannot collide.
	return c.serveNativeBytes(ctx, requestPath, segment.Data, stream.streamEpoch)
}

// serveNativeBytes writes one in-memory artifact over HTTP.
//
// http.ServeContent rather than a plain blob write, so range and conditional
// requests are answered. Range support is worth having because AVFoundation
// issues byte-range requests for fMP4 and the frontend falls back to native HLS
// (Safari/iOS) there.
//
// modTime is the caller's choice of validator; see the call sites for why it is
// the stream epoch rather than per-segment capture time.
func (c *Handler) serveNativeBytes(ctx echo.Context, name string, data []byte, modTime time.Time) error {
	c.setHLSHeaders(ctx)
	c.setHLSContentType(ctx, name)
	http.ServeContent(ctx.Response(), ctx.Request(), name, modTime, bytes.NewReader(data))
	return nil
}

// waitForNativePlaylist polls until the muxer advertises enough segments for
// immediate playback, reading the muxer's published snapshot rather than any
// file on disk.
//
// The segment count matters: hls.js needs two fragments before it calls play(),
// so returning after one costs the client a full playlist reload cycle, which
// is audible as a delayed start.
func (c *Handler) waitForNativePlaylist(ctx echo.Context, sourceID string, stream *HLSStreamInfo) bool {
	playlistCtx, cancel := context.WithTimeout(ctx.Request().Context(), hlsPlaylistWaitTimeout)
	defer cancel()

	ticker := time.NewTicker(hlsPlaylistPollInterval)
	defer ticker.Stop()

	for {
		if stream.mux.Ready(hlsMinSegments) {
			return true
		}
		if !c.hlsStreamExists(sourceID) {
			return false
		}
		select {
		case <-playlistCtx.Done():
			return false
		case <-ticker.C:
		}
	}
}
