// conf/validate_realtime.go

package conf

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
)

// Realtime interval constants
const (
	DefaultRealtimeInterval = 15    // Default detection interval in seconds
	MaxRealtimeInterval     = 86400 // Maximum interval (24 hours)
)

// Rarity filter band limits.
//
// MaxRarityBandDetections bounds what a band may ask for. A pending detection gains
// one confirmation per analysis window over the window it is held for
// (realtime.audio.export.length minus precapture, 12s by default), so at the 3s
// BirdNET clip it reaches 12s/3s = 4 with no overlap, and more as birdnet.overlap
// shortens the step. The bound is a guard against a count no configuration can
// deliver; it is not a promise that the default configuration reaches it.
//
// A short detection window holds fewer windows than a saved band asks for, and
// validation does not reject that: export length, precapture and overlap are the
// user's to set, and changing one must not make a saved band unsaveable. The flush
// path caps the count the rarity filter requires at the windows the item's own
// collection window holds (reachableConfirmations in
// internal/analysis/processor/rarity_filter.go), so a band can never require a count
// its window cannot deliver and discard every species under it. That cap applies to
// the rarity count alone: the false positive filter's own count is scaled to a fixed
// reference window and is not capped there.
const (
	MinRarityBandDetections = 1  // Smallest confirmation count a rarity band may require
	MaxRarityBandDetections = 5  // Largest confirmation count a rarity band may require
	MaxRarityBands          = 10 // Largest number of bands the rarity filter may configure

	DefaultRarityRareMaxOccurrence     = 0.10 // Default upper occurrence bound of the "rare" band
	DefaultRarityRareMinDetections     = 3    // Default confirmations required for rare species
	DefaultRarityUncommonMaxOccurrence = 0.90 // Default upper occurrence bound of the "uncommon" band
	DefaultRarityUncommonMinDetections = 2    // Default confirmations required for uncommon species
)

// validateRealtimeSettings validates the Realtime-specific settings
func validateRealtimeSettings(settings *RealtimeSettings) error {
	// Zero means "use default" for backward compatibility with existing configs
	// that may have interval: 0 (similar to SpeciesConfig.Interval pattern).
	if settings.Interval == 0 {
		GetLogger().Warn("Realtime interval is 0, defaulting to standard interval",
			logger.Int("default_interval", DefaultRealtimeInterval))
		settings.Interval = DefaultRealtimeInterval
	}

	// Negative intervals are always invalid
	if settings.Interval < 0 {
		return errors.Newf("realtime interval must be positive, got %d", settings.Interval).
			Category(errors.CategoryValidation).
			Context("validation_type", "realtime-interval").
			Context("interval", settings.Interval).
			Build()
	}

	// Reject absurdly large intervals
	if settings.Interval > MaxRealtimeInterval {
		return errors.Newf("realtime interval must not exceed %d seconds (24h), got %d", MaxRealtimeInterval, settings.Interval).
			Category(errors.CategoryValidation).
			Context("validation_type", "realtime-interval").
			Context("interval", settings.Interval).
			Context("max_interval", MaxRealtimeInterval).
			Build()
	}

	// Validate MQTT settings
	if err := validateMQTTSettings(&settings.MQTT); err != nil {
		return err
	}

	// Validate sound level settings
	if err := validateSoundLevelSettings(&settings.Audio.SoundLevel); err != nil {
		return err
	}

	// Validate species settings
	if err := validateSpeciesConfigSettings(&settings.Species); err != nil {
		return err
	}

	// Apply default transport before stream validation
	settings.RTSP.ApplyStreamDefaults()

	// Validate stream configurations
	if err := settings.RTSP.ValidateStreams(); err != nil {
		return errors.New(err).
			Category(errors.CategoryValidation).
			Context("validation_type", "stream-config").
			Build()
	}

	// Validate telemetry settings
	if err := validateTelemetrySettings(&settings.Telemetry); err != nil {
		return err
	}

	// Validate dynamic threshold settings
	if err := validateDynamicThresholdSettings(&settings.DynamicThreshold); err != nil {
		return err
	}

	// Validate rarity filter settings
	if err := validateRarityFilterSettings(&settings.RarityFilter); err != nil {
		return err
	}

	// Validate model consensus settings
	if err := validateModelConsensusSettings(&settings.ModelConsensus); err != nil {
		return err
	}

	return nil
}

