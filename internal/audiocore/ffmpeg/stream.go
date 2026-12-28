package ffmpeg

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tphakala/birdnet-go/internal/alerting"
	"github.com/tphakala/birdnet-go/internal/audiocore"
	"github.com/tphakala/birdnet-go/internal/audiocore/buffer"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/privacy"
)

// Constants for FFmpeg stream management.
const (
	// Buffer size for reading FFmpeg stdout.
	ffmpegBufferSize = 32768

	// bitsPerByte converts a configured bit depth to a PCM sample size in bytes.
	bitsPerByte = 8

	// defaultPCMSampleBytes is the sample size for the s16le output format that
	// buildOutputArgs falls back to for any bit depth other than 16, 24 or 32.
	defaultPCMSampleBytes = 2

	// Health check intervals and timeouts.
	healthCheckInterval  = 5 * time.Second
	silenceTimeout       = 90 * time.Second
	silenceCheckInterval = 10 * time.Second

	// Process management timeouts.
	processCleanupTimeout = 5 * time.Second
	processQuickExitTime  = 5 * time.Second
	stderrDrainTimeout    = 500 * time.Millisecond // extra wait for stderr flush after quick-exit timeout

	// Backoff settings.
	defaultBackoffDuration = 5 * time.Second
	maxBackoffDuration     = 2 * time.Minute

	// Health check thresholds (defaults, can be overridden by StreamConfig).
	defaultHealthyDataThreshold   = 60 * time.Second
	defaultReceivingDataThreshold = 5 * time.Second
	defaultGracePeriod            = 30 * time.Second

	// Circuit breaker settings.
	circuitBreakerThreshold = 10
	circuitBreakerCooldown  = 30 * time.Second

	// Circuit breaker graduated failure thresholds.
	circuitBreakerImmediateThreshold = 3
	circuitBreakerRapidThreshold     = 5
	circuitBreakerQuickThreshold     = 8

	// audioOnlyFallbackThreshold is the number of RTSP process failures with no
	// audio ever received that trigger the audio-only fallback:
	// the stream stops requesting -allowed_media_types audio and asks for the
	// full stream instead (issue #3902). Kept below circuitBreakerImmediateThreshold
	// so the fallback engages before the circuit breaker locks the source out.
	audioOnlyFallbackThreshold = 2

	// Circuit breaker runtime thresholds.
	circuitBreakerImmediateRuntime = 1 * time.Second
	circuitBreakerRapidRuntime     = 5 * time.Second
	circuitBreakerQuickRuntime     = 30 * time.Second

	// Circuit breaker stability requirements.
	circuitBreakerMinStabilityTime  = 30 * time.Second
	circuitBreakerMinStabilityBytes = 100 * 1024

	// Drop logging settings.
	dropLogInterval = 30 * time.Second

	// Maximum safe exponent for bit shift to prevent overflow.
	maxBackoffExponent = 20

	// Restart jitter to prevent thundering herd effect.
	restartJitterPercentMax = 20

	// Extreme failure penalty: once a stream has restarted more than
	// extremeFailureThreshold times, add an escalating delay on top of the
	// capped exponential backoff, growing by extremeFailureDelayStep per
	// restart up to extremeFailureDelayCap.
	extremeFailureThreshold = 50
	extremeFailureDelayStep = 10 * time.Second
	extremeFailureDelayCap  = 5 * time.Minute

	// Timeout settings for FFmpeg streams.
	defaultTimeoutMicroseconds = 10000000
	minTimeoutMicroseconds     = 1000000

	// FFmpeg error tracking settings.
	maxErrorHistorySize       = 100
	maxErrorHistoryExposed    = 10
	earlyErrorDetectionWindow = 5 * time.Second

	// Maximum number of state transitions to keep in history.
	maxStateHistory = 100
	// maxStateHistoryExposed caps how many recent state transitions the health
	// snapshot surfaces to the API.
	maxStateHistoryExposed = 10
)

// getStreamLogger returns the logger for FFmpeg stream operations.
func getStreamLogger() logger.Logger {
	return audiocore.GetLogger()
}

// String representations of ProcessState values, exported so that other
// packages can compare against them without duplicating raw literals.
const (
	ProcessStateIdle        = "idle"
	ProcessStateStarting    = "starting"
	ProcessStateRunning     = "running"
	ProcessStateRestarting  = "restarting"
	ProcessStateBackoff     = "backoff"
	ProcessStateCircuitOpen = "circuit_open"
	ProcessStateStopped     = "stopped"
)

// ProcessState represents the current lifecycle state of an FFmpeg process.
type ProcessState int

const (
	// StateIdle indicates the stream is created but Run() has not been called yet.
	StateIdle ProcessState = iota
	// StateStarting indicates the FFmpeg process is being started.
	StateStarting
	// StateRunning indicates the FFmpeg process is running and processing audio.
	StateRunning
	// StateRestarting indicates a restart has been requested.
	StateRestarting
	// StateBackoff indicates the stream is waiting before restart (exponential backoff).
	StateBackoff
	// StateCircuitOpen indicates the circuit breaker is open (waiting for cooldown).
	StateCircuitOpen
	// StateStopped indicates the stream has been permanently stopped.
	StateStopped
)

// String returns a human-readable name for the process state.
func (s ProcessState) String() string {
	switch s {
	case StateIdle:
		return ProcessStateIdle
	case StateStarting:
		return ProcessStateStarting
	case StateRunning:
		return ProcessStateRunning
	case StateRestarting:
		return ProcessStateRestarting
	case StateBackoff:
		return ProcessStateBackoff
	case StateCircuitOpen:
		return ProcessStateCircuitOpen
	case StateStopped:
		return ProcessStateStopped
	default:
		return fmt.Sprintf("unknown(%d)", s)
	}
}

// ProcessStateTransition records a transition between FFmpeg process states for
// the stream's internal state machine and debug history. It is distinct from
// audiocore.StateTransition, the producer-neutral transition the health snapshot
// exposes; GetHealth maps each of these onto that neutral type.
type ProcessStateTransition struct {
	From      ProcessState
	To        ProcessState
	Timestamp time.Time
	Reason    string
}

// validStateTransitions defines the allowed state transitions for validation.
var validStateTransitions = map[ProcessState][]ProcessState{
	StateIdle:        {StateStarting, StateStopped},
	StateStarting:    {StateRunning, StateBackoff, StateCircuitOpen, StateStopped},
	StateRunning:     {StateRestarting, StateBackoff, StateCircuitOpen, StateStopped},
	StateRestarting:  {StateStarting, StateBackoff, StateCircuitOpen, StateStopped},
	StateBackoff:     {StateStarting, StateCircuitOpen, StateStopped},
	StateCircuitOpen: {StateStarting, StateStopped},
	StateStopped:     {},
}

// isValidTransition checks if a state transition is allowed.
func isValidTransition(from, to ProcessState) bool {
	if from == to {
		return true
	}

	allowedTransitions, exists := validStateTransitions[from]
	if !exists {
		return false
	}

	return slices.Contains(allowedTransitions, to)
}

// StreamConfig carries all configuration needed by a Stream.
// It replaces direct reads from conf.Setting().
type StreamConfig struct {
	// URL is the stream URL (e.g., rtsp://host/stream).
	URL string

	// SourceID is the unique identifier for this source.
	SourceID string

	// SourceName is the human-readable display name.
	SourceName string

	// Type is the source type (e.g., "rtsp", "http", "hls").
	Type string

	// SampleRate in Hz (e.g., 48000). This is the desired output rate.
	SampleRate int

	// SourceSampleRate is the actual sample rate of the remote source,
	// discovered by probing. Zero means unknown (probe failed or local source).
	SourceSampleRate int

	// SourceSampleRateEstimated marks SourceSampleRate as a fallback estimate
	// reused after a failed probe rather than a fresh probe result. When true,
	// output resampling is forced so FFmpeg always emits SampleRate even if the
	// live source rate has drifted from the estimate (#4350).
	SourceSampleRateEstimated bool

	// BitDepth in bits (e.g., 16).
	BitDepth int

	// Channels count (e.g., 1 for mono).
	Channels int

	// SourceChannels is the actual channel count of the remote source.
	// Used by the channel mode safety guard: pan filter is only applied
	// when the source actually has multiple channels.
	SourceChannels int

	// ChannelMode controls how multi-channel audio is handled.
	// Values: "downmix" (default), "left", "right".
	ChannelMode string

	// MediaMode controls which RTSP media is requested from the camera.
	// Values: "auto", "audio-only", "full-stream" (empty = full-stream). Only
	// applied for RTSP sources.
	MediaMode string

	// FFmpegPath is the absolute path to the FFmpeg binary.
	FFmpegPath string

	// Transport is the RTSP transport protocol ("tcp" or "udp").
	Transport string

	// LogLevel is the FFmpeg log level (e.g., "error").
	LogLevel string

	// FFmpegParameters are additional parameters passed to FFmpeg.
	FFmpegParameters []string

	// HealthyDataThreshold is how long without data before marking unhealthy.
	// Zero uses defaultHealthyDataThreshold.
	HealthyDataThreshold time.Duration

	// SilenceTimeout is how long without any received data before the stream
	// forces a restart. Zero uses the package default (silenceTimeout, 90 s).
	// Exposed so characterization tests can drive the silence watchdog in
	// seconds without mutating the package-level constant; production callers
	// leave it zero.
	SilenceTimeout time.Duration

	// Debug enables verbose debug logging.
	Debug bool
}

// safeURL returns a privacy-sanitised version of the stream URL.
func (c *StreamConfig) safeURL() string {
	return privacy.SanitizeStreamUrl(c.URL)
}

// sourceType returns the audiocore.SourceType derived from the config Type string.
func (c *StreamConfig) sourceType() audiocore.SourceType {
	switch strings.ToLower(c.Type) {
	case "rtsp":
		return audiocore.SourceTypeRTSP
	case "http", "https":
		return audiocore.SourceTypeHTTP
	case "hls":
		return audiocore.SourceTypeHLS
	case "rtmp":
		return audiocore.SourceTypeRTMP
	case "udp":
		return audiocore.SourceTypeUDP
	case "audio_card":
		return audiocore.SourceTypeAudioCard
	case "file":
		return audiocore.SourceTypeFile
	default:
		return audiocore.SourceTypeUnknown
	}
}

// needsOutputResampling reports whether FFmpeg should resample the decoded
// audio to the configured sample rate via -ar/-ac output flags.
// When the source rate is known (probed) and matches the target, no
// resampling is needed. When unknown (probe failed) or different from
// the target, FFmpeg must resample to ensure the pipeline gets the
// expected rate.
func (c *StreamConfig) needsOutputResampling() bool {
	if c.SourceSampleRate == 0 {
		return true
	}
	// A fallback estimate may no longer match the live source rate, so force
	// resampling to guarantee the pipeline receives exactly SampleRate (#4350).
	if c.SourceSampleRateEstimated {
		return true
	}
	return c.SourceSampleRate != c.SampleRate
}

// healthyThreshold returns the configured healthy data threshold or the default.
func (c *StreamConfig) healthyThreshold() time.Duration {
	if c.HealthyDataThreshold > 0 {
		return c.HealthyDataThreshold
	}
	return defaultHealthyDataThreshold
}

