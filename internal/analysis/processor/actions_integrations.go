// processor/actions_integrations.go
// This file contains external service integration action implementations.

package processor

import (
	"context"
	"encoding/json"
	"time"

	"github.com/tphakala/birdnet-go/internal/alerting"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/events"
	"github.com/tphakala/birdnet-go/internal/imageprovider"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/mqtt"
	"github.com/tphakala/birdnet-go/internal/notification"
	"github.com/tphakala/birdnet-go/internal/privacy"
	"github.com/tphakala/birdnet-go/internal/wallclock"
)

// NoteWithBirdImage wraps a Note with bird image data for MQTT publishing.
// The SourceID field is the audio source ID of the detection. HA discovery
// sensors no longer filter on it; they read the per-source topic keyed by the
// same ID.
//
// IMPORTANT: JSON field names are part of the public MQTT API contract.
// Changing them breaks existing Home Assistant and other MQTT integrations.
// See: https://github.com/tphakala/birdnet-go/discussions/1759
type NoteWithBirdImage struct {
	datastore.Note

	// Suppress redundant fields from embedded Note that duplicate explicit fields below.
	// Note.ID duplicates DetectionID (both carry the database primary key).
	// Note.Source duplicates SourceID (both carry the audio source identifier).
	// These nil-pointer shadows with omitempty prevent the embedded fields from
	// leaking into the JSON payload (GitHub #109).
	ID     *struct{} `json:"ID,omitempty"`     // Suppressed: use detectionId instead
	Source *struct{} `json:"Source,omitempty"` // Suppressed: use sourceId instead

	DetectionID uint                    `json:"detectionId"`          // Database ID for URL construction (e.g., /api/v2/audio/{id})
	SourceID    string                  `json:"sourceId"`             // Audio source ID of the detection; HA discovery sensors read the per-source topic keyed by it
	SourceName  string                  `json:"sourceName,omitempty"` // Display name for stable source mapping (#2799)
	BirdImage   imageprovider.BirdImage `json:"BirdImage"`            // PascalCase for backward compatibility - DO NOT CHANGE
	// SpeciesFirstDetectedAt is the species' earliest previous detection
	// (all-time, excluding the current detection). Null when this is the
	// species' first-ever detection, or when the lookup fails or no datastore
	// is wired. No omitempty: the key is always present.
	SpeciesFirstDetectedAt *time.Time `json:"speciesFirstDetectedAt"`
	// SpeciesLastDetectedAt is the species' most-recent previous detection
	// (all-time, excluding the current detection). Null when this is the
	// species' first-ever detection, or when the lookup fails or no datastore
	// is wired. No omitempty: the key is always present.
	SpeciesLastDetectedAt *time.Time `json:"speciesLastDetectedAt"`
}