// validModelConsensusMinModels reports whether n is an accepted minmodels value.
func validModelConsensusMinModels(n int) bool {
	return n >= MinModelConsensusMinModels && n <= MaxModelConsensusMinModels
}

// validateModelConsensusSettings rejects a rule whose fields contradict each other. A
// rule with no models needs a minmodels from 2 to 4 (zero included, as an unusable
// value is refused when it is sent); a rule that names models must leave minmodels and
// alleligible unset, because they would read as a requirement on the named models.
// Model aliases and species are not checked here: Load must keep booting with an
// alias this build does not know, and the settings API checks aliases and species
// itself. Load normalizes the rules first, so this only fires for settings saved
// through the API.
func validateModelConsensusSettings(settings *ModelConsensusSettings) error {
	for i := range settings.Rules {
		rule := &settings.Rules[i]
		if len(rule.Models) > 0 {
			if rule.MinModels != 0 || rule.AllEligible {
				return errors.Newf("realtime.modelconsensus.rules[%d] names models, so minModels and allEligible do not apply; leave them unset", i).
					Category(errors.CategoryValidation).
					Context("validation_type", "model-consensus-rule").
					Context("rule_index", i).
					Build()
			}
			continue
		}
		if !validModelConsensusMinModels(rule.MinModels) {
			return errors.Newf("realtime.modelconsensus.rules[%d] minModels must be between %d and %d, got %d",
				i, MinModelConsensusMinModels, MaxModelConsensusMinModels, rule.MinModels).
				Category(errors.CategoryValidation).
				Context("validation_type", "model-consensus-rule").
				Context("rule_index", i).
				Context("min_models", rule.MinModels).
				Build()
		}
	}
	return nil
}

// ValidateModelConsensusRuleModels rejects a blank model entry, and an entry that is
// neither a known model alias nor already stored in current, in any rule of updated.
// Only the PUT and PATCH settings handlers run it, so a request cannot introduce an
// alias the build does not know; an alias already stored stays accepted, because
// Load keeps unknown aliases (a newer build may have written them) and refusing them
// would block every later save. Comparison is case-insensitive. It is not part of
// ValidateSettings, which must not fail on a stale entry at load.
func ValidateModelConsensusRuleModels(current, updated *ModelConsensusSettings) error {
	stored := make(map[string]struct{})
	for i := range current.Rules {
		for _, alias := range current.Rules[i].Models {
			stored[strings.ToLower(alias)] = struct{}{}
		}
	}
	for i := range updated.Rules {
		for _, alias := range updated.Rules[i].Models {
			id := strings.ToLower(alias)
			if strings.TrimSpace(alias) == "" {
				return errors.Newf("realtime.modelconsensus.rules[%d] has a blank model entry", i).
					Category(errors.CategoryValidation).
					Context("validation_type", "model-consensus-rule-model").
					Context("rule_index", i).
					Build()
			}
			if _, ok := stored[id]; ok || ValidAudioModels[id] {
				continue
			}
			return errors.Newf("realtime.modelconsensus.rules[%d] names unknown model %q", i, alias).
				Category(errors.CategoryValidation).
				Context("validation_type", "model-consensus-rule-model").
				Context("rule_index", i).
				Build()
		}
	}
	return nil
}

// validateSoundLevelSettings validates the SoundLevel-specific settings
func validateSoundLevelSettings(settings *SoundLevelSettings) error {
	// Sound level settings are optional, only validate if enabled
	if settings.Enabled {
		// Check if interval is at least the minimum to avoid excessive CPU usage
		if settings.Interval < MinSoundLevelInterval {
			return errors.Newf("sound level interval must be at least %d seconds to avoid excessive CPU usage, got %d", MinSoundLevelInterval, settings.Interval).
				Category(errors.CategoryValidation).
				Context("validation_type", "sound-level-interval").
				Context("interval", settings.Interval).
				Context("minimum_interval", MinSoundLevelInterval).
				Build()
		}
	}
	return nil
}