// effectiveSilenceTimeout returns the configured silence timeout or the package
// default (silenceTimeout) when it is unset or non-positive.
func (c *StreamConfig) effectiveSilenceTimeout() time.Duration {
	if c.SilenceTimeout > 0 {
		return c.SilenceTimeout
	}
	return silenceTimeout
}

// secondsSinceOrZero returns seconds since t, or 0 if t is zero.
func secondsSinceOrZero(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return time.Since(t).Seconds()
}

// formatLastDataDescription returns a human-readable description of when data was last received.
func formatLastDataDescription(t time.Time) string {
	if t.IsZero() {
		return "never received data"
	}
	return fmt.Sprintf("%.1fs ago", time.Since(t).Seconds())
}

// formatDuration formats a time.Duration into a human-readable string.
func formatDuration(d time.Duration) string {
	if d < 0 {
		return fmt.Sprintf("-%s", formatDuration(-d))
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Round(time.Millisecond).Milliseconds())
	}
	if d < time.Minute {
		rounded := int(d.Round(time.Second).Seconds())
		if rounded >= 60 {
			return "1m 0s"
		}
		return fmt.Sprintf("%ds", rounded)
	}
	if d < time.Hour {
		d = d.Round(time.Second)
		minutes := int(d.Minutes())
		seconds := int(d.Seconds()) % 60
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	}
	d = d.Round(time.Second)
	hours := int(d.Hours())
	minutes := int(d.Minutes()) % 60
	seconds := int(d.Seconds()) % 60
	return fmt.Sprintf("%dh %dm %ds", hours, minutes, seconds)
}

// stderrTailMaxBytes bounds how many trailing bytes of FFmpeg stderr are kept
// for diagnostics. FFmpeg error and warning output is only inspected during the
// early-detection and quick-exit windows (a few seconds after process start),
// so a 64 KiB tail comfortably holds the relevant lines while preventing the
// buffer from growing for the entire lifetime of a long-lived stream. Before
// this cap the capture used an unbounded bytes.Buffer that only reset on a
// process restart, so a stream that stayed up for a day accumulated gigabytes
// of stderr in memory (issue #4257).
const stderrTailMaxBytes = 64 << 10 // 64 KiB

// boundedBuffer is an io.Writer that retains only the most recent limit() bytes
// written to it, discarding older data on overflow. It replaces the unbounded
// bytes.Buffer previously used to capture FFmpeg stderr, whose size scaled with
// stream uptime rather than staying bounded.
//
// boundedBuffer is NOT safe for concurrent use on its own; callers must provide
// external synchronization. Stream serializes all access through stderrMu.
type boundedBuffer struct {
	buf []byte
	// limitBytes caps the retained size. A value <= 0 selects
	// stderrTailMaxBytes, so the zero value is already bounded.
	limitBytes int
}

// limit returns the effective retention cap in bytes.
func (b *boundedBuffer) limit() int {
	if b.limitBytes <= 0 {
		return stderrTailMaxBytes
	}
	return b.limitBytes
}

// Write appends p, keeping only the trailing limit() bytes and discarding older
// data on overflow. It never returns an error and always reports len(p) written,
// so it satisfies io.Writer and never stalls the io.Copy that feeds it from the
// FFmpeg stderr pipe.
func (b *boundedBuffer) Write(p []byte) (n int, err error) {
	n = len(p)
	maxBytes := b.limit()

	if n >= maxBytes {
		// This single write already fills or exceeds the window; keep only its
		// trailing maxBytes and drop everything retained before it.
		b.buf = append(b.buf[:0], p[n-maxBytes:]...)
		return n, nil
	}

	if len(b.buf)+n > maxBytes {
		// Drop the oldest bytes so existing content plus p fits in maxBytes,
		// preserving the most recent data. copy compacts the surviving tail to
		// the front (safe for the overlapping ranges).
		drop := len(b.buf) + n - maxBytes
		b.buf = b.buf[:copy(b.buf, b.buf[drop:])]
	}

	b.buf = append(b.buf, p...)
	return n, nil
}

// String returns the retained bytes as a string, matching bytes.Buffer.String.
func (b *boundedBuffer) String() string {
	return string(b.buf)
}

// Reset discards all retained bytes while keeping the backing array for reuse,
// matching bytes.Buffer.Reset.
func (b *boundedBuffer) Reset() {
	b.buf = b.buf[:0]
}

// stderrLogTailMaxBytes caps how much of the captured FFmpeg stderr is attached
// to the process-ended log lines. The capture itself is bounded to
// stderrTailMaxBytes; this keeps the log field small and readable while still
// showing the last handful of FFmpeg messages that explain why the process
// stopped.
const stderrLogTailMaxBytes = 2 << 10 // 2 KiB

// stderrLogTail returns the trailing snippet of s used for a stderr-on-exit log
// field: at most maxBytes trailing bytes, with surrounding whitespace trimmed. A
// leading partial line is dropped so the snippet starts on a line boundary, but
// only when the cut bisects a line; if the retained suffix already begins right
// after a newline its first line is kept whole. It performs no locking or
// sanitization; callers do both. A maxBytes <= 0 returns the whole trimmed input.
func stderrLogTail(s string, maxBytes int) string {
	if maxBytes > 0 && len(s) > maxBytes {
		start := len(s) - maxBytes
		// When the cut bisects a line (the byte before the retained suffix is not
		// a newline), drop the leading partial line so the snippet starts on a
		// line boundary, but only when content remains after the break. When the
		// cut already lands on a boundary, keep the complete first line.
		if s[start-1] != '\n' {
			if nl := strings.IndexByte(s[start:], '\n'); nl >= 0 && start+nl+1 < len(s) {
				start += nl + 1
			}
		}
		s = s[start:]
	}
	return strings.TrimSpace(s)
}

// threadSafeWriter wraps a boundedBuffer with mutex protection for concurrent access.
type threadSafeWriter struct {
	buf *boundedBuffer
	mu  *sync.RWMutex
}

// Write implements io.Writer with thread-safe access.
func (w *threadSafeWriter) Write(p []byte) (n int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

// Stream manages a single FFmpeg process for audio streaming.
// It handles process lifecycle, health monitoring, data tracking, and automatic recovery.
// Instead of writing to global buffers, it invokes callbacks for each data frame.
type Stream struct {
	config StreamConfig

	// Callbacks.
	onFrame func(frame audiocore.AudioFrame)
	onReset func(sourceID string)

	// Optional metrics.
	metrics audiocore.StreamMetrics

	// Process management.
	cmd      *exec.Cmd
	cmdMu    sync.Mutex
	stdout   io.ReadCloser
	stderr   boundedBuffer
	stderrMu sync.RWMutex

	// State management.
	ctx         context.Context
	cancel      context.CancelCauseFunc
	cancelMu    sync.RWMutex
	restartChan chan struct{}
	stopChan    chan struct{}
	stopOnce    sync.Once
	stopped     bool
	stoppedMu   sync.RWMutex

	// Health tracking.
	lastDataTime   time.Time
	lastDataMu     sync.RWMutex
	restartCount   int
	restartCountMu sync.Mutex

	// Concurrent restart protection.
	restartInProgress bool
	restartMu         sync.Mutex

	// Process lifecycle metrics.
	totalProcessCount   int64
	shortLivedProcesses int64
	processMetricsMu    sync.Mutex

	// Data tracking.
	totalBytesReceived int64
	bytesReceivedMu    sync.RWMutex
	dataRateCalc       *audiocore.DataRateMeter

	// Process timing.
	processStartTime time.Time

	// Backoff for restarts.
	backoffDuration time.Duration
	maxBackoff      time.Duration

	// Circuit breaker state.
	consecutiveFailures int
	circuitOpenTime     time.Time
	circuitMu           sync.Mutex

	// RTSP audio-only fallback state. BirdNET-Go requests audio-only via
	// -allowed_media_types audio to avoid opening a camera video slot (#3798),
	// but some cameras cannot SETUP the audio track alone and never deliver audio
	// (#3902). audioOnlyFallback latches true after audioOnlyFailures reaches
	// audioOnlyFallbackThreshold failures with no audio ever received, at which
	// point the stream requests the full stream (video dropped via -vn).
	// receivedAudio guards against engaging the fallback on a source that has
	// already proven audio-only works, so a later transient failure never trips it.
	audioOnlyFallback atomic.Bool
	receivedAudio     atomic.Bool
	audioOnlyFailures atomic.Int32

	// partialFrameCarries counts reads that ended part-way through a PCM frame,
	// forcing readStdout to hold the remainder for the next read. Diagnostic
	// only: a partial read is normal pipe behaviour and self correcting, but the
	// rate shows whether realignment is engaging and how often.
	partialFrameCarries atomic.Int64

	// Dropped data tracking.
	lastDropLogTime time.Time
	dropLogMu       sync.Mutex

	// Stream creation time for grace period calculation.
	streamCreatedAt   time.Time
	streamCreatedAtMu sync.RWMutex

	// Process state tracking.
	processState     ProcessState
	processStateMu   sync.RWMutex
	stateTransitions []ProcessStateTransition
	transitionsMu    sync.Mutex

	// FFmpeg error tracking for diagnostics.
	errorContexts   []*audiocore.StreamErrorContext
	errorContextsMu sync.RWMutex
	maxErrorHistory int

	// Process exit info captured from cmd.Wait() for diagnostics.
	exitExitCode     int
	exitProcessState string
	exitWaitCalled   bool
	exitInfoMu       sync.Mutex

	// Optional buffer manager used to pool stdout read buffers. When nil the
	// reader falls back to a fresh make() per iteration (legacy behavior).
	bufMgr *buffer.Manager
}

// NewStream creates a new FFmpeg stream handler.
// The onFrame callback is invoked for each chunk of audio data read from FFmpeg
// with a fully populated AudioFrame including source metadata.
// The onReset callback is invoked when the stream restarts, allowing consumers to reset state.
// bufMgr is an optional buffer manager used to pool stdout read buffers via
// FrameRef; when nil, readStdout falls back to a fresh per-iteration allocation.
func NewStream(cfg *StreamConfig, onFrame func(frame audiocore.AudioFrame), onReset func(sourceID string), metrics audiocore.StreamMetrics, bufMgr *buffer.Manager) *Stream {
	s := &Stream{
		config:           *cfg,
		onFrame:          onFrame,
		onReset:          onReset,
		metrics:          metrics,
		restartChan:      make(chan struct{}, 1),
		stopChan:         make(chan struct{}),
		backoffDuration:  defaultBackoffDuration,
		maxBackoff:       maxBackoffDuration,
		lastDataTime:     time.Time{},
		dataRateCalc:     audiocore.NewDataRateMeter(audiocore.DataRateWindowSize),
		lastDropLogTime:  time.Now(),
		streamCreatedAt:  time.Now(),
		processState:     StateIdle,
		stateTransitions: make([]ProcessStateTransition, 0, maxStateHistory),
		errorContexts:    make([]*audiocore.StreamErrorContext, 0, maxErrorHistorySize),
		maxErrorHistory:  maxErrorHistorySize,
		bufMgr:           bufMgr,
	}
	// Record the ingest engine once at construction, matching the native producer,
	// so the audio_stream_engine metric is populated for the default FFmpeg path
	// too (native emits EngineNative in its own constructor).
	if metrics != nil {
		metrics.SetStreamEngine(cfg.SourceID, audiocore.EngineFFmpeg)
	}
	return s
}

// transitionState safely transitions the process state and logs the change.
// Lenient mode: invalid transitions are logged in debug mode but still applied.
// Idempotent transitions (same state) are silently ignored.
func (s *Stream) transitionState(to ProcessState, reason string) {
	s.processStateMu.Lock()
	from := s.processState

	if from == to {
		s.processStateMu.Unlock()
		if s.config.Debug {
			getStreamLogger().Debug("idempotent state transition ignored",
				logger.String("url", s.config.safeURL()),
				logger.String("source_id", s.config.SourceID),
				logger.String("state", from.String()),
				logger.String("reason", reason),
				logger.String("component", "ffmpeg-stream"),
				logger.String("operation", "state_transition_noop"))
		}
		return
	}

	// Terminal state safeguard: never allow leaving StateStopped.
	if from == StateStopped && to != StateStopped {
		s.processStateMu.Unlock()
		getStreamLogger().Warn("blocked transition out of terminal state",
			logger.String("url", s.config.safeURL()),
			logger.String("source_id", s.config.SourceID),
			logger.String("from", from.String()),
			logger.String("to", to.String()),
			logger.String("reason", reason),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "state_transition_blocked"))
		return
	}

	if !isValidTransition(from, to) && s.config.Debug {
		getStreamLogger().Warn("invalid state transition detected (applying anyway for robustness)",
			logger.String("url", s.config.safeURL()),
			logger.String("source_id", s.config.SourceID),
			logger.String("from", from.String()),
			logger.String("to", to.String()),
			logger.String("reason", reason),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "state_transition_invalid"))
	}

	s.processState = to
	s.processStateMu.Unlock()

	transition := ProcessStateTransition{
		From:      from,
		To:        to,
		Timestamp: time.Now(),
		Reason:    reason,
	}

	s.transitionsMu.Lock()
	s.stateTransitions = append(s.stateTransitions, transition)
	if len(s.stateTransitions) > maxStateHistory {
		s.stateTransitions = s.stateTransitions[len(s.stateTransitions)-maxStateHistory:]
	}
	s.transitionsMu.Unlock()

	getStreamLogger().Info("process state transition",
		logger.String("url", s.config.safeURL()),
		logger.String("source_id", s.config.SourceID),
		logger.String("from", from.String()),
		logger.String("to", to.String()),
		logger.String("reason", reason),
		logger.String("component", "ffmpeg-stream"),
		logger.String("operation", "state_transition"))
}

