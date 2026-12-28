// source.go - Audio source type definitions for the audiocore package.
package audiocore

import (
	"strings"
	"time"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
)

// SourceType represents the transport protocol or device class of an audio source.
type SourceType string

const (
	// SourceTypeRTSP identifies RTSP/RTSPS network streams.
	SourceTypeRTSP SourceType = "rtsp"

	// SourceTypeHTTP identifies HTTP/HTTPS audio streams.
	SourceTypeHTTP SourceType = "http"

	// SourceTypeHLS identifies HLS (m3u8) streams.
	SourceTypeHLS SourceType = "hls"

	// SourceTypeRTMP identifies RTMP/RTMPS streams.
	SourceTypeRTMP SourceType = "rtmp"

	// SourceTypeUDP identifies UDP/RTP streams.
	SourceTypeUDP SourceType = "udp"

	// SourceTypeAudioCard identifies local audio capture devices.
	SourceTypeAudioCard SourceType = "audio_card"

	// SourceTypeFile identifies audio files read from disk.
	SourceTypeFile SourceType = "file"

	// SourceTypeUnknown is used when the source type has not yet been determined.
	SourceTypeUnknown SourceType = "unknown"
)

// String returns the string representation of the source type.
func (st SourceType) String() string {
	return string(st)
}

// Or returns st, or current if st is empty or unknown. A source config without a
// type means that a running source keeps the one it has.
func (st SourceType) Or(current SourceType) SourceType {
	if st == "" || st == SourceTypeUnknown {
		return current
	}
	return st
}

// SourceState represents the operational state of an audio source.
type SourceState int

const (
	// SourceInactive means the source exists but is not currently capturing.
	SourceInactive SourceState = iota

	// SourceStarting means capture is being opened.
	SourceStarting

	// SourceRunning means capture has been started. For network streams the
	// connection itself is established asynchronously, and its health is
	// reported by the stream manager (StreamHealth), not by this state.
	SourceRunning

	// SourceError means the source has encountered an unrecoverable error.
	SourceError

	// SourceStopped means the source was deliberately stopped.
	SourceStopped
)

// String returns a human-readable label for the source state.
func (ss SourceState) String() string {
	switch ss {
	case SourceInactive:
		return "inactive"
	case SourceStarting:
		return "starting"
	case SourceRunning:
		return "running"
	case SourceError:
		return "error"
	case SourceStopped:
		return "stopped"
	default:
		return "unknown"
	}
}

// AudioSource represents a registered audio source with its metadata and runtime state.
// The connectionString field is intentionally private to prevent accidental logging or
// serialisation of sensitive credentials.
type AudioSource struct {
	// ID is the unique identifier for this source (e.g., "rtsp_001", "cam_backyard").
	ID string `json:"id"`

	// DisplayName is a user-friendly label shown in the UI and stored with detections.
	DisplayName string `json:"displayName"`

	// Type identifies the transport protocol or device class.
	Type SourceType `json:"type"`

	// connectionString holds the raw URL or device path, never logged or serialised.
	connectionString string

	// SafeString is a sanitised version of the connection string safe for logging
	// (e.g., credentials replaced with "***").
	SafeString string `json:"safeString"`

	// SampleRate is the desired output sample rate in Hz (e.g., 48000).
	SampleRate int `json:"sampleRate"`

	// SourceSampleRate is the actual sample rate of the remote source,
	// discovered by probing. Zero means unknown.
	SourceSampleRate int `json:"sourceSampleRate,omitempty"`

	// SourceSampleRateEstimated marks SourceSampleRate as a fallback estimate
	// carried over from a previous probe rather than a fresh one. It persists here
	// so a stop/resume round-trip (e.g. quiet hours) that rebuilds the stream from
	// the registry keeps forcing output resampling instead of trusting a possibly
	// stale rate (#4350). Not serialised: it is an internal resampling hint, not
	// part of the source's API/SSE representation.
	SourceSampleRateEstimated bool `json:"-"`

	// BitDepth is the capture bit depth (e.g., 16).
	BitDepth int `json:"bitDepth"`

	// Channels is the number of capture channels (e.g., 1 for mono).
	Channels int `json:"channels"`

	// SourceChannels is the actual channel count of the remote source,
	// discovered by probing. Zero means unknown (probe failed or mono assumed).
	SourceChannels int `json:"sourceChannels,omitempty"`

	// ChannelMode controls how multi-channel audio is handled.
	// Values: "downmix" (default), "left", "right".
	ChannelMode string `json:"channelMode,omitempty"`

	// MediaMode controls which RTSP media is requested from the camera.
	// Values: "auto", "audio-only", "full-stream" (empty = full-stream).
	MediaMode string `json:"mediaMode,omitempty"`

	// Transport is the per-stream RTSP transport protocol ("tcp" or "udp").
	// Empty means fall back to the engine-wide default. Only applied to RTSP/RTMP sources.
	Transport string `json:"transport,omitempty"`

	// Gain is the configured input gain in dB. 0 means no adjustment.
	Gain float64 `json:"gain"`

	// State is the current operational state of the source.
	State SourceState `json:"state"`

	// RegisteredAt is the time this source was first registered.
	RegisteredAt time.Time `json:"registeredAt"`

	// LastSeen is the time the most recent audio frame was received from this source.
	LastSeen time.Time `json:"lastSeen"`

	// IsActive reports whether the source is currently producing frames.
	IsActive bool `json:"isActive"`

	// TotalBytes is the cumulative count of PCM bytes received from this source.
	TotalBytes int64 `json:"totalBytes"`

	// ErrorCount is the cumulative number of errors encountered by this source.
	ErrorCount int `json:"errorCount"`
}