// validateRetentionSettings validates retention policy, MaxAge, and MaxUsage at startup.
// This catches invalid values early instead of failing silently at runtime when the
// disk manager first attempts cleanup.
func validateRetentionSettings(settings *RetentionSettings) error {
	// Validate MinClips regardless of policy: a negative value is never valid
	// and could persist if retention is later enabled without re-validation.
	if settings.MinClips < 0 {
		return errors.Newf("retention minClips must be non-negative, got %d", settings.MinClips).
			Category(errors.CategoryValidation).
			Context("validation_type", "retention-min-clips").
			Context("min_clips", settings.MinClips).
			Build()
	}

	// Empty policy means retention is disabled — treat as "none"
	if settings.Policy == "" {
		return nil
	}

	// Validate policy against known values
	if !slices.Contains(validRetentionPolicies, settings.Policy) {
		return errors.Newf("retention policy must be one of %v, got %q", validRetentionPolicies, settings.Policy).
			Category(errors.CategoryValidation).
			Context("validation_type", "retention-policy").
			Context("policy", settings.Policy).
			Build()
	}

	// Validate MaxAge when age-based policy is active
	if settings.Policy == RetentionPolicyAge {
		hours, err := ParseRetentionPeriod(settings.MaxAge)
		if err != nil {
			return errors.Newf("retention maxAge %q is invalid: %v", settings.MaxAge, err).
				Category(errors.CategoryValidation).
				Context("validation_type", "retention-max-age").
				Context("max_age", settings.MaxAge).
				Build()
		}
		if hours <= 0 {
			return errors.Newf("retention maxAge must be positive, got %q (%d hours)", settings.MaxAge, hours).
				Category(errors.CategoryValidation).
				Context("validation_type", "retention-max-age").
				Context("max_age", settings.MaxAge).
				Context("parsed_hours", hours).
				Build()
		}
	}

	// Validate MaxUsage when usage-based policy is active
	if settings.Policy == RetentionPolicyUsage {
		if _, err := ParsePercentage(settings.MaxUsage, "retention.maxUsage"); err != nil {
			return errors.Newf("retention maxUsage %q is invalid: %v", settings.MaxUsage, err).
				Category(errors.CategoryValidation).
				Context("validation_type", "retention-max-usage").
				Context("max_usage", settings.MaxUsage).
				Build()
		}
	}

	return nil
}