// Execute sends the note to the BirdWeather API.
// The settings snapshot and the BirdWeather client are resolved once per
// attempt, so a queued retry follows settings changes and client reconfiguration.
func (a *BirdWeatherAction) Execute(_ context.Context, data any) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	// Check event frequency (supports scientific name lookup)
	// Decided once per detection so queue retries are neither suppressed nor re-stamped.
	if !a.rateLimit.allow(func() bool {
		return a.EventTracker.TrackEventWithNames(a.Result.Species.CommonName, a.Result.Species.ScientificName, BirdWeatherSubmit)
	}) {
		return nil
	}

	// One settings snapshot for the whole attempt, so a reload mid-attempt cannot
	// mix values from two versions.
	s := a.attemptSettings()

	// Early check if BirdWeather is still enabled in the settings of this attempt
	if !s.Realtime.Birdweather.Enabled {
		return nil // Silently exit if BirdWeather was disabled after this action was created
	}

	// Add threshold check here
	if a.Result.Confidence < float64(s.Realtime.Birdweather.Threshold) {
		if s.Debug {
			// Add structured logging
			GetLogger().Debug("Skipping BirdWeather upload due to low confidence",
				logger.String("component", "analysis.processor.actions"),
				logger.String("detection_id", a.CorrelationID),
				logger.String("species", a.Result.Species.CommonName),
				logger.Float64("confidence", a.Result.Confidence),
				logger.Float64("threshold", float64(s.Realtime.Birdweather.Threshold)),
				logger.String("operation", "birdweather_threshold_check"))
		}
		return nil
	}

	// The client in effect for this attempt; nil while BirdWeather is being
	// reconfigured or after it was removed.
	client := a.attemptClient()
	if client == nil {
		// A nil client means BirdWeather was removed, failed to initialize, or is
		// between disconnect and reconnect during a reconfigure. The error is returned
		// so the job queue retries it under RetryConfig and a later attempt finds the new client.
		return errors.Newf("BirdWeather client is not initialized").
			Component("analysis.processor").
			Category(errors.CategoryIntegration).
			Context("operation", "birdweather_upload").
			Context("integration", "birdweather").
			Context("retryable", false). // Informational only; nothing reads this key, and the job queue retries under RetryConfig
			Context("config_section", "realtime.birdweather").
			Build()
	}

	// The rate of the window is unknown only when the model is not in the registry.
	// No retry can supply it, and a guessed rate would mislabel the audio, so the
	// upload is skipped for good.
	if a.soundscape.SampleRate <= 0 {
		GetLogger().Warn("BirdWeather upload skipped: sample rate of the analysis window is unknown",
			logger.String("component", "analysis.processor.actions"),
			logger.String("detection_id", a.CorrelationID),
			logger.String("species", a.Result.Species.CommonName),
			logger.String("operation", "birdweather_unknown_sample_rate"))
		return nil
	}

	// Convert Result to Note for BirdWeather API (backward compatible)
	note := datastore.NoteFromResult(&a.Result)

	// Try to publish with appropriate error handling
	if err := client.Publish(&note, a.Result.Timestamp, a.soundscape); err != nil {
		// Check if this is a CategoryNotFound error (e.g., species not recognized by Birdweather)
		// These are expected for non-bird species and should not be logged at error level
		if errors.IsNotFound(err) {
			// Log at debug level for expected validation failures (unknown species)
			GetLogger().Debug("BirdWeather upload skipped: species not recognized",
				logger.String("component", "analysis.processor.actions"),
				logger.String("detection_id", a.CorrelationID),
				logger.String("species", a.Result.Species.CommonName),
				logger.String("scientific_name", a.Result.Species.ScientificName),
				logger.String("operation", "birdweather_upload"))
			// Return nil - this is not an error condition worth retrying
			return nil
		}

		// Circuit breaker open/half-open: the BirdWeather client's breaker
		// has short-circuited this upload because the upstream service is
		// currently flapping. This is an operational throttle state, not a
		// code bug. Return the sentinel unchanged so the job queue still
		// retries (any non-nil error triggers retry with backoff) while
		// shouldReportToSentry suppresses it via the notification-component
		// filter; wrapping here would hide the sentinel from that filter.
		if errors.Is(err, notification.ErrCircuitBreakerOpen) || errors.Is(err, notification.ErrTooManyRequests) {
			GetLogger().Debug("BirdWeather upload short-circuited: circuit breaker open",
				logger.String("component", "analysis.processor.actions"),
				logger.String("detection_id", a.CorrelationID),
				logger.String("species", a.Result.Species.CommonName),
				logger.String("scientific_name", a.Result.Species.ScientificName),
				logger.String("operation", "birdweather_upload_breaker_open"))
			return err
		}

		// Transient network errors (DNS, timeout, connection issues) are expected
		// external failures. Log at warn level and return a retryable error without
		// generating Sentry noise. The job queue handles retry with backoff.
		if errors.IsTransientNetworkError(err) {
			sanitizedErr := privacy.WrapError(err)
			GetLogger().Warn("BirdWeather upload failed due to transient network issue",
				logger.String("component", "analysis.processor.actions"),
				logger.String("detection_id", a.CorrelationID),
				logger.Error(sanitizedErr),
				logger.String("species", a.Result.Species.CommonName),
				logger.String("scientific_name", a.Result.Species.ScientificName),
				logger.Float64("confidence", a.Result.Confidence),
				logger.Bool("retry_enabled", a.RetryConfig.Enabled),
				logger.String("operation", "birdweather_upload_transient"))
			// Return error to trigger retry, but use CategoryNetwork so the telemetry connectivity filter drops transport failures
			return errors.New(err).
				Component("analysis.processor").
				Category(errors.CategoryNetwork).
				Context("operation", "birdweather_upload").
				Context("species", a.Result.Species.CommonName).
				Context("confidence", a.Result.Confidence).
				Context("integration", "birdweather").
				Context("retryable", true).
				Build()
		}

		// Sanitize error before logging (only for actual errors, not expected conditions)
		sanitizedErr := privacy.WrapError(err)

		// Add structured logging for actual errors (non-transient failures)
		GetLogger().Error("Failed to upload to BirdWeather",
			logger.String("component", "analysis.processor.actions"),
			logger.String("detection_id", a.CorrelationID),
			logger.Error(sanitizedErr),
			logger.String("species", a.Result.Species.CommonName),
			logger.String("scientific_name", a.Result.Species.ScientificName),
			logger.Float64("confidence", a.Result.Confidence),
			logger.String("clip_name", a.Result.ClipName),
			logger.Bool("retry_enabled", a.RetryConfig.Enabled),
			logger.String("operation", "birdweather_upload"))
		// BirdWeather failures are handled by the alerting rule engine
		// (integration.birdweather_failed), so no explicit notification here.
		// Non-transient API errors may succeed on retry:
		// - API rate limiting
		// - Server-side temporary failures
		// The job queue will handle exponential backoff for these retryable errors
		return errors.New(err).
			Component("analysis.processor").
			Category(errors.CategoryIntegration).
			Context("operation", "birdweather_upload").
			Context("species", a.Result.Species.CommonName).
			Context("confidence", a.Result.Confidence).
			Context("clip_name", a.Result.ClipName).
			Context("integration", "birdweather").
			Context("retryable", true). // API errors are typically retryable
			Build()
	}

	if s.Debug {
		GetLogger().Debug("Successfully uploaded to BirdWeather",
			logger.String("component", "analysis.processor.actions"),
			logger.String("detection_id", a.CorrelationID),
			logger.String("species", a.Result.Species.CommonName),
			logger.String("scientific_name", a.Result.Species.ScientificName),
			logger.Float64("confidence", a.Result.Confidence),
			logger.String("clip_name", a.Result.ClipName),
			logger.String("operation", "birdweather_upload_success"))
	}
	return nil
}