// GetProcessState returns the current process state (thread-safe).
func (s *Stream) GetProcessState() ProcessState {
	s.processStateMu.RLock()
	defer s.processStateMu.RUnlock()
	return s.processState
}

// GetStateHistory returns recent state transitions for debugging (thread-safe).
func (s *Stream) GetStateHistory() []ProcessStateTransition {
	s.transitionsMu.Lock()
	defer s.transitionsMu.Unlock()
	return slices.Clone(s.stateTransitions)
}

// Run starts and manages the FFmpeg process lifecycle.
// It runs in a loop, automatically restarting the process on failures with exponential backoff.
// The function returns when the context is cancelled or Stop() is called.
func (s *Stream) Run(parentCtx context.Context) {
	func() {
		s.cancelMu.Lock()
		defer s.cancelMu.Unlock()
		s.ctx, s.cancel = context.WithCancelCause(parentCtx)
	}()

	defer func() {
		s.cancelMu.Lock()
		defer s.cancelMu.Unlock()
		if s.cancel != nil {
			s.cancel(fmt.Errorf("Stream: Run() loop exiting for %s", s.config.safeURL()))
		}
	}()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.stopChan:
			return
		default:
			// Check circuit breaker and wait only for remaining cooldown.
			if remaining, open := s.circuitCooldownRemaining(); open {
				s.transitionState(StateCircuitOpen, fmt.Sprintf("circuit breaker cooldown: %s remaining", formatDuration(remaining)))
				select {
				case <-time.After(remaining):
					continue
				case <-s.ctx.Done():
					return
				case <-s.stopChan:
					return
				}
			}

			s.transitionState(StateStarting, "initiating FFmpeg process start")

			if err := s.startProcess(); err != nil {
				getStreamLogger().Error("failed to start FFmpeg process",
					logger.String("url", s.config.safeURL()),
					logger.Error(err),
					logger.String("component", "ffmpeg-stream"),
					logger.String("operation", "start_process"))
				alerting.TryPublish(&alerting.AlertEvent{
					ObjectType: alerting.ObjectTypeStream,
					EventName:  alerting.EventStreamError,
					Properties: map[string]any{
						alerting.PropertyStreamName: s.config.SourceName,
						alerting.PropertyStreamURL:  s.config.safeURL(),
						alerting.PropertyError:      err.Error(),
					},
				})
				s.recordFailure(0)
				currentState := s.GetProcessState()
				if currentState != StateCircuitOpen {
					s.handleRestartBackoff()
				}
				continue
			}

			s.transitionState(StateRunning, "FFmpeg process started successfully")

			// Capture processStartTime before processAudio runs, because
			// processAudio may call cleanupProcess (on restart/cancel) which
			// zeros processStartTime before we can compute runtime metrics.
			processStartTime := func() time.Time {
				s.cmdMu.Lock()
				defer s.cmdMu.Unlock()
				return s.processStartTime
			}()

			err := s.processAudio()

			s.stoppedMu.RLock()
			stopped := s.stopped
			s.stoppedMu.RUnlock()

			if stopped {
				return
			}

			runtime := time.Since(processStartTime)

			fallbackEngaged := false
			abnormalExit := err != nil && !errors.Is(err, context.Canceled)
			if abnormalExit {
				s.recordFailure(runtime)
				// Latch to the full-stream request if repeated RTSP failures with
				// no audio point at an audio-only handshake the camera cannot
				// honor (issue #3902). When it engages, skip this iteration's
				// backoff below so the full-stream attempt starts immediately.
				fallbackEngaged = s.maybeEngageAudioOnlyFallback()
				errorMsg := err.Error()
				sanitizedError := privacy.SanitizeFFmpegError(errorMsg)
				isSilenceTimeout := isSilenceTimeoutError(err)

				// Publish stream event for alerting rules.
				// A normal EOF (audio already seen) or a canceled context returns
				// nil from handleReadError and never reaches here; a data-less EOF
				// timeout surfaces as a generic stream error. Only silence timeouts
				// are classified as disconnections.
				eventName := alerting.EventStreamError
				if isSilenceTimeout {
					eventName = alerting.EventStreamDisconnected
				}
				alerting.TryPublish(&alerting.AlertEvent{
					ObjectType: alerting.ObjectTypeStream,
					EventName:  eventName,
					Properties: map[string]any{
						alerting.PropertyStreamName: s.config.SourceName,
						alerting.PropertyStreamURL:  s.config.safeURL(),
						alerting.PropertyError:      sanitizedError,
					},
				})

				getStreamLogger().Warn("FFmpeg process ended",
					logger.String("url", s.config.safeURL()),
					logger.String("error", sanitizedError),
					logger.Float64("runtime_seconds", runtime.Seconds()),
					logger.String("component", "ffmpeg-stream"),
					logger.String("operation", "process_ended"))

				if isSilenceTimeout {
					s.resetForSilenceTimeout()
				}
			} else {
				getStreamLogger().Info("FFmpeg process ended normally",
					logger.String("url", s.config.safeURL()),
					logger.Float64("runtime_seconds", runtime.Seconds()),
					logger.String("component", "ffmpeg-stream"),
					logger.String("operation", "process_ended"))
				s.resetFailures()
			}

			s.cleanupProcess()

			// Surface the tail of FFmpeg's own stderr so operators can see why it
			// stopped. It is otherwise only read during the early-detection and
			// quick-exit windows, so a steady-state exit would leave it unlogged.
			// Logged after cleanupProcess so cmd.Wait has flushed the final stderr:
			// WARN for an abnormal exit, DEBUG for a normal one, and only when
			// non-empty.
			s.logStderrTailOnExit(abnormalExit)

			// Notify consumers of stream restart.
			if s.onReset != nil {
				s.onReset(s.config.SourceID)
			}

			// Skip the backoff on the iteration that engaged the audio-only
			// fallback so the first full-stream attempt starts immediately
			// (issue #3902); a later full-stream failure backs off normally.
			currentState := s.GetProcessState()
			if currentState != StateCircuitOpen && !fallbackEngaged {
				s.handleRestartBackoff()
			}
		}
	}
}

// startProcess starts the FFmpeg process.
func (s *Stream) startProcess() error {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	if err := ValidateFFmpegPath(s.config.FFmpegPath); err != nil {
		return errors.Newf("FFmpeg validation failed: %w", err).
			Category(errors.CategoryValidation).
			Component("ffmpeg-stream").
			Context("operation", "start_process").
			Context("ffmpeg_path", s.config.FFmpegPath).
			Build()
	}

	if s.config.URL == "" {
		return errors.Newf("connection string is empty for source %s, cannot start FFmpeg", s.config.SourceID).
			Category(errors.CategoryValidation).
			Component("ffmpeg-stream").
			Context("operation", "start_process").
			Context("source_id", s.config.SourceID).
			Build()
	}

	// Input args use the Stream's timeout-warning logging; output args are built
	// by the shared buildOutputArgs so this runtime path matches BuildFFmpegArgs.
	args := s.buildFFmpegInputArgs(s.config.FFmpegParameters)
	args = buildOutputArgs(args, &s.config)

	s.cmd = exec.CommandContext(s.ctx, s.config.FFmpegPath, args...) //nolint:gosec // G204: FFmpegPath from validated settings, args built internally

	setupProcessGroup(s.cmd)

	func() {
		s.stderrMu.Lock()
		defer s.stderrMu.Unlock()
		s.stderr.Reset()
	}()
	s.cmd.Stderr = &threadSafeWriter{buf: &s.stderr, mu: &s.stderrMu}

	var err error
	s.stdout, err = s.cmd.StdoutPipe()
	if err != nil {
		return errors.Newf("failed to create stdout pipe: %w", err).
			Category(errors.CategorySystem).
			Component("ffmpeg-stream").
			Context("operation", "start_process").
			Context("url", s.config.safeURL()).
			Build()
	}

	if err := s.cmd.Start(); err != nil {
		return errors.Newf("failed to start FFmpeg: %w", err).
			Category(errors.CategorySystem).
			Component("ffmpeg-stream").
			Context("operation", "start_process").
			Context("url", s.config.safeURL()).
			Context("transport", s.config.Transport).
			Build()
	}

	s.processStartTime = time.Now()

	currentTotal := func() int64 {
		s.processMetricsMu.Lock()
		defer s.processMetricsMu.Unlock()
		s.totalProcessCount++
		return s.totalProcessCount
	}()

	getStreamLogger().Info("FFmpeg process started",
		logger.String("source_id", s.config.SourceID),
		logger.String("url", s.config.safeURL()),
		logger.Int("pid", s.cmd.Process.Pid),
		logger.String("transport", s.config.Transport),
		logger.String("media_mode", effectiveMediaMode(&s.config)),
		logger.Int("target_sample_rate", s.config.SampleRate),
		logger.Int("source_sample_rate", s.config.SourceSampleRate),
		logger.Bool("ffmpeg_resampling", s.config.needsOutputResampling()),
		logger.Int64("total_process_count", currentTotal),
		logger.String("component", "ffmpeg-stream"),
		logger.String("operation", "start_process"))

	return nil
}