func validateDashboardSettings(settings *Dashboard) error {
	// Validate deprecated root SummaryLimit (only when non-zero, i.e. not yet migrated)
	if settings.SummaryLimit != 0 && (settings.SummaryLimit < 10 || settings.SummaryLimit > 1000) {
		GetLogger().Warn("Dashboard SummaryLimit out of range (10-1000), resetting to 10",
			logger.Int("invalid_value", settings.SummaryLimit))
		settings.SummaryLimit = 10
	}

	// Validate layout element configs
	validElementTypes := []string{"banner", "daily-summary", "new-species-highlights", "currently-hearing", "detections-grid", "live-spectrogram", "video-embed"}
	validWidths := []string{"", "full", "half"}

	for i, el := range settings.Layout.Elements {
		if !slices.Contains(validElementTypes, el.Type) {
			return errors.Newf("Dashboard layout element %d has invalid type %q", i, el.Type).
				Category(errors.CategoryValidation).
				Context("validation_type", "dashboard-element-type").
				Context("element_index", i).
				Context("element_type", el.Type).
				Build()
		}

		if !slices.Contains(validWidths, el.Width) {
			return errors.Newf("Dashboard layout element %d has invalid width %q (must be \"full\" or \"half\")", i, el.Width).
				Category(errors.CategoryValidation).
				Context("validation_type", "dashboard-element-width").
				Context("element_index", i).
				Context("element_width", el.Width).
				Build()
		}

		if el.Summary != nil && el.Summary.SummaryLimit != 0 && (el.Summary.SummaryLimit < 10 || el.Summary.SummaryLimit > 1000) {
			GetLogger().Warn("Dashboard layout element SummaryLimit out of range (10-1000), resetting to 10",
				logger.Int("element_index", i),
				logger.String("element_type", el.Type),
				logger.Int("invalid_value", el.Summary.SummaryLimit))
			el.Summary.SummaryLimit = 10
			settings.Layout.Elements[i] = el
		}
	}

	// Validate UI locale if provided. Only enforce when DiscoverUILocales has
	// populated the valid list (i.e., after server startup). During the initial
	// config load the embedded FS is not yet available, so resetting here would
	// destroy preferences for newly added locales that are not in the hardcoded
	// defaultUILocales fallback.
	if settings.Locale != "" && UILocalesDiscovered() {
		isValid := slices.Contains(ValidUILocales(), settings.Locale)
		if !isValid {
			GetLogger().Warn("Invalid UI locale, will use default", logger.String("invalid_locale", settings.Locale), logger.String("fallback", "en"))
			settings.Locale = "en"
		}
	}

	// Validate default audio gain (playback UI preference)
	// A value that is not a finite number falls back to the safe default, so a
	// corrupt value never attenuates or boosts every clip.
	if math.IsNaN(settings.DefaultAudioGain) || math.IsInf(settings.DefaultAudioGain, 0) {
		GetLogger().Warn("Dashboard DefaultAudioGain is not a finite number, using default",
			logger.Float64("invalid_value", settings.DefaultAudioGain),
			logger.Float64("default", DefaultPlaybackGain))
		settings.DefaultAudioGain = DefaultPlaybackGain
	} else if settings.DefaultAudioGain < MinPlaybackGain || settings.DefaultAudioGain > MaxPlaybackGain {
		GetLogger().Warn("Dashboard DefaultAudioGain out of range, clamping to safe value",
			logger.Float64("invalid_value", settings.DefaultAudioGain),
			logger.Float64("min", MinPlaybackGain),
			logger.Float64("max", MaxPlaybackGain))
		settings.DefaultAudioGain = min(max(settings.DefaultAudioGain, MinPlaybackGain), MaxPlaybackGain)
	}

	// Default playback high-pass cutoff (applied in the browser only): the
	// player's floor is its off position, so a value at or below the floor is
	// stored as off, and anything above the maximum is clamped to it.
	if hz := settings.Playback.HighPassHz; hz != PlaybackHighPassOffHz && (hz <= PlaybackHighPassFloorHz || hz > MaxPlaybackHighPassHz) {
		GetLogger().Warn("Dashboard playback HighPassHz out of range, normalizing",
			logger.Int("invalid_value", hz),
			logger.Int("floor", PlaybackHighPassFloorHz),
			logger.Int("max", MaxPlaybackHighPassHz))
		if hz <= PlaybackHighPassFloorHz {
			settings.Playback.HighPassHz = PlaybackHighPassOffHz
		} else {
			settings.Playback.HighPassHz = MaxPlaybackHighPassHz
		}
	}

	// Playback denoise strength: heal an empty value, reject an unknown one.
	if err := normalizeAndValidateDenoiseStrength(&settings.PlaybackDenoise, "realtime.dashboard.playbackdenoise.strength"); err != nil {
		return err
	}

	// Validate spectrogram settings
	if settings.Spectrogram.Mode != "" {
		validModes := []string{"auto", "prerender", "user-requested"}
		isValid := slices.Contains(validModes, settings.Spectrogram.Mode)
		if !isValid {
			// Log warning but don't fail - GetMode() will handle fallback
			GetLogger().Warn("Invalid spectrogram mode, using GetMode() fallback",
				logger.String("invalid_mode", settings.Spectrogram.Mode),
				logger.String("valid_modes", "auto, prerender, user-requested"))
		}
	}

	// Validate spectrogram size
	if settings.Spectrogram.Size != "" {
		validSizes := []string{"sm", "md", "lg", "xl"}
		if !slices.Contains(validSizes, settings.Spectrogram.Size) {
			GetLogger().Warn("Invalid spectrogram size, using default",
				logger.String("invalid_size", settings.Spectrogram.Size),
				logger.String("valid_sizes", strings.Join(validSizes, ", ")),
				logger.String("fallback", "lg"))
			settings.Spectrogram.Size = "lg"
		}
	}

	// Validate spectrogram style
	if settings.Spectrogram.Style != "" {
		validStyles := []string{
			SpectrogramStyleDefault,
			SpectrogramStyleScientificDark,
			SpectrogramStyleHighContrastDark,
			SpectrogramStyleScientific,
		}
		if !slices.Contains(validStyles, settings.Spectrogram.Style) {
			// Log warning but don't fail - default to "default" style
			GetLogger().Warn("Invalid spectrogram style, using default",
				logger.String("invalid_style", settings.Spectrogram.Style),
				logger.String("valid_styles", strings.Join(validStyles, ", ")))
			settings.Spectrogram.Style = SpectrogramStyleDefault
		}
	}

	// Log the effective spectrogram mode at startup for troubleshooting
	effectiveMode := settings.Spectrogram.GetMode()
	GetLogger().Debug("Spectrogram configuration",
		logger.Bool("enabled", settings.Spectrogram.Enabled),
		logger.String("mode", settings.Spectrogram.Mode),
		logger.String("effective_mode", effectiveMode),
		logger.String("size", settings.Spectrogram.Size),
		logger.Bool("raw", settings.Spectrogram.Raw),
		logger.String("style", settings.Spectrogram.Style))

	return nil
}