// Execute sends the note to the MQTT broker.
// The job queue runs this action as its own job and retries it under
// realtime.mqtt.retrysettings when it returns an error.
// Transient connection errors (EOF, not connected) are logged as warnings and
// are not returned, so they are not retried: the detection is already saved to
// the database. This eliminates the TOCTOU race at Layer 2 (GitHub #2397).
// The settings snapshot and the MQTT client are resolved once per attempt, so a
// queued retry follows settings changes and client reconfiguration.
func (a *MqttAction) Execute(ctx context.Context, data any) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	// NOTE: We intentionally do NOT pre-check IsConnected() here.
	// The check-then-use pattern is the core of the TOCTOU race (GitHub #2397).
	// Instead, we attempt the publish directly and handle errors gracefully.
	// The Publish() method returns a clear error if the client is disconnected.

	// Check event frequency (supports scientific name lookup). Decided once per
	// detection: queue retries of this action reuse the first verdict. Inside the
	// database composite the database step has already decided.
	if !a.gatedByDatabase && !a.rateLimit.allow(func() bool {
		return a.EventTracker.TrackEventWithNames(a.Result.Species.CommonName, a.Result.Species.ScientificName, MQTTPublish)
	}) {
		return nil
	}

	// One settings snapshot for the whole attempt, so a reload mid-attempt cannot
	// mix values from two versions.
	s := a.attemptSettings()

	// Early check if MQTT is still enabled in the settings of this attempt.
	// Disabling MQTT in the UI takes effect immediately, even for actions
	// already queued.
	if !s.Realtime.MQTT.Enabled {
		return nil
	}

	// Validate MQTT settings
	if s.Realtime.MQTT.Topic == "" {
		return errors.Newf("MQTT topic is not specified").
			Component("analysis.processor").
			Category(errors.CategoryConfiguration).
			Context("operation", "mqtt_publish").
			Context("integration", "mqtt").
			Context("retryable", false). // Informational only; nothing reads this key, and the job queue retries under RetryConfig
			Context("config_section", "realtime.mqtt.topic").
			Build()
	}

	// The client in effect for this attempt. It is nil while MQTT is being
	// reconfigured or after it was disabled; treat that like a transient
	// connection issue: the detection is saved, so no retry.
	client := a.attemptClient()
	if client == nil {
		GetLogger().Warn("MQTT publish skipped: no MQTT client (detection saved to database)",
			logger.String("component", "analysis.processor.actions"),
			logger.String("detection_id", a.CorrelationID),
			logger.String("species", a.Result.Species.CommonName),
			logger.String("topic", s.Realtime.MQTT.Topic),
			logger.String("operation", "mqtt_publish_no_client"))
		return nil
	}

	// Get bird image of detected bird using the shared helper
	birdImage := getBirdImageFromCache(a.DetectionCtx, a.BirdImageCache, a.Result.Species.ScientificName, a.Result.Species.CommonName, a.CorrelationID)
	// The URL stays the provider's upstream address. An MQTT subscriber is not a
	// browser with an origin to resolve against, and the usual consumer (Home
	// Assistant, a dashboard, an automation forwarding the image to a phone) may be
	// off the LAN entirely, so a media-proxy URL is unusable there for the same
	// reason it is unusable in a notification embed. Tracked separately along with
	// the notification case.

	// Get detection ID from shared context (set by DatabaseAction, which runs before this action is enqueued)
	var detectionID uint
	if a.DetectionCtx != nil {
		detectionID = uint(a.DetectionCtx.NoteID.Load())
	}

	// Convert Result to Note for JSON marshaling (backward compatible MQTT payload)
	note := datastore.NoteFromResult(&a.Result)

	// Update the Note's ID field for consistency in embedded JSON
	if detectionID > 0 {
		note.ID = detectionID
	}

	// NOTE: ClipName is always included in the MQTT payload, even though the
	// audio file may not be on disk yet. Audio export runs independently after
	// the composite that saves the detection completes. Home Assistant and other MQTT consumers
	// that construct audio URLs from ClipName should handle 404/503 responses
	// gracefully, or use the detection ID-based audio endpoint which has
	// built-in wait-for-encoding support.

	// Fetch the species' first-ever and most-recent previous detection times
	// (all-time; the strict before bound in the query excludes the current
	// detection, which DatabaseAction persisted before this action was
	// enqueued). This must run before the publish-timeout context is created
	// below so it derives from the action's context. Non-fatal: on any failure
	// the payload is published with null fields, matching this action's
	// "transient errors are non-fatal" philosophy (GitHub #2397).
	var firstSeen, lastSeen *time.Time
	if a.SpeciesTimeSource != nil {
		qctx, qcancel := context.WithTimeout(ctx, speciesTimeQueryTimeout)
		var qerr error
		firstSeen, lastSeen, qerr = a.SpeciesTimeSource.GetSpeciesFirstAndLastDetectionTimeBefore(qctx, a.Result.Species.ScientificName, a.Result.Timestamp)
		qcancel()
		if qerr != nil && !errors.Is(qerr, context.Canceled) {
			// A canceled context is an expected shutdown interruption, not a
			// degraded state; logging it would add per-detection noise on stop.
			GetLogger().Warn("failed to fetch species detection times for MQTT",
				logger.String("component", "analysis.processor.actions"),
				logger.String("detection_id", a.CorrelationID),
				logger.String("species", a.Result.Species.CommonName),
				logger.String("scientific_name", a.Result.Species.ScientificName),
				logger.Error(qerr),
				logger.String("operation", "mqtt_species_detection_times"))
		}
	}

	// Wrap note with bird image and include detection ID, SourceID, and SourceName
	noteWithBirdImage := NoteWithBirdImage{
		Note:                   note,
		DetectionID:            detectionID, // Explicit field for URL construction (e.g., /api/v2/audio/{id})
		SourceID:               note.Source.ID,
		SourceName:             note.Source.DisplayName,
		BirdImage:              birdImage,
		SpeciesFirstDetectedAt: firstSeen,
		SpeciesLastDetectedAt:  lastSeen,
	}

	// Create a JSON representation of the note
	noteJson, err := json.Marshal(noteWithBirdImage)
	if err != nil {
		GetLogger().Error("Failed to marshal note to JSON",
			logger.String("component", "analysis.processor.actions"),
			logger.String("detection_id", a.CorrelationID),
			logger.Error(err),
			logger.String("species", a.Result.Species.CommonName),
			logger.String("scientific_name", a.Result.Species.ScientificName),
			logger.String("operation", "json_marshal"))
		return err
	}

	// Capture the incoming step context before the line below reassigns ctx to a
	// background-derived one, so the per-source republish stays bounded by the
	// action's own deadline (see publishSourceDetection).
	stepCtx := ctx

	// Create a context with timeout for publishing
	ctx, cancel := context.WithTimeout(context.Background(), MQTTPublishTimeout)
	defer cancel()

	// Publish the note to the MQTT broker.
	// The detection is already saved to the database (this action is enqueued after the save).
	// Transient connection errors are non-fatal: we log a warning and return nil to avoid
	// failed jobs and noisy Sentry events (GitHub #2397).
	err = client.Publish(ctx, s.Realtime.MQTT.Topic, string(noteJson))
	if err != nil {
		sanitizedErr := privacy.WrapError(err)
		isConnErr := mqtt.IsTransientConnectionError(err)

		if isConnErr {
			// Transient connection error, detection is safe in DB, downgrade to warning.
			// This is the key fix for GitHub #2397: the TOCTOU race between IsConnected()
			// and Publish() produces these errors. Since the detection is persisted,
			// a missed MQTT notification is not data loss.
			GetLogger().Warn("MQTT publish skipped due to transient connection issue (detection saved to database)",
				logger.String("component", "analysis.processor.actions"),
				logger.String("detection_id", a.CorrelationID),
				logger.Error(sanitizedErr),
				logger.String("species", a.Result.Species.CommonName),
				logger.Float64("confidence", a.Result.Confidence),
				logger.String("topic", s.Realtime.MQTT.Topic),
				logger.String("operation", "mqtt_publish_transient_skip"))
			return nil // Non-fatal: the detection is saved, so no retry
		}

		// Non-transient error (config issue, JSON error, etc.): this is a real problem
		GetLogger().Error("Failed to publish to MQTT",
			logger.String("component", "analysis.processor.actions"),
			logger.String("detection_id", a.CorrelationID),
			logger.Error(sanitizedErr),
			logger.String("species", a.Result.Species.CommonName),
			logger.String("scientific_name", a.Result.Species.ScientificName),
			logger.Float64("confidence", a.Result.Confidence),
			logger.String("clip_name", a.Result.ClipName),
			logger.String("topic", s.Realtime.MQTT.Topic),
			logger.Bool("retry_enabled", a.RetryConfig.Enabled),
			logger.String("operation", "mqtt_publish"))

		alerting.TryPublish(&alerting.AlertEvent{
			ObjectType: alerting.ObjectTypeIntegration,
			EventName:  alerting.EventMQTTPublishFailed,
			Properties: map[string]any{
				alerting.PropertyBroker: s.Realtime.MQTT.Broker,
				alerting.PropertyError:  sanitizedErr.Error(),
			},
		})

		return errors.New(err).
			Component("analysis.processor").
			Category(errors.CategoryMQTTPublish).
			Context("operation", "mqtt_publish").
			Context("species", a.Result.Species.CommonName).
			Context("confidence", a.Result.Confidence).
			Context("topic", s.Realtime.MQTT.Topic).
			Context("clip_name", a.Result.ClipName).
			Context("integration", "mqtt").
			Context("retryable", true).
			Build()
	}

	a.publishSourceDetection(stepCtx, s, client, note.Source.ID, string(noteJson))

	if s.Debug {
		GetLogger().Debug("Successfully published to MQTT",
			logger.String("component", "analysis.processor.actions"),
			logger.String("detection_id", a.CorrelationID),
			logger.String("species", a.Result.Species.CommonName),
			logger.String("scientific_name", a.Result.Species.ScientificName),
			logger.Float64("confidence", a.Result.Confidence),
			logger.String("topic", s.Realtime.MQTT.Topic),
			logger.String("operation", "mqtt_publish_success"))
	}
	return nil
}