// buildFFmpegInputArgs constructs the FFmpeg input arguments for this stream.
// It delegates argument construction to the shared buildInputArgs so the runtime
// path builds the same argument structure as the unit-tested BuildFFmpegArgs.
// Both derive the audio-only decision from the same resolveAudioOnly helper, so
// they agree under every media mode; they differ only in that this path also
// consults the live reactive fallback latch (auto mode) and surfaces an invalid
// user-supplied timeout as a warning log (buildInputArgs silently falls back to
// the default).
func (s *Stream) buildFFmpegInputArgs(ffmpegParameters []string) []string {
	if hasUserTimeout, userTimeoutValue := detectUserTimeout(ffmpegParameters); hasUserTimeout {
		if err := validateTimeout(userTimeoutValue); err != nil {
			getStreamLogger().Warn("invalid user timeout, using default",
				logger.String("url", s.config.safeURL()),
				logger.String("user_timeout", userTimeoutValue),
				logger.Error(err),
				logger.String("component", "ffmpeg-stream"),
				logger.String("operation", "validate_timeout"))
		}
	}
	// The media mode decides whether to request audio-only. In auto mode the
	// reactive fallback (audioOnlyFallback) drops the restriction once the camera
	// proves it cannot SETUP the audio track alone (issue #3902); audio-only and
	// full-stream are deterministic and ignore the latch.
	audioOnly := resolveAudioOnly(&s.config, s.audioOnlyFallback.Load())
	return buildInputArgs(&s.config, ffmpegParameters, audioOnly)
}

// readResult carries the outcome of a single stdout.Read call from the
// dedicated reader goroutine back to the processAudio event loop.
type readResult struct {
	data []byte
	ref  *audiocore.FrameRef
	err  error
}

// processAudio reads and processes audio data from FFmpeg.
// A dedicated reader goroutine performs blocking stdout.Read calls and
// posts results to a channel, allowing the main event loop to remain
// responsive to restart, stop, and context-cancellation signals even
// when FFmpeg becomes unresponsive.
func (s *Stream) processAudio() error {
	startTime := time.Now()

	silenceCheckTicker := time.NewTicker(silenceCheckInterval)
	defer silenceCheckTicker.Stop()

	healthCheckDone := false
	healthCheckTimer := time.NewTimer(healthCheckInterval)
	defer func() {
		if !healthCheckTimer.Stop() {
			select {
			case <-healthCheckTimer.C:
			default:
			}
		}
	}()

	earlyErrorCheckTicker := time.NewTicker(500 * time.Millisecond)
	defer earlyErrorCheckTicker.Stop()

	earlyErrorCheckEnabled := true
	earlyErrorCheckTimer := time.NewTimer(earlyErrorDetectionWindow)
	defer func() {
		if !earlyErrorCheckTimer.Stop() {
			select {
			case <-earlyErrorCheckTimer.C:
			default:
			}
		}
	}()

	s.resetDataTracking()

	// Grab the stdout pipe once; closing it (via cleanupProcess) terminates the reader goroutine.
	s.cmdMu.Lock()
	stdout := s.stdout
	s.cmdMu.Unlock()

	if stdout == nil {
		// During intentional stop, cleanupProcess clears stdout before Run checks;
		// this is expected, not a warning condition.
		s.stoppedMu.RLock()
		stopped := s.stopped
		s.stoppedMu.RUnlock()
		if !stopped {
			getStreamLogger().Warn("stdout nil after successful process start, restarting",
				logger.String("source_id", s.config.SourceID))
		}
		return nil
	}

	// Channel through which the reader goroutine delivers read results.
	// Buffered by 1 so the reader doesn't block on send while the event
	// loop handles a control signal.
	readCh := make(chan readResult, 1)

	// readerDone is closed when the main event loop exits to unblock the
	// reader goroutine if readCh is full, preventing a goroutine leak.
	readerDone := make(chan struct{})
	// Defers run LIFO: close(readerDone) fires first (so any reader send
	// blocked on readCh unblocks via the readerDone branch and releases
	// its own ref there), then the drain runs to catch at most one
	// readResult the reader already buffered into readCh before we
	// signalled. Without this drain the pooled slice would leak from the
	// pool's perspective (GC still reclaims it).
	defer func() {
		select {
		case pending := <-readCh:
			pending.ref.Release()
		default:
		}
	}()
	defer close(readerDone)

	// Launch a dedicated reader goroutine. It exits when stdout is closed
	// (by cleanupProcess), on a read error, or when readerDone is closed.
	go s.readStdout(stdout, readCh, readerDone)

	for {
		if s.GetProcessState() == StateStopped {
			return nil
		}

		select {
		case result := <-readCh:
			if result.err != nil {
				return s.handleReadError(result.err, startTime)
			}
			s.dispatchAudioData(result.data, result.ref)

		case <-s.restartChan:
			getStreamLogger().Info("restart requested",
				logger.String("url", s.config.safeURL()),
				logger.String("component", "ffmpeg-stream"),
				logger.String("operation", "restart_requested"))
			s.cleanupProcess()
			s.restartMu.Lock()
			s.restartInProgress = false
			s.restartMu.Unlock()
			return nil

		case <-s.ctx.Done():
			s.cleanupProcess()
			return s.ctx.Err()

		case <-healthCheckTimer.C:
			if !healthCheckDone {
				healthCheckDone = true
				s.logStreamHealth()
			}

		case <-earlyErrorCheckTimer.C:
			earlyErrorCheckEnabled = false
			earlyErrorCheckTicker.Stop()
			select {
			case <-earlyErrorCheckTicker.C:
			default:
			}

		case <-earlyErrorCheckTicker.C:
			if earlyErrorCheckEnabled {
				if err := s.handleEarlyErrorDetection(); err != nil {
					return err
				}
			}

		case <-silenceCheckTicker.C:
			if err := s.handleSilenceTimeout(startTime); err != nil {
				return err
			}
		}
	}
}

// pcmFrameBytes returns the size in bytes of one interleaved PCM frame (one
// sample for each channel) in the raw stream FFmpeg writes to stdout.
//
// The sample size follows pcmSampleBytes, the byte-size twin of the format
// switch GetFFmpegFormat owns. The channel count follows
// effectiveOutputChannels, which accounts for the left and right channel modes
// where appendChannelArgs tells FFmpeg to fold a multi-channel source down to
// mono. Aligning on the whole interleaved frame keeps each sample intact across
// a read boundary, and for true multi-channel output keeps the channel order
// stable as well, so a read landing between the left and right sample of a
// stereo pair does not swap the two channels for the rest of the stream.
//
// The result is always at least 1 and never larger than ffmpegBufferSize, so
// callers can use it as a modulus and size their carry from it.
func pcmFrameBytes(cfg *StreamConfig) int {
	sampleBytes := pcmSampleBytes(cfg.BitDepth)
	channels := max(effectiveOutputChannels(cfg), 1)
	// Bound the multiplicand, not the product, so the multiplication cannot
	// overflow on a 32-bit build. A wrapped product would turn the modulus
	// callers apply into a divide by zero, or a negative make size, and
	// readStdout runs in a goroutine with no recover. The bound itself matters
	// too: a frame larger than the read buffer could never be completed, the
	// carry would fill the buffer, and every subsequent read would be handed a
	// zero-length slice, spinning hot without ever emitting a byte. No real
	// configuration reaches either case; byte alignment fails open.
	if channels > ffmpegBufferSize/sampleBytes {
		return 1
	}
	return sampleBytes * channels
}

// readStdout is the body of the dedicated reader goroutine launched by
// processAudio. When a buffer manager is wired it borrows a full-sized slice
// from the size-specific BytePool and attaches a FrameRef whose release
// closure returns the slice to the pool; otherwise it falls back to a fresh
// per-iteration allocation. It exits when stdout is closed (by
// cleanupProcess), on a read error, or when readerDone is closed (main loop
// exited, preventing a goroutine leak).
//
// The audio of an HLS source arrives in bursts, so its chunks are held until
// they are due; see pacer.
//
// The release closure captures the FULL-capacity slice, not the out[:total]
// sub-slice of whole frames sent downstream, so the pool always sees a
// correctly sized buffer on Put.
func (s *Stream) readStdout(stdout io.ReadCloser, readCh chan<- readResult, readerDone <-chan struct{}) {
	// A pipe read boundary is not a PCM frame boundary: stdout.Read returns
	// whatever bytes happen to be available, so a read routinely ends part-way
	// through a sample. Every downstream consumer reinterprets these bytes as
	// samples, and a partial one cannot be handled locally by any of them:
	// dropping the odd byte shifts every following byte by one, so each
	// subsequent sample decodes with its halves swapped and the audio becomes
	// broadband noise, while the resampler rejects the frame outright. So the
	// remainder is held here and prepended to the next read, and only whole
	// frames go downstream. carry and carryLen are local to this goroutine.
	frameBytes := pcmFrameBytes(&s.config)
	carry := make([]byte, frameBytes)
	carryLen := 0

	// The pipe is not read while the pacer waits, so FFmpeg blocks on it and
	// leaves the rest of the backlog at the source.
	paced := s.config.sourceType() == audiocore.SourceTypeHLS && s.config.SampleRate > 0
	var pace pacer

	for {
		var (
			out []byte
			ref *audiocore.FrameRef
		)
		if s.bufMgr != nil {
			// ffmpegBufferSize is a positive compile-time constant so
			// BytePoolFor returns non-nil. BytePool.Get guarantees
			// len(out) == ffmpegBufferSize (pool rejects mismatches on
			// Put and reallocates on Get). The release closure captures
			// the full-length slice so pool.Put receives a correctly
			// sized buffer regardless of how downstream reslices it.
			pool := s.bufMgr.BytePoolFor(ffmpegBufferSize)
			out = pool.Get()
			ref = audiocore.NewFrameRef(func() { pool.Put(out) })
		} else {
			out = make([]byte, ffmpegBufferSize)
		}

		// Read behind the carry so the joined bytes are already contiguous:
		// no second buffer and no copy of the payload itself.
		copy(out, carry[:carryLen])
		n, err := stdout.Read(out[carryLen:])
		total := carryLen + n
		carryLen = 0
		if rem := total % frameBytes; rem != 0 {
			if n > 0 {
				// Count only reads that actually delivered bytes. A read
				// returning nothing re-observes the remainder that the previous
				// read already carried, so counting it again would double-count
				// a single orphan at end of stream.
				s.partialFrameCarries.Add(1)
			}
			// Copy before re-slicing: out is recycled on the next iteration.
			carryLen = copy(carry, out[total-rem:total])
			total -= rem
		}

		if total > 0 {
			if paced {
				length := time.Duration(total/frameBytes) * time.Second / time.Duration(s.config.SampleRate)
				if !pace.wait(length, readerDone) {
					ref.Release()
					return
				}
			}
			// Shrink the slice to the whole frames actually available; the
			// underlying capacity is preserved and returned to the pool via
			// the ref closure (which captures the full-length slice).
			select {
			case readCh <- readResult{data: out[:total], ref: ref}:
			case <-readerDone:
				// Main loop exited before we could hand off: release the
				// producer's own reference so the pool slice is not leaked.
				ref.Release()
				return
			}
		} else {
			// Nothing whole to hand downstream, either because the read was
			// empty or because it only advanced part of a frame. Return the
			// buffer to the pool immediately; the bytes live on in carry.
			ref.Release()
		}
		if err != nil {
			select {
			case readCh <- readResult{err: err}:
			case <-readerDone:
			}
			return
		}
	}
}