// validWeatherProviders contains all recognized weather provider values.
var validWeatherProviders = []string{"none", "yrno", "openweather", "wunderground", "pirateweather"} //nolint:goconst // weather-provider value, not the RetentionPolicyNone constant

// validateWeatherSettings validates weather-specific settings
func validateWeatherSettings(settings *WeatherSettings) error {
	// When a provider is set (not empty and not "none"), validate it
	if settings.Provider != "" && settings.Provider != "none" {
		if !slices.Contains(validWeatherProviders, settings.Provider) {
			return errors.Newf("weather provider must be one of %v, got %q", validWeatherProviders, settings.Provider).
				Category(errors.CategoryValidation).
				Context("validation_type", "weather-provider").
				Context("provider", settings.Provider).
				Build()
		}
	}

	// Normalize poll interval: viper nested defaults can be lost when the
	// parent key exists in the config file but pollinterval is absent.
	if settings.PollInterval == 0 {
		settings.PollInterval = DefaultWeatherPollInterval // matches viper default
	}

	// Validate poll interval (minimum 15 minutes)
	if settings.PollInterval < 15 {
		return errors.Newf("weather poll interval must be at least 15 minutes, got %d", settings.PollInterval).
			Category(errors.CategoryValidation).
			Context("validation_type", "weather-poll-interval").
			Context("poll_interval", settings.PollInterval).
			Build()
	}

	// Validate Wunderground settings if it's the selected provider
	if settings.Provider == "wunderground" {
		if err := settings.Wunderground.ValidateWunderground(); err != nil {
			return errors.New(err).
				Category(errors.CategoryValidation).
				Context("validation_type", "wunderground-settings").
				Build()
		}
	}

	// Validate Pirate Weather settings if it's the selected provider
	if settings.Provider == "pirateweather" {
		if err := settings.PirateWeather.ValidatePirateWeather(); err != nil {
			return errors.New(err).
				Category(errors.CategoryValidation).
				Context("validation_type", "pirateweather-settings").
				Build()
		}
	}

	return nil
}