// publishSourceDetection republishes a detection to its source's own topic
// (mqtt.SourceDetectionTopic), which the Home Assistant discovery sensors read.
// Only done while HA discovery is enabled, so installs without it see no extra
// traffic. Detections without a source ID have no matching sensors and are
// skipped.
//
// The publish is bounded by whatever remains of the action's step budget
// (the job execution timeout, via the parent context) and by MQTTPublishTimeout,
// whichever is shorter; it does not always get the full MQTTPublishTimeout. An
// already-expired step is skipped entirely so it does not start a publish that
// can only fail with the step's own deadline.
//
// Failure is logged and not returned: the detection already reached the shared
// topic, and failing the action would make a retry publish it there twice.
//
// s and client are the settings snapshot and client of the current attempt, so
// the republish uses the same values as the shared publish before it.
func (a *MqttAction) publishSourceDetection(parent context.Context, s *conf.Settings, client mqtt.Client, sourceID, payload string) {
	if !mqtt.SourceTopicsEnabled(s) || sourceID == "" {
		return
	}

	// If the action's step budget is already spent, do not start a publish that
	// can only fail with the step's own deadline/cancel. That is not a broker or
	// config fault, so it is logged at debug and never alerted.
	if err := parent.Err(); err != nil {
		GetLogger().Debug("Skipping per-source detection publish: step context already done",
			logger.String("component", "analysis.processor.actions"),
			logger.String("detection_id", a.CorrelationID),
			logger.String("source_id", sourceID),
			logger.Error(err),
			logger.String("operation", "mqtt_publish_source_topic"))
		return
	}

	// The publish is bounded by whatever remains of the action's step budget
	// (the job execution timeout) and by MQTTPublishTimeout, whichever is shorter; it
	// does not always get the full MQTTPublishTimeout.
	ctx, cancel := context.WithTimeout(parent, MQTTPublishTimeout)
	defer cancel()

	topic := mqtt.SourceDetectionTopic(s.Realtime.MQTT.Topic, sourceID)
	if err := client.Publish(ctx, topic, payload); err != nil {
		sanitizedErr := privacy.WrapError(err)
		GetLogger().Warn("Failed to publish detection to per-source MQTT topic",
			logger.String("component", "analysis.processor.actions"),
			logger.String("detection_id", a.CorrelationID),
			logger.Error(sanitizedErr),
			logger.String("species", a.Result.Species.CommonName),
			logger.String("topic", topic),
			logger.String("operation", "mqtt_publish_source_topic"))

		// A context deadline/cancel means the step budget ran out mid-publish, not
		// a broker or config fault, so it warns only and never alerts.
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return
		}

		// A non-transient failure is a real problem (config or topic error). The
		// shared-path alert in Execute never fired for it, because the shared
		// publish already succeeded before this per-source republish ran, so
		// raise the same alert here. Transient connection errors stay a warning
		// only, matching the shared path (GitHub #2397).
		if !mqtt.IsTransientConnectionError(err) {
			alerting.TryPublish(&alerting.AlertEvent{
				ObjectType: alerting.ObjectTypeIntegration,
				EventName:  alerting.EventMQTTPublishFailed,
				Properties: map[string]any{
					alerting.PropertyBroker: s.Realtime.MQTT.Broker,
					alerting.PropertyError:  sanitizedErr.Error(),
				},
			})
		}
	}
}