// handleReadError processes an error returned by the reader goroutine.
// It distinguishes quick-exit scenarios from normal EOF/cancel and general errors.
func (s *Stream) handleReadError(readErr error, startTime time.Time) error {
	if time.Since(startTime) < processQuickExitTime {
		return s.handleQuickExitError(startTime)
	}

	if errors.Is(readErr, io.EOF) || errors.Is(readErr, context.Canceled) {
		// A data-less EOF while the context is still live means FFmpeg exited
		// without ever delivering audio (e.g. an RTSP connection timeout past the
		// quick-exit window). Surface it as an error so Run records the failure
		// and can engage the audio-only fallback (issues #3902/#3936); a normal
		// EOF (audio already seen) or a canceled context stays a clean stop.
		if errors.Is(readErr, io.EOF) && s.ctx.Err() == nil {
			s.bytesReceivedMu.RLock()
			totalBytes := s.totalBytesReceived
			s.bytesReceivedMu.RUnlock()
			if totalBytes == 0 {
				return errors.Newf("error reading from FFmpeg: stream ended without producing data").
					Category(errors.CategoryRTSP).
					Component("ffmpeg-stream").
					Context("operation", "process_audio").
					Context("url", s.config.safeURL()).
					Context("runtime_seconds", time.Since(startTime).Seconds()).
					Build()
			}
		}
		return nil
	}

	return errors.Newf("error reading from FFmpeg: %w", readErr).
		Category(errors.CategoryRTSP).
		Component("ffmpeg-stream").
		Context("operation", "process_audio").
		Context("url", s.config.safeURL()).
		Context("runtime_seconds", time.Since(startTime).Seconds()).
		Build()
}

// dispatchAudioData processes a chunk of audio data received from the reader
// goroutine: updates tracking state, resets failure counters if stable, and
// invokes the onFrame callback. The ref (optional) owns the pool reference
// for the underlying read buffer; the producer's own reference is released
// after onFrame returns, mirroring the malgo capture dispatch path. Router
// and drainers must retain per enqueue before onFrame returns if they need
// to keep the data alive beyond this call. Release is nil-safe.
func (s *Stream) dispatchAudioData(data []byte, ref *audiocore.FrameRef) {
	if len(data) == 0 {
		ref.Release()
		return
	}
	// Defer the producer's own Release so a panic inside s.onFrame does
	// not strand the pool slice. Release is nil-safe. Routes that need the
	// data beyond this call must already have retained via Dispatch.
	defer ref.Release()

	s.updateLastDataTime()

	// Record that audio has flowed at least once. This confirms the current
	// RTSP media-type request works for this camera, so the audio-only fallback
	// never engages on a later transient failure (issue #3902). This is a
	// set-once latch: the Load guard keeps the steady state a barrier-free read
	// rather than a locked store on every audio chunk.
	if !s.receivedAudio.Load() {
		s.receivedAudio.Store(true)
	}

	n := len(data)
	s.bytesReceivedMu.Lock()
	s.totalBytesReceived += int64(n)
	totalReceived := s.totalBytesReceived
	s.bytesReceivedMu.Unlock()

	s.dataRateCalc.AddSample(int64(n))

	s.conditionalFailureReset(totalReceived)

	// Invoke onFrame callback with a fully populated AudioFrame. The channel
	// count is the one FFmpeg was actually told to emit, not the configured one:
	// the left and right channel modes fold a multi-channel source to mono, so
	// reporting cfg.Channels would describe the payload wrongly. This is the
	// same derivation readStdout frames on.
	if s.onFrame != nil {
		s.onFrame(audiocore.AudioFrame{
			SourceID:   s.config.SourceID,
			SourceName: s.config.SourceName,
			Data:       data,
			SampleRate: s.config.SampleRate,
			BitDepth:   s.config.BitDepth,
			Channels:   effectiveOutputChannels(&s.config),
			Timestamp:  time.Now(),
			Ref:        ref,
		})
	}

	// Update metrics if available.
	if s.metrics != nil {
		s.metrics.RecordDataRate(s.config.SourceID, s.dataRateCalc.Rate())
	}
}

// opSilenceTimeout is the structured error operation context stamped on the
// silence-watchdog restart error built by handleSilenceTimeout. The run loop
// reads it back to classify a silence restart, so the classification does not
// depend on the human-readable (and dynamic) error message.
const opSilenceTimeout = "silence_timeout"

// isSilenceTimeoutError reports whether err (or any error it wraps) is the
// silence-watchdog restart error produced by handleSilenceTimeout, identified by
// its operation=silence_timeout context rather than a substring of its message.
// It walks the whole chain of EnhancedError values so classification still holds
// if the silence error is ever wrapped inside another EnhancedError with a
// different operation (a single errors.AsType would stop at the outer one).
func isSilenceTimeoutError(err error) bool {
	for err != nil {
		ee, ok := errors.AsType[*errors.EnhancedError](err)
		if !ok {
			return false
		}
		if op, _ := ee.GetContext()["operation"].(string); op == opSilenceTimeout {
			return true
		}
		err = ee.Unwrap()
	}
	return false
}

// handleSilenceTimeout checks if stream has stopped producing data and triggers restart.
func (s *Stream) handleSilenceTimeout(startTime time.Time) error {
	s.lastDataMu.RLock()
	lastData := s.lastDataTime
	s.lastDataMu.RUnlock()

	effectiveAge := func() time.Duration {
		if lastData.IsZero() {
			s.cmdMu.Lock()
			ps := s.processStartTime
			s.cmdMu.Unlock()
			if ps.IsZero() {
				return 0
			}
			return time.Since(ps)
		}
		return time.Since(lastData)
	}()

	timeout := s.config.effectiveSilenceTimeout()
	if effectiveAge > 0 && effectiveAge > timeout {
		lastDataDesc := formatLastDataDescription(lastData)

		getStreamLogger().Warn("no data received from stream source, triggering restart",
			logger.String("url", s.config.safeURL()),
			logger.Float64("timeout_seconds", timeout.Seconds()),
			logger.String("last_data", lastDataDesc),
			logger.Float64("effective_age_seconds", effectiveAge.Seconds()),
			logger.Float64("process_runtime_seconds", time.Since(startTime).Seconds()),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "silence_detected"))
		s.cleanupProcess()
		return errors.Newf("stream stopped producing data for %v seconds", timeout.Seconds()).
			Category(errors.CategoryRTSP).
			Component("ffmpeg-stream").
			Context("operation", opSilenceTimeout).
			Context("url", s.config.safeURL()).
			Context("timeout_seconds", timeout.Seconds()).
			Context("last_data", lastDataDesc).
			Build()
	}

	return nil
}

// handleEarlyErrorDetection checks stderr for early errors and takes appropriate action.
func (s *Stream) handleEarlyErrorDetection() error {
	errCtx := s.checkEarlyErrors()
	if errCtx == nil {
		return nil
	}

	s.recordErrorContext(errCtx)

	if errCtx.ShouldOpenCircuit() {
		getStreamLogger().Error("early error triggers circuit breaker",
			logger.String("url", s.config.safeURL()),
			logger.String("source_id", s.config.SourceID),
			logger.String("error_type", errCtx.ErrorType),
			logger.String("primary_message", errCtx.PrimaryMessage),
			logger.String("user_message", errCtx.UserFacingMsg),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "early_error_circuit_break"))

		s.circuitMu.Lock()
		s.consecutiveFailures = circuitBreakerThreshold
		s.circuitOpenTime = time.Now()
		s.circuitMu.Unlock()

		s.transitionState(StateCircuitOpen, fmt.Sprintf("early FFmpeg error: %s", errCtx.ErrorType))
		s.cleanupProcess()
		return errors.Newf("early FFmpeg error: %s", errCtx.PrimaryMessage).
			Category(errors.CategoryRTSP).
			Component("ffmpeg-stream").
			Context("operation", "early_error_detection").
			Context("url", s.config.safeURL()).
			Context("error_type", errCtx.ErrorType).
			Build()
	}

	if errCtx.ShouldRestart() {
		getStreamLogger().Warn("early error triggers restart",
			logger.String("url", s.config.safeURL()),
			logger.String("source_id", s.config.SourceID),
			logger.String("error_type", errCtx.ErrorType),
			logger.String("primary_message", errCtx.PrimaryMessage),
			logger.String("user_message", errCtx.UserFacingMsg),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "early_error_restart"))

		s.cleanupProcess()
		return errors.Newf("early FFmpeg error (transient): %s", errCtx.PrimaryMessage).
			Category(errors.CategoryRTSP).
			Component("ffmpeg-stream").
			Context("operation", "early_error_detection").
			Context("url", s.config.safeURL()).
			Context("error_type", errCtx.ErrorType).
			Build()
	}

	return nil
}