// validateDynamicThresholdSettings validates dynamic threshold cross-field constraints.
func validateDynamicThresholdSettings(settings *DynamicThresholdSettings) error {
	if !settings.Enabled {
		return nil
	}

	// NaN comparisons always return false, so NaN would bypass range checks.
	if math.IsNaN(settings.Trigger) || math.IsNaN(settings.Min) {
		return errors.Newf("dynamic threshold trigger and min must be valid numbers, not NaN").
			Category(errors.CategoryValidation).
			Context("validation_type", "dynamic-threshold-nan").
			Build()
	}

	// Trigger and Min must be valid confidence values in [0, 1]
	if settings.Trigger < 0 || settings.Trigger > 1 {
		return errors.Newf("dynamic threshold trigger must be between 0 and 1, got %f", settings.Trigger).
			Category(errors.CategoryValidation).
			Context("validation_type", "dynamic-threshold-trigger").
			Context("trigger", settings.Trigger).
			Build()
	}

	if settings.Min < 0 || settings.Min > 1 {
		return errors.Newf("dynamic threshold min must be between 0 and 1, got %f", settings.Min).
			Category(errors.CategoryValidation).
			Context("validation_type", "dynamic-threshold-min").
			Context("min", settings.Min).
			Build()
	}

	// Min must be less than or equal to Trigger
	if settings.Min > settings.Trigger {
		return errors.Newf("dynamic threshold min (%f) must not exceed trigger (%f)", settings.Min, settings.Trigger).
			Category(errors.CategoryValidation).
			Context("validation_type", "dynamic-threshold-cross-field").
			Context("min", settings.Min).
			Context("trigger", settings.Trigger).
			Build()
	}

	// ValidHours must be strictly positive when enabled
	if settings.ValidHours <= 0 {
		return errors.Newf("dynamic threshold validHours must be positive when enabled, got %d", settings.ValidHours).
			Category(errors.CategoryValidation).
			Context("validation_type", "dynamic-threshold-valid-hours").
			Context("valid_hours", settings.ValidHours).
			Build()
	}

	return nil
}

// validateSpeciesTrackingSettings validates the species tracking settings
func validateSpeciesTrackingSettings(settings *SpeciesTrackingSettings) error {
	if settings.Enabled {
		// Validate window days
		if settings.NewSpeciesWindowDays < 1 || settings.NewSpeciesWindowDays > 365 {
			return errors.Newf("species tracking window days must be between 1 and 365, got %d", settings.NewSpeciesWindowDays).
				Category(errors.CategoryValidation).
				Context("validation_type", "species-tracking-window-days").
				Context("window_days", settings.NewSpeciesWindowDays).
				Build()
		}

		// Validate sync interval
		if settings.SyncIntervalMinutes < 5 || settings.SyncIntervalMinutes > 1440 {
			return errors.Newf("species tracking sync interval must be between 5 and 1440 minutes (24 hours), got %d", settings.SyncIntervalMinutes).
				Category(errors.CategoryValidation).
				Context("validation_type", "species-tracking-sync-interval").
				Context("sync_interval", settings.SyncIntervalMinutes).
				Build()
		}

		// Validate notification suppression hours
		if settings.NotificationSuppressionHours < 0 || settings.NotificationSuppressionHours > 720 {
			return errors.Newf("notification suppression hours must be between 0 and 720 (30 days), got %d", settings.NotificationSuppressionHours).
				Category(errors.CategoryValidation).
				Context("validation_type", "notification-suppression-hours").
				Context("suppression_hours", settings.NotificationSuppressionHours).
				Build()
		}

		// Validate yearly tracking settings
		if err := validateYearlyTrackingSettings(&settings.YearlyTracking); err != nil {
			return err
		}

		// Validate seasonal tracking settings
		if err := validateSeasonalTrackingSettings(&settings.SeasonalTracking); err != nil {
			return err
		}

		// Validate infrequent tracking settings
		if err := validateInfrequentTrackingSettings(&settings.InfrequentTracking); err != nil {
			return err
		}
	}
	return nil
}

func validateInfrequentTrackingSettings(settings *InfrequentTrackingSettings) error {
	if settings.Enabled {
		// Validate absence days
		if settings.AbsenceDays < 1 || settings.AbsenceDays > 365 {
			return errors.Newf("infrequent tracking absence days must be between 1 and 365, got %d", settings.AbsenceDays).
				Category(errors.CategoryValidation).
				Context("validation_type", "infrequent-tracking-absence-days").
				Context("absence_days", settings.AbsenceDays).
				Build()
		}
	}
	return nil
}