// Execute updates the range filter species list, this is run every day
// Note: The ShouldUpdateRangeFilterToday() check in processor.go ensures this action
// is only created once per day, preventing duplicate concurrent updates (GitHub issue #1357)
func (a *UpdateRangeFilterAction) Execute(ctx context.Context, data any) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	// Get current local calendar date for the range filter calculation
	today := wallclock.Noon(time.Now())

	// Update location based species list
	speciesScores, err := a.Bn.GetProbableSpecies(today, 0.0)
	if err != nil {
		// Reset the update flag to allow retry on next detection
		// This prevents the issue where a failed update would block retries until tomorrow
		conf.ResetRangeFilterUpdateFlag()

		GetLogger().Error("Failed to get probable species for range filter",
			logger.Error(err),
			logger.String("date", today.Format(time.DateOnly)),
			logger.String("operation", "update_range_filter"))
		return err
	}

	// Convert the speciesScores slice to a slice of species labels
	includedSpecies := make([]string, 0, len(speciesScores))
	for _, speciesScore := range speciesScores {
		includedSpecies = append(includedSpecies, speciesScore.Label)
	}

	// Update the species list (this also updates LastUpdated timestamp atomically)
	conf.UpdateIncludedSpecies(includedSpecies)

	// The daily rebuild bypasses classifier.BuildRangeFilter, so refresh the
	// OpenFauna name-resolver working set here too. Non-fatal: on-demand Lookup
	// still resolves names if this fails.
	if a.Bn != nil {
		if err := a.Bn.RebuildNameResolver(includedSpecies); err != nil {
			GetLogger().Warn("Failed to rebuild OpenFauna name resolver after daily range filter update",
				logger.Error(err))
		}
	}

	events.Emit(ctx, "detection", "filter_reconfigured", "Range filter updated", map[string]any{
		"species_count": len(includedSpecies),
		"date":          today.Format(time.DateOnly),
	})

	if a.Settings.Debug {
		GetLogger().Info("Range filter updated successfully",
			logger.Int("species_count", len(includedSpecies)),
			logger.String("date", today.Format(time.DateOnly)),
			logger.String("operation", "update_range_filter_success"))
	}

	return nil
}