// handleQuickExitError processes quick exit scenarios.
func (s *Stream) handleQuickExitError(startTime time.Time) error {
	exitCode := -1
	processState := "unavailable"

	s.cmdMu.Lock()
	cmd := s.cmd
	if cmd != nil {
		s.exitInfoMu.Lock()
		s.exitWaitCalled = true
		s.exitInfoMu.Unlock()
	}
	s.cmdMu.Unlock()

	if cmd != nil {
		waitDone := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			if cmd.ProcessState != nil {
				s.exitInfoMu.Lock()
				s.exitExitCode = cmd.ProcessState.ExitCode()
				s.exitProcessState = cmd.ProcessState.String()
				s.exitInfoMu.Unlock()
			}
			close(waitDone)
		}()

		select {
		case <-waitDone:
			s.exitInfoMu.Lock()
			exitCode = s.exitExitCode
			processState = s.exitProcessState
			s.exitInfoMu.Unlock()
		case <-time.After(processQuickExitTime):
			// Primary timeout expired. Give stderr a brief drain window
			// so cmd.Wait() can finish flushing the pipe buffers.
			select {
			case <-waitDone:
				s.exitInfoMu.Lock()
				exitCode = s.exitExitCode
				processState = s.exitProcessState
				s.exitInfoMu.Unlock()
			case <-time.After(stderrDrainTimeout):
				// cmd.Wait() still pending; proceed with partial stderr.
			}
		}
	}

	s.stderrMu.RLock()
	stderrOutput := s.stderr.String()
	s.stderrMu.RUnlock()

	errCtx := ExtractErrorContext(stderrOutput)
	if errCtx != nil {
		s.recordErrorContext(errCtx)

		if errCtx.ShouldOpenCircuit() {
			s.circuitMu.Lock()
			s.consecutiveFailures = circuitBreakerThreshold
			s.circuitOpenTime = time.Now()
			s.circuitMu.Unlock()

			s.transitionState(StateCircuitOpen, fmt.Sprintf("early exit with error: %s", errCtx.ErrorType))
		}

		return errors.Newf("FFmpeg process failed to start properly: %s", errCtx.PrimaryMessage).
			Category(errors.CategoryRTSP).
			Component("ffmpeg-stream").
			Context("operation", "process_audio_quick_exit").
			Context("url", s.config.safeURL()).
			Context("transport", s.config.Transport).
			Context("exit_time_seconds", time.Since(startTime).Seconds()).
			Context("error_type", errCtx.ErrorType).
			Context("exit_code", exitCode).
			Context("process_state", processState).
			Build()
	}

	sanitizedOutput := privacy.SanitizeFFmpegError(stderrOutput)
	return errors.Newf("FFmpeg process failed to start properly: %s", sanitizedOutput).
		Category(errors.CategoryRTSP).
		Component("ffmpeg-stream").
		Context("operation", "process_audio").
		Context("url", s.config.safeURL()).
		Context("transport", s.config.Transport).
		Context("exit_time_seconds", time.Since(startTime).Seconds()).
		Context("error_detail", sanitizedOutput).
		Context("exit_code", exitCode).
		Context("process_state", processState).
		Build()
}

// logContextCause logs the context cancellation cause if available.
func (s *Stream) logContextCause(pid int) {
	s.cancelMu.RLock()
	ctx := s.ctx
	s.cancelMu.RUnlock()

	if ctx == nil {
		return
	}

	cause := context.Cause(ctx)
	if cause != nil && !errors.Is(cause, context.Canceled) {
		getStreamLogger().Debug("cleanup triggered by context cancellation",
			logger.String("url", s.config.safeURL()),
			logger.Int("pid", pid),
			logger.String("cause", cause.Error()),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "cleanup_process_cause"))
	}
}

// cleanupProcess cleans up the FFmpeg process.
func (s *Stream) cleanupProcess() {
	s.cmdMu.Lock()
	cmd := s.cmd
	stdout := s.stdout
	pid := 0
	if cmd != nil && cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	s.cmd = nil
	s.stdout = nil
	s.processStartTime = time.Time{}
	s.cmdMu.Unlock()

	if cmd == nil || cmd.Process == nil {
		return
	}

	s.logContextCause(pid)

	if stdout != nil {
		_ = stdout.Close()
	}

	if err := killProcessGroup(cmd); err != nil {
		if killErr := cmd.Process.Kill(); killErr != nil {
			getStreamLogger().Warn("failed to kill process directly",
				logger.String("url", s.config.safeURL()),
				logger.Int("pid", pid),
				logger.Error(killErr),
				logger.String("group_kill_error", err.Error()),
				logger.String("component", "ffmpeg-stream"),
				logger.String("operation", "cleanup_process_kill_direct"))
		}
	}

	s.exitInfoMu.Lock()
	alreadyWaited := s.exitWaitCalled
	s.exitInfoMu.Unlock()

	if !alreadyWaited {
		waitDone := make(chan error, 1)
		go func() {
			waitErr := cmd.Wait()
			select {
			case waitDone <- waitErr:
			default:
			}
		}()

		select {
		case err := <-waitDone:
			if err != nil && !strings.Contains(err.Error(), "signal: killed") && !strings.Contains(err.Error(), "signal: terminated") {
				getStreamLogger().Warn("FFmpeg process wait error",
					logger.String("url", s.config.safeURL()),
					logger.Error(err),
					logger.Int("pid", pid),
					logger.String("component", "ffmpeg-stream"),
					logger.String("operation", "process_wait"))
			}
		case <-time.After(processCleanupTimeout):
			getStreamLogger().Warn("FFmpeg process cleanup timeout - process will be reaped asynchronously",
				logger.String("url", s.config.safeURL()),
				logger.Int("pid", pid),
				logger.Float64("timeout_seconds", processCleanupTimeout.Seconds()),
				logger.String("component", "ffmpeg-stream"),
				logger.String("operation", "cleanup_process_timeout"))
		}
	}

	getStreamLogger().Info("FFmpeg process stopped",
		logger.String("url", s.config.safeURL()),
		logger.Int("pid", pid),
		logger.String("component", "ffmpeg-stream"),
		logger.String("operation", "cleanup_process"))

	s.exitInfoMu.Lock()
	s.exitWaitCalled = false
	s.exitExitCode = -1
	s.exitProcessState = ""
	s.exitInfoMu.Unlock()
}

// handleRestartBackoff handles exponential backoff for restarts.
func (s *Stream) handleRestartBackoff() {
	s.restartCountMu.Lock()
	s.restartCount++
	currentRestartCount := s.restartCount
	s.restartCountMu.Unlock()

	// Capped exponential backoff plus an escalating penalty once a stream has
	// failed enough times that it is probably broken, so it stops hammering the
	// source. backoffDuration and maxBackoff are immutable after construction,
	// so this needs no lock.
	baseBackoff := computeBaseBackoff(currentRestartCount, s.backoffDuration, s.maxBackoff)
	penalty := extremeFailurePenalty(currentRestartCount)
	backoff := baseBackoff + penalty

	// Jitter the full delay (including any extreme-failure penalty) to avoid a
	// thundering herd of reconnects.
	wait := applyBackoffJitter(backoff)

	s.transitionState(StateBackoff, fmt.Sprintf(
		"restart #%d: waiting %s (base: %s, penalty: %s, pre-jitter: %s)",
		currentRestartCount, formatDuration(wait), formatDuration(baseBackoff), formatDuration(penalty), formatDuration(backoff)))

	getStreamLogger().Info("waiting before restart attempt",
		logger.String("url", s.config.safeURL()),
		logger.Float64("wait_seconds", wait.Seconds()),
		logger.Float64("backoff_seconds", backoff.Seconds()),
		logger.Int("restart_count", currentRestartCount),
		logger.String("component", "ffmpeg-stream"),
		logger.String("operation", "restart_wait"))

	select {
	case <-time.After(wait):
		// Continue with restart.
	case <-s.ctx.Done():
		// Context cancelled.
	case <-s.stopChan:
		// Stop requested.
	}
}

// extremeFailurePenalty returns the escalating delay added on top of the capped
// exponential backoff once restartCount exceeds extremeFailureThreshold. It is
// zero at or below the threshold and grows by extremeFailureDelayStep per
// restart beyond it, capped at extremeFailureDelayCap. The step count is clamped
// before the multiplication so a pathologically large restartCount cannot
// overflow time.Duration.
func extremeFailurePenalty(restartCount int) time.Duration {
	if restartCount <= extremeFailureThreshold {
		return 0
	}
	steps := restartCount - extremeFailureThreshold
	if maxSteps := int(extremeFailureDelayCap / extremeFailureDelayStep); steps >= maxSteps {
		return extremeFailureDelayCap
	}
	return time.Duration(steps) * extremeFailureDelayStep
}

// Stop gracefully stops the FFmpeg stream.
// This method is idempotent - multiple calls are safe.
func (s *Stream) Stop() {
	s.stopOnce.Do(func() {
		s.transitionState(StateStopped, "Stop() called")

		s.stoppedMu.Lock()
		s.stopped = true
		s.stoppedMu.Unlock()

		close(s.stopChan)

		s.cancelMu.RLock()
		cancel := s.cancel
		s.cancelMu.RUnlock()

		if cancel != nil {
			cancel(fmt.Errorf("Stream: Stop() called for %s", s.config.safeURL()))
		}

		s.cleanupProcess()
	})
}

// Restart requests a stream restart.
// If manual is true, resets the restart count and consecutive failure counter
// (operator-initiated restart), preventing accumulated backoff from delaying
// the next attempt unnecessarily.
func (s *Stream) Restart(manual bool) {
	s.restartMu.Lock()
	if s.restartInProgress {
		s.restartMu.Unlock()
		return
	}
	s.restartInProgress = true
	s.restartMu.Unlock()

	restartType := "automatic"
	if manual {
		restartType = "manual"
	}
	s.transitionState(StateRestarting, fmt.Sprintf("%s restart requested", restartType))

	if manual {
		s.restartCountMu.Lock()
		s.restartCount = 0
		s.restartCountMu.Unlock()

		s.circuitMu.Lock()
		s.consecutiveFailures = 0
		s.circuitOpenTime = time.Time{}
		s.circuitMu.Unlock()
	}

	select {
	case s.restartChan <- struct{}{}:
		// Signal sent.
	default:
		s.restartMu.Lock()
		s.restartInProgress = false
		s.restartMu.Unlock()
	}
}

// IsRestarting checks if the stream is currently in the process of restarting.
func (s *Stream) IsRestarting() bool {
	state := s.GetProcessState()
	return state == StateRestarting ||
		state == StateBackoff ||
		state == StateCircuitOpen ||
		state == StateStarting
}

// GetProcessStartTime returns the start time of the current FFmpeg process.
func (s *Stream) GetProcessStartTime() time.Time {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	if s.cmd != nil && s.cmd.Process != nil && s.cmd.ProcessState == nil {
		return s.processStartTime
	}
	return time.Time{}
}