func validateYearlyTrackingSettings(settings *YearlyTrackingSettings) error {
	if settings.Enabled {
		// Validate reset month
		if settings.ResetMonth < 1 || settings.ResetMonth > 12 {
			return errors.Newf("yearly tracking reset month must be between 1 and 12, got %d", settings.ResetMonth).
				Category(errors.CategoryValidation).
				Context("validation_type", "yearly-tracking-reset-month").
				Context("reset_month", settings.ResetMonth).
				Build()
		}
		// Validate reset day - must be valid for the specified month
		maxDaysInMonth := getMaxDaysInMonth(settings.ResetMonth)
		if settings.ResetDay < 1 || settings.ResetDay > maxDaysInMonth {
			return errors.Newf("yearly tracking reset day must be between 1 and %d for month %d, got %d", maxDaysInMonth, settings.ResetMonth, settings.ResetDay).
				Category(errors.CategoryValidation).
				Context("validation_type", "yearly-tracking-reset-day").
				Context("reset_month", settings.ResetMonth).
				Context("reset_day", settings.ResetDay).
				Context("max_days_in_month", maxDaysInMonth).
				Build()
		}
		// Validate window days
		if settings.WindowDays < 1 || settings.WindowDays > 365 {
			return errors.Newf("yearly tracking window days must be between 1 and 365, got %d", settings.WindowDays).
				Category(errors.CategoryValidation).
				Context("validation_type", "yearly-tracking-window-days").
				Context("window_days", settings.WindowDays).
				Build()
		}
	}
	return nil
}

func validateSeasonalTrackingSettings(settings *SeasonalTrackingSettings) error {
	if settings.Enabled {
		// Validate window days
		if settings.WindowDays < 1 || settings.WindowDays > 365 {
			return errors.Newf("seasonal tracking window days must be between 1 and 365, got %d", settings.WindowDays).
				Category(errors.CategoryValidation).
				Context("validation_type", "seasonal-tracking-window-days").
				Context("window_days", settings.WindowDays).
				Build()
		}
		// Validate seasons
		if len(settings.Seasons) == 0 {
			return errors.Newf("seasonal tracking requires at least one season to be defined").
				Category(errors.CategoryValidation).
				Context("validation_type", "seasonal-tracking-seasons").
				Build()
		}
		for seasonName, season := range settings.Seasons {
			if season.StartMonth < 1 || season.StartMonth > 12 {
				return errors.Newf("season %s start month must be between 1 and 12, got %d", seasonName, season.StartMonth).
					Category(errors.CategoryValidation).
					Context("validation_type", "seasonal-tracking-season-month").
					Context("season", seasonName).
					Context("start_month", season.StartMonth).
					Build()
			}
			maxDaysInMonth := getMaxDaysInMonth(season.StartMonth)
			if season.StartDay < 1 || season.StartDay > maxDaysInMonth {
				return errors.Newf("season %s start day must be between 1 and %d for month %d, got %d", seasonName, maxDaysInMonth, season.StartMonth, season.StartDay).
					Category(errors.CategoryValidation).
					Context("validation_type", "seasonal-tracking-season-day").
					Context("season", seasonName).
					Context("start_month", season.StartMonth).
					Context("start_day", season.StartDay).
					Context("max_days_in_month", maxDaysInMonth).
					Build()
			}
		}
	}
	return nil
}

// getMaxDaysInMonth returns the maximum number of days for a given month (1-12)
func getMaxDaysInMonth(month int) int {
	switch month {
	case 2: // February
		return 29 // Return 29 to safely accommodate leap years, ensuring validation doesn't reject valid Feb 29 dates
	case 4, 6, 9, 11: // April, June, September, November
		return 30
	default: // January, March, May, July, August, October, December
		return 31
	}
}

// validateSpeciesConfigSettings validates the species-specific configuration settings
func validateSpeciesConfigSettings(settings *SpeciesSettings) error {
	// Validate each species configuration
	for speciesName, config := range settings.Config {
		// Check if interval is non-negative
		if config.Interval < 0 {
			return errors.Newf("species config for '%s': interval must be non-negative, got %d", speciesName, config.Interval).
				Category(errors.CategoryValidation).
				Context("validation_type", "species-config-interval").
				Context("species_name", speciesName).
				Context("interval", config.Interval).
				Build()
		}

		// Check if threshold is within valid range
		if math.IsNaN(config.Threshold) || math.IsInf(config.Threshold, 0) || config.Threshold < 0 || config.Threshold > 1 {
			return errors.Newf("species config for '%s': threshold must be between 0 and 1, got %f", speciesName, config.Threshold).
				Category(errors.CategoryValidation).
				Context("validation_type", "species-config-threshold").
				Context("species_name", speciesName).
				Context("threshold", config.Threshold).
				Build()
		}
	}
	return nil
}