// Execute broadcasts the detection via Server-Sent Events
func (a *SSEAction) Execute(_ context.Context, data any) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	// Check if SSE broadcaster is available
	if a.SSEBroadcaster == nil {
		return nil // Silently skip if no broadcaster is configured
	}

	// Check event frequency (supports scientific name lookup). Inside the database
	// composite the database step has already decided.
	if !a.gatedByDatabase && !a.EventTracker.TrackEventWithNames(a.Result.Species.CommonName, a.Result.Species.ScientificName, SSEBroadcast) {
		return nil
	}

	// Get detection ID from shared context (set by DatabaseAction earlier in the same composite).
	// DetectionContext provides the database ID without polling via atomic.Uint64.
	var noteID uint
	if a.DetectionCtx != nil {
		noteID = uint(a.DetectionCtx.NoteID.Load())
		if noteID > 0 {
			a.Result.ID = noteID
		}
	}

	// Get bird image of detected bird using the shared helper. NewSSEDetectionData
	// substitutes the media-proxy URL, so only the attribution metadata is taken
	// from here.
	birdImage := getBirdImageFromCache(a.DetectionCtx, a.BirdImageCache, a.Result.Species.ScientificName, a.Result.Species.CommonName, a.CorrelationID)

	// Convert Result to Note for SSEBroadcaster (backward compatible SSE payload)
	note := datastore.NoteFromResult(&a.Result)

	// NOTE: ClipName is always included in the SSE payload, even though the audio
	// file may not be on disk yet. Audio export runs as a separate independent
	// action after the Database -> SSE composite completes. The media API
	// handles this race gracefully: waitForAudioFile() polls for the file with
	// retries, and returns 503 + Retry-After if it's still being encoded.
	// This is better than clearing ClipName, which would prevent the frontend
	// from ever showing the audio player for the detection.

	// Broadcast the detection with error handling
	if err := a.SSEBroadcaster(&note, &birdImage); err != nil {
		// Sanitize error before logging
		sanitizedErr := privacy.WrapError(err)
		GetLogger().Error("Failed to broadcast via SSE",
			logger.String("component", "analysis.processor.actions"),
			logger.String("detection_id", a.CorrelationID),
			logger.Error(sanitizedErr),
			logger.String("species", a.Result.Species.CommonName),
			logger.String("scientific_name", a.Result.Species.ScientificName),
			logger.Float64("confidence", a.Result.Confidence),
			logger.String("clip_name", a.Result.ClipName),
			logger.String("operation", "sse_broadcast"))
		return errors.New(err).
			Component("analysis.processor").
			Category(errors.CategoryBroadcast).
			Context("operation", "sse_broadcast").
			Context("species", a.Result.Species.CommonName).
			Context("confidence", a.Result.Confidence).
			Context("clip_name", a.Result.ClipName).
			Context("retryable", true). // SSE broadcast failures are typically retryable
			Build()
	}

	if a.Settings.Debug {
		GetLogger().Debug("Successfully broadcasted via SSE",
			logger.String("component", "analysis.processor.actions"),
			logger.String("detection_id", a.CorrelationID),
			logger.String("species", a.Result.Species.CommonName),
			logger.String("scientific_name", a.Result.Species.ScientificName),
			logger.Float64("confidence", a.Result.Confidence),
			logger.String("clip_name", a.Result.ClipName),
			logger.String("operation", "sse_broadcast_success"))
	}

	return nil
}