// GetHealth returns the current health status of the stream.
func (s *Stream) GetHealth() audiocore.StreamHealth {
	s.lastDataMu.RLock()
	lastData := s.lastDataTime
	s.lastDataMu.RUnlock()

	s.restartCountMu.Lock()
	restarts := s.restartCount
	s.restartCountMu.Unlock()

	s.bytesReceivedMu.RLock()
	totalBytes := s.totalBytesReceived
	s.bytesReceivedMu.RUnlock()

	dataRate := s.dataRateCalc.Rate()

	healthyDataThreshold := s.config.healthyThreshold()
	const maxHealthyDataThreshold = 30 * time.Minute
	if healthyDataThreshold <= 0 || healthyDataThreshold > maxHealthyDataThreshold {
		healthyDataThreshold = defaultHealthyDataThreshold
	}

	state := s.GetProcessState()

	var isHealthy, isReceivingData bool
	switch {
	case state != StateRunning:
		// Stream is not actively processing audio; always unhealthy.
		// Covers StateIdle, StateStarting, StateRestarting, StateBackoff,
		// StateCircuitOpen, and StateStopped.
		isHealthy = false
		isReceivingData = false
	case lastData.IsZero():
		// No data ever received: unhealthy regardless of grace period.
		// (Grace period only suppresses external alarms, not the health flag.)
		isHealthy = false
		isReceivingData = false
	default:
		isHealthy = time.Since(lastData) < healthyDataThreshold
		isReceivingData = time.Since(lastData) < defaultReceivingDataThreshold
	}

	// Update metrics if available.
	if s.metrics != nil {
		s.metrics.SetStreamHealth(s.config.SourceID, isHealthy)
	}

	allHistory := s.GetStateHistory()
	var recentHistory []ProcessStateTransition
	if len(allHistory) > maxStateHistoryExposed {
		recentHistory = allHistory[len(allHistory)-maxStateHistoryExposed:]
	} else {
		recentHistory = allHistory
	}
	// Map the FFmpeg process transitions onto the neutral health type, carrying
	// each process-state name in FromDetail/ToDetail so the legacy process_state
	// history stays byte-identical.
	stateHistory := make([]audiocore.StateTransition, 0, len(recentHistory))
	for _, t := range recentHistory {
		stateHistory = append(stateHistory, audiocore.StateTransition{
			From:       processStateToStreamState(t.From),
			To:         processStateToStreamState(t.To),
			FromDetail: t.From.String(),
			ToDetail:   t.To.String(),
			Timestamp:  t.Timestamp,
			Reason:     t.Reason,
		})
	}

	// StateEntered is the timestamp of the most recent transition into the
	// current state; it stays zero until the first transition is recorded.
	var stateEntered time.Time
	if n := len(allHistory); n > 0 {
		stateEntered = allHistory[n-1].Timestamp
	}

	allErrors := s.getErrorContexts()
	var recentErrors []*audiocore.StreamErrorContext
	if len(allErrors) > maxErrorHistoryExposed {
		recentErrors = allErrors[len(allErrors)-maxErrorHistoryExposed:]
	} else {
		recentErrors = allErrors
	}

	lastError := s.getLastErrorContext()

	return audiocore.StreamHealth{
		Engine:             audiocore.EngineFFmpeg,
		Transport:          s.config.Transport,
		State:              processStateToStreamState(state),
		StateDetail:        state.String(),
		StateEntered:       stateEntered,
		Recovery:           audiocore.RecoveryUnknown,
		IsHealthy:          isHealthy,
		LastDataReceived:   lastData,
		RestartCount:       restarts,
		TotalBytesReceived: totalBytes,
		BytesPerSecond:     dataRate,
		IsReceivingData:    isReceivingData,
		StateHistory:       stateHistory,
		LastErrorContext:   lastError,
		ErrorHistory:       recentErrors,
		SourceChannels:     s.config.SourceChannels,
	}
}

// processStateToStreamState maps an FFmpeg process state onto the neutral
// audiocore.StreamState. The FFmpeg process name is carried separately in
// StreamHealth.StateDetail (and in StateTransition detail fields) so the legacy
// process_state API strings remain byte-identical. FFmpeg never reports a
// terminal failure state, so StreamStateFailed is unmapped here.
func processStateToStreamState(state ProcessState) audiocore.StreamState {
	switch state {
	case StateIdle, StateStarting:
		return audiocore.StreamStateStarting
	case StateRunning:
		return audiocore.StreamStateConnected
	case StateRestarting, StateBackoff, StateCircuitOpen:
		return audiocore.StreamStateReconnecting
	case StateStopped:
		return audiocore.StreamStateStopped
	default:
		return audiocore.StreamStateStarting
	}
}

// updateLastDataTime updates the last data received timestamp.
func (s *Stream) updateLastDataTime() {
	s.lastDataMu.Lock()
	s.lastDataTime = time.Now()
	s.lastDataMu.Unlock()
}

// resetDataTracking resets all data tracking state for a new process.
// It also refreshes streamCreatedAt so that health checks and watchdog
// calculations reference the current process lifetime, not the original
// stream creation time.
func (s *Stream) resetDataTracking() {
	s.lastDataMu.Lock()
	s.lastDataTime = time.Time{}
	s.lastDataMu.Unlock()

	s.bytesReceivedMu.Lock()
	s.totalBytesReceived = 0
	s.bytesReceivedMu.Unlock()

	s.streamCreatedAtMu.Lock()
	s.streamCreatedAt = time.Now()
	s.streamCreatedAtMu.Unlock()
}

// logStreamHealth logs the current stream health status.
func (s *Stream) logStreamHealth() {
	health := s.GetHealth()

	s.bytesReceivedMu.RLock()
	totalBytes := s.totalBytesReceived
	s.bytesReceivedMu.RUnlock()

	dataRate := health.BytesPerSecond

	if health.IsReceivingData {
		getStreamLogger().Info("stream health check - receiving data",
			logger.String("url", s.config.safeURL()),
			logger.Bool("is_healthy", health.IsHealthy),
			logger.Bool("is_receiving_data", health.IsReceivingData),
			logger.Int64("total_bytes_received", totalBytes),
			logger.Int64("partial_frame_carries", s.partialFrameCarries.Load()),
			logger.Float64("bytes_per_second", dataRate),
			logger.Float64("last_data_ago_seconds", secondsSinceOrZero(health.LastDataReceived)),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "health_check"))
	} else {
		getStreamLogger().Warn("stream health check - no data received",
			logger.String("url", s.config.safeURL()),
			logger.Bool("is_healthy", health.IsHealthy),
			logger.Bool("is_receiving_data", health.IsReceivingData),
			logger.Int64("total_bytes_received", totalBytes),
			logger.Int64("partial_frame_carries", s.partialFrameCarries.Load()),
			logger.Float64("last_data_ago_seconds", secondsSinceOrZero(health.LastDataReceived)),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "health_check"))
	}
}

// circuitCooldownRemaining returns (remaining, true) if the circuit is open, or (0, false) otherwise.
// When the cooldown has expired it resets the failure counter and circuit open time so the next
// retry starts with a clean slate.
func (s *Stream) circuitCooldownRemaining() (time.Duration, bool) {
	s.circuitMu.Lock()
	defer s.circuitMu.Unlock()

	if s.circuitOpenTime.IsZero() {
		return 0, false
	}

	elapsed := time.Since(s.circuitOpenTime)
	if elapsed >= circuitBreakerCooldown {
		// Reset failure state so the retry begins with a clean backoff.
		s.consecutiveFailures = 0
		s.circuitOpenTime = time.Time{}
		return 0, false
	}

	return circuitBreakerCooldown - elapsed, true
}

// isCircuitOpen returns true if the circuit breaker is currently open.
func (s *Stream) isCircuitOpen() bool {
	s.circuitMu.Lock()
	defer s.circuitMu.Unlock()

	if !s.circuitOpenTime.IsZero() && time.Since(s.circuitOpenTime) < circuitBreakerCooldown {
		return true
	}

	if !s.circuitOpenTime.IsZero() && time.Since(s.circuitOpenTime) >= circuitBreakerCooldown {
		s.consecutiveFailures = 0
		s.circuitOpenTime = time.Time{}
		getStreamLogger().Info("circuit breaker closed after cooldown",
			logger.String("url", s.config.safeURL()),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "circuit_breaker_close"))
	}

	return false
}

// resetForSilenceTimeout undoes this iteration's failure bookkeeping for a
// silence-watchdog restart. A silent-but-connected source (a session opened but
// no audio flowed) is a recoverable condition, not a hard failure, so it must not
// accumulate restarts or leave the circuit breaker open. It clears restartCount,
// decrements the consecutive-failure count that recordFailure incremented for
// this event, and clears circuitOpenTime: recordFailure may have just opened the
// breaker (isCircuitOpen keys off circuitOpenTime, not the failure count), and
// leaving it set would suppress ingest for the whole cooldown after a merely
// silent restart. Before the silence classifier was fixed this path was dead, so
// this completes the reset it now performs.
func (s *Stream) resetForSilenceTimeout() {
	func() {
		s.restartCountMu.Lock()
		defer s.restartCountMu.Unlock()
		s.restartCount = 0
	}()
	s.circuitMu.Lock()
	defer s.circuitMu.Unlock()
	if s.consecutiveFailures > 0 {
		s.consecutiveFailures--
	}
	s.circuitOpenTime = time.Time{}
}

// recordFailure records a failure for the circuit breaker with runtime consideration.
// Graduated threshold system opens the circuit breaker earlier for rapid failures.
func (s *Stream) recordFailure(runtime time.Duration) {
	s.circuitMu.Lock()
	defer s.circuitMu.Unlock()

	s.consecutiveFailures++

	if runtime < 5*time.Second {
		s.processMetricsMu.Lock()
		s.shortLivedProcesses++
		s.processMetricsMu.Unlock()
	}

	if s.metrics != nil {
		s.metrics.IncStreamErrors(s.config.SourceID)
	}

	shouldOpenCircuit := false
	var reason string

	switch {
	case runtime < circuitBreakerImmediateRuntime && s.consecutiveFailures >= circuitBreakerImmediateThreshold:
		shouldOpenCircuit = true
		reason = "immediate connection failures"
	case runtime < circuitBreakerRapidRuntime && s.consecutiveFailures >= circuitBreakerRapidThreshold:
		shouldOpenCircuit = true
		reason = "rapid process failures"
	case runtime < circuitBreakerQuickRuntime && s.consecutiveFailures >= circuitBreakerQuickThreshold:
		shouldOpenCircuit = true
		reason = "quick process failures"
	case s.consecutiveFailures >= circuitBreakerThreshold:
		shouldOpenCircuit = true
		reason = "consecutive failure threshold"
	}

	if shouldOpenCircuit {
		currentFailures := s.consecutiveFailures
		s.circuitOpenTime = time.Now()
		s.circuitMu.Unlock()

		s.transitionState(StateCircuitOpen, fmt.Sprintf("circuit breaker opened: %s (failures: %d, runtime: %s)", reason, currentFailures, formatDuration(runtime)))

		s.circuitMu.Lock()

		getStreamLogger().Error("circuit breaker opened",
			logger.String("url", s.config.safeURL()),
			logger.Int("consecutive_failures", currentFailures),
			logger.String("runtime", formatDuration(runtime)),
			logger.String("reason", reason),
			logger.String("cooldown_period", formatDuration(circuitBreakerCooldown)),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "circuit_breaker_open"))

		// Report circuit breaker activation to Sentry for visibility into
		// streams that are entering a degraded state.
		_ = errors.Newf("stream circuit breaker activated: %s", reason).
			Component("ffmpeg-stream").
			Category(errors.CategoryRTSP).
			Context("operation", "circuit_breaker").
			Context("source_id", s.config.SourceID).
			Context("consecutive_failures", currentFailures).
			Context("runtime", formatDuration(runtime)).
			Build()
	}
}

// resetFailures resets the failure count.
func (s *Stream) resetFailures() {
	s.circuitMu.Lock()
	defer s.circuitMu.Unlock()

	if s.consecutiveFailures > 0 {
		getStreamLogger().Info("resetting failure count after successful run",
			logger.String("url", s.config.safeURL()),
			logger.Int("previous_failures", s.consecutiveFailures),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "reset_failures"))
		s.consecutiveFailures = 0
	}
}