// GetConnectionString returns the raw connection string (e.g., for passing to FFmpeg).
// Returns an error if the connection string has not been set.
func (s *AudioSource) GetConnectionString() (string, error) {
	if s.connectionString == "" {
		return "", errors.Newf("connection string is empty for source %s (ID: %s)", s.DisplayName, s.ID).
			Component("audiocore").
			Category(errors.CategoryValidation).
			Context("operation", "get_connection_string").
			Context("source_id", s.ID).
			Context("display_name", s.DisplayName).
			Context("source_type", s.Type).
			Build()
	}
	return s.connectionString, nil
}

// SetConnectionString stores the raw connection string for this source.
func (s *AudioSource) SetConnectionString(cs string) {
	s.connectionString = cs
}

// String implements fmt.Stringer and returns the sanitised connection string,
// ensuring that credentials are never inadvertently written to logs.
func (s *AudioSource) String() string {
	return s.SafeString
}

// EffectiveSampleRate returns the rate in Hz at which the source delivers
// frames to the router: its registered SampleRate when positive, else the
// default capture rate. It is safe to call on a nil source, so a failed
// registry lookup falls back to the default rate.
func (s *AudioSource) EffectiveSampleRate() int {
	if s == nil {
		return conf.SampleRate
	}
	return conf.EffectiveSampleRate(s.SampleRate)
}

// StreamTypeToSourceType converts a stream type string (e.g., "rtsp", "http")
// to the corresponding SourceType constant.
func StreamTypeToSourceType(streamType string) SourceType {
	switch strings.ToLower(streamType) {
	case "rtsp":
		return SourceTypeRTSP
	case "http":
		return SourceTypeHTTP
	case "hls":
		return SourceTypeHLS
	case "rtmp":
		return SourceTypeRTMP
	case "udp":
		return SourceTypeUDP
	default:
		return SourceTypeUnknown
	}
}

// StreamSourceType reports the SourceType for a connection string and whether
// it is a network stream type (RTSP/RTSPS, RTMP/RTMPS, UDP/RTP, HLS, HTTP/HTTPS).
// ok is false for local audio cards, files, and unknown connection strings.
func StreamSourceType(conn string) (SourceType, bool) {
	st := detectSourceType(conn)
	switch st {
	case SourceTypeRTSP, SourceTypeHTTP, SourceTypeHLS, SourceTypeRTMP, SourceTypeUDP:
		return st, true
	default:
		return st, false
	}
}

// SourceConfig carries the parameters required to register a new audio source.
type SourceConfig struct {
	// ID is the unique identifier for the source.
	ID string

	// DisplayName is a user-friendly label.
	DisplayName string

	// Type identifies the transport protocol or device class.
	Type SourceType

	// ConnectionString is the raw URL or device path (treated as sensitive).
	ConnectionString string

	// SampleRate is the desired output sample rate in Hz (what the pipeline expects).
	SampleRate int

	// SourceSampleRate is the actual sample rate of the remote source, discovered
	// by probing. Zero means unknown (probe failed or not probed).
	SourceSampleRate int

	// SourceSampleRateEstimated marks SourceSampleRate as a fallback estimate
	// carried over from a previous probe rather than a fresh probe result (the
	// current probe failed). When true, output resampling must be forced so the
	// pipeline receives exactly SampleRate even if the live source rate has
	// since changed and no longer matches the estimate (#4350). Ignored by the
	// native ingest path, which resamples from the true decoded rate.
	SourceSampleRateEstimated bool

	// BitDepth is the desired capture bit depth (e.g., 16).
	BitDepth int

	// Channels is the desired number of capture channels.
	Channels int

	// SourceChannels is the actual channel count of the remote source,
	// discovered by probing. Zero means unknown (probe failed or mono assumed).
	SourceChannels int

	// ChannelMode controls how multi-channel audio is handled.
	// Values: "downmix" (default), "left", "right".
	ChannelMode string

	// MediaMode controls which RTSP media is requested from the camera.
	// Values: "auto", "audio-only", "full-stream" (empty = full-stream).
	MediaMode string

	// Transport is the per-stream RTSP transport protocol ("tcp" or "udp").
	// Empty means fall back to the engine-wide default. Only applied to
	// RTSP/RTMP sources; ignored for local audio cards and HTTP sources.
	Transport string

	// Gain is the input gain adjustment in dB. 0 means no adjustment.
	// Positive values amplify, negative values attenuate.
	Gain float64
}