// validateRarityFilterSettings validates the rarity filter bands and sorts them
// ascending by MaxOccurrence, so the saved config and the settings UI list them in a
// predictable order (the runtime lookup picks the tightest matching band and does not
// depend on order). Bands are sorted, and checked for finite limits, even when the
// filter is disabled; the other range checks apply only when enabled.
func validateRarityFilterSettings(settings *RarityFilterSettings) error {
	// A non-finite limit cannot be sorted or serialized to JSON, so it is refused
	// whether or not the filter is enabled (the YAML config accepts .nan and .inf).
	for _, band := range settings.Bands {
		if math.IsNaN(band.MaxOccurrence) || math.IsInf(band.MaxOccurrence, 0) {
			return errors.Newf("rarity filter band max occurrence must be a finite number, got %g", band.MaxOccurrence).
				Category(errors.CategoryValidation).
				Context("validation_type", "rarity-filter-max-occurrence").
				Context("max_occurrence", band.MaxOccurrence).
				Build()
		}
	}

	slices.SortStableFunc(settings.Bands, func(a, b RarityBand) int {
		return cmp.Compare(a.MaxOccurrence, b.MaxOccurrence)
	})

	if !settings.Enabled {
		return nil
	}

	if len(settings.Bands) == 0 {
		return errors.Newf("rarity filter requires at least one band when enabled").
			Category(errors.CategoryValidation).
			Context("validation_type", "rarity-filter-bands").
			Build()
	}

	if len(settings.Bands) > MaxRarityBands {
		return errors.Newf("rarity filter allows at most %d bands, got %d", MaxRarityBands, len(settings.Bands)).
			Category(errors.CategoryValidation).
			Context("validation_type", "rarity-filter-band-count").
			Context("band_count", len(settings.Bands)).
			Build()
	}

	// Messages name a band by its values, not its index: the bands were just sorted,
	// so an index would not match the band's position in the user's list.
	for i, band := range settings.Bands {
		// NaN comparisons always return false, so NaN would bypass the range check.
		if math.IsNaN(band.MaxOccurrence) || band.MaxOccurrence <= 0 || band.MaxOccurrence > 1 {
			return errors.Newf("rarity filter band max occurrence must be greater than 0 and at most 1, got %g", band.MaxOccurrence).
				Category(errors.CategoryValidation).
				Context("validation_type", "rarity-filter-max-occurrence").
				Context("band_index", i).
				Context("max_occurrence", band.MaxOccurrence).
				Build()
		}

		if band.MinDetections < MinRarityBandDetections || band.MinDetections > MaxRarityBandDetections {
			return errors.Newf("rarity filter band with max occurrence %g: min detections must be between %d and %d, got %d",
				band.MaxOccurrence, MinRarityBandDetections, MaxRarityBandDetections, band.MinDetections).
				Category(errors.CategoryValidation).
				Context("validation_type", "rarity-filter-min-detections").
				Context("band_index", i).
				Context("min_detections", band.MinDetections).
				Build()
		}

		// Bands are sorted above, so a duplicate limit sits next to its twin. Two bands
		// with one limit would make the applied count depend on their order.
		if i > 0 && band.MaxOccurrence == settings.Bands[i-1].MaxOccurrence {
			return errors.Newf("rarity filter has two bands with max occurrence %g; each band needs a distinct limit", band.MaxOccurrence).
				Category(errors.CategoryValidation).
				Context("validation_type", "rarity-filter-duplicate-max-occurrence").
				Context("band_index", i).
				Context("max_occurrence", band.MaxOccurrence).
				Build()
		}
	}

	return nil
}