// maybeEngageAudioOnlyFallback latches the stream into full-stream mode when an
// RTSP source repeatedly fails without ever delivering audio while audio-only
// was requested. Some cameras cannot SETUP the audio track in isolation, so the
// -allowed_media_types audio restriction (issue #3798) causes the handshake to
// fail and no audio to arrive (issue #3902). Dropping the restriction restores
// the pre-#3798 full-stream request; video is still discarded after decode via
// -vn. This is a one-way latch per Stream instance: reconfiguring the source
// creates a fresh Stream that retries audio-only.
//
// It uses its own failure counter rather than restartCount/consecutiveFailures
// because a silence-timeout failure (connect succeeds, no audio flows) resets
// those counters in Run, which would otherwise let a broken audio-only handshake
// retry forever without ever falling back.
//
// Returns true on the call that engages the fallback, so Run can skip that
// iteration's restart backoff and attempt the full stream immediately.
func (s *Stream) maybeEngageAudioOnlyFallback() bool {
	// Only RTSP carries the audio-only restriction; only act while it is still
	// requested and the camera has never delivered audio under it.
	if s.config.sourceType() != audiocore.SourceTypeRTSP {
		return false
	}
	// The reactive fallback only applies in auto mode. A stream forced to
	// audio-only must fail visibly instead of silently opening a video slot, and
	// full-stream never requested audio-only in the first place.
	if !mediaModeAllowsFallback(&s.config) {
		return false
	}
	if s.audioOnlyFallback.Load() || s.receivedAudio.Load() {
		return false
	}

	if s.audioOnlyFailures.Add(1) < audioOnlyFallbackThreshold {
		return false
	}

	s.audioOnlyFallback.Store(true)

	// Clear failure and circuit state accumulated during the audio-only attempts
	// so a later full-stream failure backs off from a clean slate instead of the
	// (now-resolved) audio-only failures' inflated count. The caller additionally
	// skips this iteration's restart backoff (see Run) so the first full-stream
	// attempt starts immediately rather than after a base backoff.
	s.restartCountMu.Lock()
	s.restartCount = 0
	s.restartCountMu.Unlock()

	s.circuitMu.Lock()
	s.consecutiveFailures = 0
	s.circuitOpenTime = time.Time{}
	s.circuitMu.Unlock()

	getStreamLogger().Warn("RTSP audio-only request failed repeatedly; falling back to full stream (audio decoded, video ignored)",
		logger.String("url", s.config.safeURL()),
		logger.String("source_id", s.config.SourceID),
		logger.Int("failures", int(s.audioOnlyFailures.Load())),
		logger.String("component", "ffmpeg-stream"),
		logger.String("operation", "audio_only_fallback"))

	return true
}

// conditionalFailureReset resets the circuit breaker failure counter and the
// restart-backoff counter only after the process has proven stable operation
// with substantial data reception.
func (s *Stream) conditionalFailureReset(totalBytesReceived int64) {
	s.cmdMu.Lock()
	processStartTime := s.processStartTime
	if processStartTime.IsZero() {
		s.cmdMu.Unlock()
		return
	}
	timeSinceStart := time.Since(processStartTime)
	s.cmdMu.Unlock()

	if timeSinceStart >= circuitBreakerMinStabilityTime && totalBytesReceived >= circuitBreakerMinStabilityBytes {
		s.circuitMu.Lock()
		if s.consecutiveFailures > 0 {
			previousFailures := s.consecutiveFailures
			s.consecutiveFailures = 0
			s.circuitMu.Unlock()

			getStreamLogger().Info("resetting failure count after successful stable operation",
				logger.String("url", s.config.safeURL()),
				logger.Float64("runtime_seconds", timeSinceStart.Seconds()),
				logger.Int64("total_bytes", totalBytesReceived),
				logger.Int("previous_failures", previousFailures),
				logger.String("component", "ffmpeg-stream"),
				logger.String("operation", "conditional_failure_reset"))
		} else {
			s.circuitMu.Unlock()
		}

		// Reset the restart count that drives the escalating restart backoff, under
		// the same stability gate as the circuit-breaker reset above. Without this,
		// a series of widely-spaced transient stalls keeps escalating the backoff
		// (5s, 10s, 20s, 40s, ...) even though each fault recovered cleanly in
		// between, which then keeps the source down long enough to trip the
		// liveness/silence watchdog (issue #4080). Storm protection is preserved:
		// a genuine reconnect storm never sustains the required stable window, so
		// its restart count keeps climbing.
		//
		// restartCountMu is acquired separately from circuitMu, never nested, to
		// match the sequential (non-nested) locking used elsewhere (Restart, the
		// silence-timeout reset, the audio-only fallback) and avoid any
		// lock-ordering hazard. It is reset independently of consecutiveFailures
		// because other paths can drive consecutiveFailures to zero while leaving
		// the restart count high: the circuit-breaker cooldown (isCircuitOpen /
		// circuitCooldownRemaining) zeroes consecutiveFailures without touching
		// restartCount, and a normal process exit calls resetFailures (zeroing
		// consecutiveFailures) and then still runs handleRestartBackoff (which
		// increments restartCount).
		s.restartCountMu.Lock()
		if s.restartCount > 0 {
			previousRestarts := s.restartCount
			s.restartCount = 0
			s.restartCountMu.Unlock()

			getStreamLogger().Info("resetting restart count after successful stable operation",
				logger.String("url", s.config.safeURL()),
				logger.Float64("runtime_seconds", timeSinceStart.Seconds()),
				logger.Int64("total_bytes", totalBytesReceived),
				logger.Int("previous_restarts", previousRestarts),
				logger.String("component", "ffmpeg-stream"),
				logger.String("operation", "conditional_failure_reset"))
		} else {
			s.restartCountMu.Unlock()
		}
	}
}

// detectUserTimeout scans FFmpeg parameters for an existing timeout setting.
// Detects -timeout (and legacy -stimeout) so user-provided values are honoured
// regardless of which flag the user specified. A dangling flag with no
// following value is reported as found with an empty value so callers can
// strip it and fall back to the default.
func detectUserTimeout(params []string) (found bool, value string) {
	for i, param := range params {
		if param == ffmpegTimeoutParam || param == ffmpegRTSPTimeoutParam || param == ffmpegLegacyRTSPTimeoutParam {
			if i+1 < len(params) {
				return true, params[i+1]
			}
			return true, ""
		}
	}
	return false, ""
}

// recordErrorContext stores an error context in the history buffer.
func (s *Stream) recordErrorContext(ctx *audiocore.StreamErrorContext) {
	if ctx == nil {
		return
	}

	s.errorContextsMu.Lock()
	defer s.errorContextsMu.Unlock()

	s.errorContexts = append(s.errorContexts, ctx)
	if len(s.errorContexts) > s.maxErrorHistory {
		s.errorContexts = s.errorContexts[1:]
	}

	targetHost := ctx.TargetHost
	if strings.Contains(targetHost, "@") {
		if idx := strings.LastIndex(targetHost, "@"); idx != -1 {
			targetHost = targetHost[idx+1:]
		}
	}

	log := getStreamLogger()
	log.Error("FFmpeg error detected",
		logger.String("url", s.config.safeURL()),
		logger.String("source_id", s.config.SourceID),
		logger.String("error_type", ctx.ErrorType),
		logger.String("primary_message", ctx.PrimaryMessage),
		logger.String("user_message", ctx.UserFacingMsg),
		logger.String("target_host", targetHost),
		logger.Int("target_port", ctx.TargetPort),
		logger.Bool("should_open_circuit", ctx.ShouldOpenCircuit()),
		logger.Bool("should_restart", ctx.ShouldRestart()),
		logger.String("component", "ffmpeg-stream"),
		logger.String("operation", "error_detection"))

	// Log troubleshooting steps at Info so operators see them without debug mode.
	// Raw FFmpeg output is logged at Debug to avoid noise in production.
	if len(ctx.TroubleShooting) > 0 {
		log.Info("FFmpeg troubleshooting steps",
			logger.String("url", s.config.safeURL()),
			logger.String("source_id", s.config.SourceID),
			logger.String("error_type", ctx.ErrorType),
			logger.String("target_host", targetHost),
			logger.Int("target_port", ctx.TargetPort),
			logger.String("steps", strings.Join(ctx.TroubleShooting, "; ")),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "error_troubleshooting"))
	}
	if ctx.RawProducerOutput != "" {
		log.Debug("FFmpeg raw error output",
			logger.String("source_id", s.config.SourceID),
			logger.String("error_type", ctx.ErrorType),
			logger.String("target_host", targetHost),
			logger.Int("target_port", ctx.TargetPort),
			logger.String("ffmpeg_output", ctx.RawProducerOutput),
			logger.String("component", "ffmpeg-stream"),
			logger.String("operation", "error_raw_output"))
	}
}

// getErrorContexts returns a copy of the error history.
func (s *Stream) getErrorContexts() []*audiocore.StreamErrorContext {
	s.errorContextsMu.RLock()
	defer s.errorContextsMu.RUnlock()

	result := make([]*audiocore.StreamErrorContext, len(s.errorContexts))
	copy(result, s.errorContexts)
	return result
}

// getLastErrorContext returns the most recent error context, or nil if no errors.
func (s *Stream) getLastErrorContext() *audiocore.StreamErrorContext {
	s.errorContextsMu.RLock()
	defer s.errorContextsMu.RUnlock()

	if len(s.errorContexts) == 0 {
		return nil
	}
	return s.errorContexts[len(s.errorContexts)-1]
}

// checkEarlyErrors checks FFmpeg stderr for errors during the early detection window.
func (s *Stream) checkEarlyErrors() *audiocore.StreamErrorContext {
	s.stderrMu.RLock()
	stderrOutput := s.stderr.String()
	s.stderrMu.RUnlock()

	return ExtractErrorContext(stderrOutput)
}

// stderrTailForLog returns a sanitized, trailing snippet of this process's
// captured FFmpeg stderr for a log field, or "" if nothing was captured. The
// process-ended paths use it to surface why FFmpeg stopped without requiring a
// live debugger, since the capture is otherwise only inspected during the early
// detection and quick-exit windows. It is called after cleanupProcess has run
// cmd.Wait, so the os/exec stderr copy is fully flushed and the capture is
// complete; the read is also guarded by stderrMu.
func (s *Stream) stderrTailForLog() string {
	s.stderrMu.RLock()
	full := s.stderr.String()
	s.stderrMu.RUnlock()

	// Sanitize the whole capture BEFORE trimming to the tail. Truncating first
	// could cut a credential-bearing stream URL at the tail boundary and leave a
	// fragment the URL sanitizer can no longer recognize, leaking the credential
	// into the log. stderrLogTail returns "" for empty or whitespace-only input.
	return stderrLogTail(privacy.SanitizeFFmpegError(full), stderrLogTailMaxBytes)
}

// logStderrTailOnExit logs the tail of this process's captured FFmpeg stderr, if
// any, with the process-ended context. abnormal true logs at WARN (the process
// failed); abnormal false logs at DEBUG (a normal exit rarely carries useful
// stderr at loglevel error, so keep steady-state logs quiet). Nothing is logged
// when no stderr was captured.
func (s *Stream) logStderrTailOnExit(abnormal bool) {
	tail := s.stderrTailForLog()
	if tail == "" {
		return
	}
	fields := []logger.Field{
		logger.String("url", s.config.safeURL()),
		logger.String("stderr_tail", tail),
		logger.String("component", "ffmpeg-stream"),
		logger.String("operation", "process_ended_stderr"),
	}
	if abnormal {
		getStreamLogger().Warn("FFmpeg stderr on exit", fields...)
		return
	}
	getStreamLogger().Debug("FFmpeg stderr on exit", fields...)
}
