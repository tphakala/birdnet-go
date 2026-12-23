// conf/validate_incomplete.go
//
// Reclassification of "switched on but never finished" settings.
//
// Every error a validator returns is fatal and blocks startup (see
// finalizeValidation in storage.go). That is correct for a value that would make
// the application behave wrongly, and wrong for a feature the user toggled on and
// never configured: such a feature cannot do anything, and refusing to boot over
// it removes the web UI that is the only practical way to undo the toggle. On a
// headless install the service then crash-loops until someone edits YAML by hand.
//
// normalizeIncompleteFeatures runs once per Load, before the validators, and
// resolves those configurations the way the running system already treats them:
//
//   - a required string left empty means the feature was never configured, so the
//     documented default is bound when the setting has one and the feature is
//     disabled when it does not;
//   - a required number left at zero means the field was never written, so the
//     documented default is applied;
//   - a value the running system already ignores, meaning an unrecognised entry in
//     a fixed set (a quiet hours mode, a solar event, a push provider type), is
//     resolved the way the runtime resolves it, which is to switch the feature off;
//   - anything else explicitly wrong (negative, out of range, an unparsable number,
//     NaN or Inf) is left alone and the existing validator still rejects it.
//
// The third rule is the one that needs justifying, since an unrecognised enum was
// typed on purpose. It is included because the runtime does not fail on those
// values either: it falls through to a default branch and the feature does nothing.
// Refusing to boot would therefore not protect anything, it would only hide the
// dead feature behind a boot loop. The fourth rule is where that reasoning stops:
// an out-of-range number does change what the code computes.
//
// Because most fatal rules are already written as "if feature.Enabled", disabling
// the feature here makes them unreachable without weakening them.
//
// It is called from Load and not from ValidateSettings on purpose. Leniency is
// wanted when reading a config file that aged into this state, where the only
// alternative is a boot loop, and is not wanted when the settings API validates an
// update: there the strict rules still apply, so a half-finished section from the
// UI is answered with an error the user can act on instead of being silently
// turned off and saved.
//
// Security rule that overrides the above: nothing here may reduce the set of
// authentications the server requires. An OAuth provider is disabled only when the
// runtime already ignores it (see normalizeOAuthProviders).
package conf

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/privacy"
)

// Component names used for the warnings recorded below. They become the prefix of
// each ValidationWarnings entry and are parsed back out in main.go.
const (
	warnComponentSecurity     = "security"
	warnComponentAudio        = "audio"
	warnComponentBirdweather  = "birdweather"
	warnComponentMQTT         = "mqtt"
	warnComponentTelemetry    = "telemetry"
	warnComponentWebServer    = "webserver"
	warnComponentNotification = "notification"
	warnComponentRealtime     = "realtime"
	warnComponentLowMemory    = "lowmemory"
	warnComponentModels       = "models"
	warnComponentStreams      = "streams"
	warnComponentDiagnostics  = "diagnostics"
)

// recordValidationWarning logs a non-fatal configuration finding and records it on
// the settings so it can be surfaced outside the log. The "component: message"
// shape is the one main.go splits when forwarding warnings to telemetry and to the
// notification centre.
//
// Duplicates are dropped for two reasons. Within one pass, two entities producing
// the same sentence (two audio sources sharing a name, a repeated filter message)
// should report once. Across calls it is load-bearing: ValidateSettings also records
// here for an invalid lowmemory.mode, and the settings API runs it on every save
// against a clone that carries the previously recorded warnings forward.
func (s *Settings) recordValidationWarning(component, format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	entry := component + ": " + message
	if slices.Contains(s.ValidationWarnings, entry) {
		return
	}
	GetLogger().Warn("Configuration validation warning",
		logger.String("component", component),
		logger.String("message", message))
	s.ValidationWarnings = append(s.ValidationWarnings, entry)
}

// normalizeIncompleteFeatures disables or defaults settings that are enabled but
// not configured enough to have any effect, recording a warning for each. See the
// file comment for the policy and its one security exception. A security.baseUrl
// that cannot be used is the one thing it warns about and keeps (normalizeBaseURL).
func normalizeIncompleteFeatures(s *Settings) {
	s.normalizeOAuthProviders()
	s.normalizeBaseURL()
	s.normalizeQuietHours()
	s.normalizeEqualizers()
	s.normalizeAudioExport()
	s.normalizeRetention()
	s.normalizeIntegrations()
	s.normalizeNotificationProviders()
	s.normalizeRealtimeFeatures()
	s.normalizeSpeciesTracking()
	s.normalizeWebServer()
	s.normalizeProfiling()
	s.normalizeModelThresholds()
	s.normalizeBSGBatStep()
	s.normalizeAlternateMinConfidence()
	s.normalizeModelConsensus()
	s.normalizeUltrasonicFilter()
}

// normalizeBaseURL warns about a security.baseUrl that is set but not a usable
// absolute http(s) URL with a host and no credentials. The value is kept: the settings page then shows it for
// correction, and GetHostnameForCertificates still reads the AutoTLS hostname from
// it, so clearing it could turn a scheme typo into a startup failure. Every origin
// producer already treats it as unusable (see OAuthOrigin and GetBaseURL), and the
// one fatal case, a credentialed OAuth provider that depends on it, stays with
// validateOAuthRedirects.
func (s *Settings) normalizeBaseURL() {
	if !s.Security.hasUnusableBaseURL() {
		return
	}
	s.recordValidationWarning(warnComponentSecurity,
		"security.baseUrl %q is not an absolute http(s) URL with a host and without credentials, so links and OAuth callbacks cannot be built from it; it is ignored until corrected",
		privacy.RedactURLUserinfo(s.Security.BaseURL))
}

// normalizeUltrasonicFilter resets invalid or unwritten ultrasonic STFT settings
// to their defaults on load, recording a warning for each repair. It runs
// whether or not the filter is enabled: the settings UI toggle sends the stored
// fftsize and hopsize back unchanged and has no field to fix them, so a bad pair
// left in place would make enabling the filter fail with an error the user
// cannot act on. The (fftsize, hopsize) pair is repaired as a unit and the split
// separately, so a bad split never resets a valid custom pair. A pair left at
// zero (never written) takes the defaults without a warning, and so does a split
// of zero when the whole struct is unwritten; a zero or negative split next to
// a written pair is a bad value and warns, because a split of 0 Hz would sum
// every bin from DC and let audible bursts defeat the filter. The settings API
// path does not run this pass; it rejects invalid values when the filter is on
// (validateUltrasonicFilter).
func (s *Settings) normalizeUltrasonicFilter() {
	f := &s.Bat.UltrasonicFilter
	unwritten := f.FFTSize == 0 && f.HopSize == 0 && f.FrequencySplitHz == 0
	switch err := f.validateFrame(); {
	case err == nil:
	case f.FFTSize == 0 && f.HopSize == 0:
		// Never written (viper always supplies both, so this is a bare Settings
		// value): take the defaults without a warning, there is nothing to report.
		f.FFTSize = DefaultUltrasonicFFTSize
		f.HopSize = DefaultUltrasonicHopSize
	default:
		s.recordValidationWarning(warnComponentModels,
			"ultrasonic filter fftsize %d and hopsize %d are invalid (%v); using the defaults %d and %d",
			f.FFTSize, f.HopSize, err, DefaultUltrasonicFFTSize, DefaultUltrasonicHopSize)
		f.FFTSize = DefaultUltrasonicFFTSize
		f.HopSize = DefaultUltrasonicHopSize
	}
	if err := f.validateSplit(); err != nil {
		if unwritten {
			f.FrequencySplitHz = DefaultUltrasonicSplitHz
			return
		}
		s.recordValidationWarning(warnComponentModels,
			"ultrasonic filter frequencysplithz %d is invalid (%v); using the default %d",
			f.FrequencySplitHz, err, DefaultUltrasonicSplitHz)
		f.FrequencySplitHz = DefaultUltrasonicSplitHz
	}
}

// normalizeModelThresholds resets an out-of-range per-model confidence threshold
// (bat, perch, birdnetv3, birdnetplus, bsgbat) to the documented default on load, recording a warning.
// Unlike a never-written zero, an out-of-range or NaN/Inf threshold changes
// detection gating, so ValidateSettings rejects it. But ValidateSettings is fatal
// on Load (storage.go), and refusing to boot over a threshold takes away the web
// UI that is the only practical way to fix it, crash-looping a headless install.
// A value could reach config.yaml from a hand-edit or from the raw settings API
// before it validated these fields. So, as with normalizeProfiling, the Load path
// repairs the value to a working default and warns; the settings API path (which
// does not run this pass) still rejects it outright so the operator sees the error.
func (s *Settings) normalizeModelThresholds() {
	reset := func(name string, v *float64) {
		if math.IsNaN(*v) || math.IsInf(*v, 0) || *v < minModelThreshold || *v > maxModelThreshold {
			s.recordValidationWarning(warnComponentModels,
				"%s threshold %v is outside [%.2f, %.2f]; using the default %.2f (set a value in range to use it)",
				name, *v, minModelThreshold, maxModelThreshold, defaultModelThreshold)
			*v = defaultModelThreshold
		}
	}
	reset("bat", &s.Bat.Threshold)
	reset("perch", &s.Perch.Threshold)
	reset("birdnetv3", &s.BirdNETV3.Threshold)
	reset("birdnetplus", &s.BirdNETPlus.Threshold)
	reset("bsgbat", &s.BSGBat.Threshold)
}

// normalizeBSGBatStep resolves an unset bsgbat.stepframes (0) to the default and
// repairs an out-of-range value to it with a warning, for the same reason as
// normalizeModelThresholds: ValidateSettings is fatal on Load, so a bad value
// must not stop boot. The settings API path does not run this pass and rejects
// the value instead.
func (s *Settings) normalizeBSGBatStep() {
	frames := s.BSGBat.StepFrames
	switch {
	case frames == 0:
		s.BSGBat.StepFrames = DefaultBSGBatStepFrames
	case !ValidBSGBatStepFrames(frames):
		s.recordValidationWarning(warnComponentModels,
			"bsgbat stepframes %d is outside [%d, %d]; using the default %d (set a value in range to use it)",
			frames, MinBSGBatStepFrames, MaxBSGBatStepFrames, DefaultBSGBatStepFrames)
		s.BSGBat.StepFrames = DefaultBSGBatStepFrames
	}
}

// normalizeAlternateMinConfidence repairs an invalid birdnet.alternateminconfidence
// on load, recording a warning, for the same reason as normalizeModelThresholds:
// ValidateSettings is fatal on Load and the value is not editable in the web UI.
// NaN and Inf revert to the default first (so -Inf does not read as "off"), a
// finite negative becomes 0 (off, which is what the processor already treats it
// as), and a value above 1 reverts to the default. The settings API path does not
// run this pass; it rejects the value via ValidateBirdNETSettings.
func (s *Settings) normalizeAlternateMinConfidence() {
	v := &s.BirdNET.AlternateMinConfidence
	switch {
	case math.IsNaN(*v) || math.IsInf(*v, 0):
		s.recordValidationWarning(warnComponentModels,
			"birdnet alternateminconfidence %v is not a finite number; using the default %.2f", *v, DefaultAlternateMinConfidence)
		*v = DefaultAlternateMinConfidence
	case *v < minModelThreshold:
		s.recordValidationWarning(warnComponentModels,
			"birdnet alternateminconfidence %v is negative; using 0 (store every alternate)", *v)
		*v = 0
	case *v > maxModelThreshold:
		s.recordValidationWarning(warnComponentModels,
			"birdnet alternateminconfidence %v is above %.0f; using the default %.2f", *v, maxModelThreshold, DefaultAlternateMinConfidence)
		*v = DefaultAlternateMinConfidence
	}
}

// normalizeModelConsensus repairs the model consensus rules on load, recording a
// warning for each repair, for the same reason as normalizeAlternateMinConfidence:
// ValidateSettings is fatal on Load and the rules are not editable in the web UI yet.
// Blank species and model entries are dropped, which changes no verdict because a
// blank entry never matches; a rule whose non-empty list held only blanks is dropped,
// never kept with an empty list, which would widen it to every species or any model.
// Model aliases this build does not know are kept (inert), with a warning. A rule
// that names models loses a minmodels and alleligible it cannot use; a rule with no
// models gets the default minmodels when its value is unset or out of range. The
// settings API path does not run this pass; it rejects these values via
// validateModelConsensusSettings. Warnings name a rule by its 0-based position in
// the file.
func (s *Settings) normalizeModelConsensus() {
	rules := s.Realtime.ModelConsensus.Rules
	if len(rules) == 0 {
		return
	}
	var kept []ModelConsensusRule
	for i := range rules {
		if rule, ok := s.normalizeModelConsensusRule(i, rules[i]); ok {
			kept = append(kept, rule)
		}
	}
	s.Realtime.ModelConsensus.Rules = kept
}

// normalizeModelConsensusRule repairs one rule at position i and reports whether to
// keep it.
func (s *Settings) normalizeModelConsensusRule(i int, rule ModelConsensusRule) (ModelConsensusRule, bool) {
	species := dropBlankEntries(rule.Species)
	if len(rule.Species) > 0 && len(species) == 0 {
		s.recordValidationWarning(warnComponentRealtime,
			"model consensus rules[%d] lists only blank species; it matched nothing and is ignored", i)
		return rule, false
	}
	models := dropBlankEntries(rule.Models)
	if len(rule.Models) > 0 && len(models) == 0 {
		s.recordValidationWarning(warnComponentRealtime,
			"model consensus rules[%d] lists only blank models; it is ignored", i)
		return rule, false
	}
	rule.Species = species
	rule.Models = models

	for _, alias := range rule.Models {
		if !ValidAudioModels[strings.ToLower(alias)] {
			s.recordValidationWarning(warnComponentRealtime,
				"model consensus rules[%d] model %q is not a known model ID; it is ignored", i, alias)
		}
	}

	if len(rule.Models) > 0 {
		if rule.MinModels != 0 || rule.AllEligible {
			s.recordValidationWarning(warnComponentRealtime,
				"model consensus rules[%d] names models, so minmodels and alleligible do not apply; they are cleared", i)
			rule.MinModels = 0
			rule.AllEligible = false
		}
		return rule, true
	}
	switch {
	case rule.MinModels == 0:
		s.recordValidationWarning(warnComponentRealtime,
			"model consensus rules[%d] minmodels is not set; using the default %d", i, DefaultModelConsensusMinModels)
		rule.MinModels = DefaultModelConsensusMinModels
	case !validModelConsensusMinModels(rule.MinModels):
		s.recordValidationWarning(warnComponentRealtime,
			"model consensus rules[%d] minmodels %d is outside %d to %d; using the default %d",
			i, rule.MinModels, MinModelConsensusMinModels, MaxModelConsensusMinModels, DefaultModelConsensusMinModels)
		rule.MinModels = DefaultModelConsensusMinModels
	}
	return rule, true
}

// dropBlankEntries returns the entries of in that are not blank (empty or only
// whitespace), as written. A nil, empty or all-blank in returns nil.
func dropBlankEntries(in []string) []string {
	var kept []string
	for _, e := range in {
		if strings.TrimSpace(e) != "" {
			kept = append(kept, e)
		}
	}
	return kept
}

// normalizeProfiling zeroes negative pprof sampling rates on load. A negative rate
// is a value the runtime already ignores: ResolvedBlockRate and
// ResolvedMutexFraction treat any value <= 0 as "off", so a stored negative is
// inert. Following the file policy for values the runtime ignores (rule 3),
// normalize it to the 0 it effectively means, recording a warning, rather than
// refusing to boot over it. The settings API still rejects a negative outright via
// validateProfilingSettings, because there the operator can act on the error; this
// pass runs only on Load.
func (s *Settings) normalizeProfiling() {
	p := &s.Diagnostics.Profiling
	if p.BlockRate < 0 {
		s.recordValidationWarning(warnComponentDiagnostics,
			"profiling block rate %d is negative and does nothing; using 0 (disabled)", p.BlockRate)
		p.BlockRate = 0
	}
	if p.MutexFraction < 0 {
		s.recordValidationWarning(warnComponentDiagnostics,
			"profiling mutex fraction %d is negative and does nothing; using 0 (disabled)", p.MutexFraction)
		p.MutexFraction = 0
	}
}

// normalizeOAuthProviders disables OAuth providers that cannot authenticate anyone.
//
// A provider that keeps its credentials but has no redirect URL to come back to is
// not handled here: validateOAuthRedirects rejects it outright, because it forces
// authentication on while making sign-in impossible.
//
// Disabling is limited to providers the runtime already refuses to use:
// GetEnabledOAuthProviders and initializeProviders both require a non-empty
// clientId and clientSecret, so clearing Enabled on such an entry changes nothing
// about which requests are authenticated - it only makes the stored state honest.
// A provider that does have credentials is never disabled here, however broken the
// rest of its configuration: it counts towards IsAuthenticationEnabled, so turning
// it off would drop authentication from a server the operator meant to protect.
//
// That includes an entry whose provider ID is blank or unknown: it is kept as it
// is and only warned about, because no sign-in can use it yet, while enabled with
// credentials it still makes authentication required. The PUT and PATCH settings
// handlers refuse to save such an entry (ValidateOAuthProviderIDs), so the warning
// is the way to learn that the file needs fixing.
func (s *Settings) normalizeOAuthProviders() {
	sec := &s.Security

	for i := range sec.OAuthProviders {
		p := &sec.OAuthProviders[i]
		if !IsKnownOAuthProviderID(NormalizeOAuthProviderID(p.Provider)) {
			s.recordValidationWarning(warnComponentSecurity,
				"security.oauthProviders[%d] has provider %q, which is not a supported provider (supported: %s); the entry is kept, and while it is enabled with credentials it still requires sign-in although nobody can sign in with it. Remove it or correct provider",
				i, p.Provider, strings.Join(KnownOAuthProviderIDs(), ", "))
		}
		if !p.Enabled {
			continue
		}

		if p.ClientID == "" || p.ClientSecret == "" {
			p.Enabled = false
			s.recordValidationWarning(warnComponentSecurity,
				"OAuth provider %q is enabled but has no clientId/clientSecret, so it cannot sign anyone in; disabling it (set security.oauthProviders[].clientId and clientSecret to use it)",
				p.Provider)
			continue
		}

		// Credentials are present, so the provider stays enabled and authentication
		// stays required. A provider in that state with no usable redirect URL is
		// left to validateOAuthRedirects, which is fatal: warning here instead would
		// boot an instance that requires a sign-in nobody can complete, and put the
		// warning behind the login that cannot complete.
	}

	// The deprecated googleAuth/githubAuth/microsoftAuth blocks are migrated into
	// OAuthProviders on load, and MigrateOAuthConfig skips the whole migration when
	// that array already has entries, while migrateLegacyProvider skips an
	// individual block with no clientId. A block that did not become an array entry
	// is therefore inert: no code outside migration uses these fields to
	// authenticate anyone, and the remaining readers only redact their secrets. Say
	// so rather than rejecting the file.
	legacy := []struct {
		key      string
		name     string
		provider SocialProvider
	}{
		{"security.googleauth", OAuthProviderGoogle, sec.GoogleAuth},
		{"security.githubauth", OAuthProviderGitHub, sec.GithubAuth},
		{"security.microsoftauth", OAuthProviderMicrosoft, sec.MicrosoftAuth},
	}
	for _, l := range legacy {
		if !l.provider.Enabled {
			continue
		}
		migrated := slices.ContainsFunc(sec.OAuthProviders, func(p OAuthProviderConfig) bool {
			return p.Provider == l.name
		})
		if !migrated {
			s.recordValidationWarning(warnComponentSecurity,
				"%s is enabled but was not migrated into security.oauthProviders, so it signs nobody in; configure the provider under security.oauthProviders instead",
				l.key)
		}
	}
}

// normalizeQuietHours disables quiet hours blocks that cannot produce a window.
//
// The scheduler already treats them as "not quiet": isInQuietHours returns false
// for an unknown mode and for an unparsable HH:MM. Solar mode with an unrecognised
// event is the exception that makes disabling better than tolerating - there
// getSolarEventTime returns the zero time, which would silence audio around
// midnight rather than around the intended sun event.
//
// Offsets outside the supported range are deliberately left to the fatal
// validator: zero is a valid offset, so an out-of-range value was typed on purpose
// and it does shift a real window.
func (s *Settings) normalizeQuietHours() {
	audio := &s.Realtime.Audio

	s.normalizeQuietHoursBlock(&audio.QuietHours, "realtime.audio.quietHours")
	for i := range audio.Sources {
		s.normalizeQuietHoursBlock(&audio.Sources[i].QuietHours,
			fmt.Sprintf("audio source %q quiet hours", audio.Sources[i].Name))
	}
	for i, stream := range s.Realtime.RTSP.AllStreams() {
		s.normalizeQuietHoursBlock(&stream.QuietHours,
			fmt.Sprintf("stream %d (%q) quiet hours", i+1, stream.Name))
	}
}

// normalizeQuietHoursBlock disables one quiet hours configuration when it is
// enabled but incomplete, describing it with the given config path.
func (s *Settings) normalizeQuietHoursBlock(qh *QuietHoursConfig, context string) {
	if !qh.Enabled {
		return
	}

	disable := func(format string, args ...any) {
		qh.Enabled = false
		s.recordValidationWarning(warnComponentAudio, "%s %s", context, fmt.Sprintf(format, args...))
	}

	switch {
	case qh.Mode == "":
		disable("is enabled but no mode is set; disabling it (set mode to %q or %q to use it)",
			QuietHoursModeFixed, QuietHoursModeSolar)
	case !ValidQuietHoursModes[qh.Mode]:
		disable("is enabled with unrecognised mode %q; disabling it (valid modes are %q and %q)",
			qh.Mode, QuietHoursModeFixed, QuietHoursModeSolar)
	case qh.Mode == QuietHoursModeFixed && !isValidClockTime(qh.StartTime):
		disable("is enabled but its start time %q is not HH:MM; disabling it", qh.StartTime)
	case qh.Mode == QuietHoursModeFixed && !isValidClockTime(qh.EndTime):
		disable("is enabled but its end time %q is not HH:MM; disabling it", qh.EndTime)
	case qh.Mode == QuietHoursModeSolar && !ValidSolarEvents[qh.StartEvent]:
		disable("is enabled but its start event %q is not %q or %q; disabling it",
			qh.StartEvent, SolarEventSunrise, SolarEventSunset)
	case qh.Mode == QuietHoursModeSolar && !ValidSolarEvents[qh.EndEvent]:
		disable("is enabled but its end event %q is not %q or %q; disabling it",
			qh.EndEvent, SolarEventSunrise, SolarEventSunset)
	}
}

// isValidClockTime reports whether a string parses as an HH:MM clock time.
func isValidClockTime(value string) bool {
	_, err := time.Parse(quietHoursTimeLayout, value)
	return err == nil
}

// eqFilterUsesQ reports whether a filter type derives its coefficients from Q,
// as the equalizer library defines it. The width-based types (BandPass,
// BandReject, Peaking) take a bandwidth in Hz instead and never read Q, so a
// zero there is the normal state rather than an unfinished one. An unknown type
// uses neither.
func eqFilterUsesQ(filterType string) bool {
	t, ok := EQFilterType(filterType)
	return ok && t.UsesQ()
}

// normalizeEqualizers replaces a filter Q of exactly zero with the standard
// default. Zero is the never-written value rather than a choice, and for the
// Q-based filters it is also harmful: the equalizer library rejects a Q that is
// not positive, so a stored zero would make the builder skip the filter and the
// user's filter would silently do nothing.
//
// Two deliberate asymmetries with the validators:
//
// Filter sets are normalized whether or not the equalizer is enabled, even though
// StreamConfig.Validate and AudioSourceConfig.Validate now skip a disabled one.
// validateEQFilters demands a positive Q from every filter type, so leaving a
// stored zero in place would mean the user's later "enable" is rejected over a
// field the settings UI does not offer for the types that do not use Q (see
// eqFilterUsesQ). Nothing is warned about for a disabled
// set, though: a notification about a switched-off feature is noise.
//
// Every other invalid Q, and every invalid frequency, stays fatal. A frequency of
// zero is the sharpest case: the equalizer library rejects it, so the builder
// would skip the filter and it would silently do nothing.
func (s *Settings) normalizeEqualizers() {
	audio := &s.Realtime.Audio

	s.normalizeEQFilters(&audio.Equalizer, "realtime.audio.equalizer")
	for i := range audio.Sources {
		src := &audio.Sources[i]
		if src.Equalizer != nil {
			s.normalizeEQFilters(src.Equalizer, fmt.Sprintf("audio source %q equalizer", src.Name))
		}
	}
	for i, stream := range s.Realtime.RTSP.AllStreams() {
		if stream.Equalizer != nil {
			s.normalizeEQFilters(stream.Equalizer, fmt.Sprintf("stream %d (%q) equalizer", i+1, stream.Name))
		}
	}
}

// normalizeEQFilters applies the default Q factor to filters whose q is zero,
// reporting only the ones where Q is a setting the user could have filled in.
func (s *Settings) normalizeEQFilters(eq *EqualizerSettings, configPath string) {
	for i := range eq.Filters {
		f := &eq.Filters[i]
		if f.Q != 0 {
			continue
		}
		f.Q = DefaultEQQFactor
		if eq.Enabled && eqFilterUsesQ(f.Type) {
			s.recordValidationWarning(warnComponentAudio,
				"%s filter %d (%s) has no Q factor set; using the default %.3f",
				configPath, i+1, f.Type, DefaultEQQFactor)
		}
	}
}

// normalizeIntegrations disables integrations whose mandatory endpoint or
// credential was never filled in, and defaults the telemetry listen address.
func (s *Settings) normalizeIntegrations() {
	// BirdWeather uploads nothing without a usable station ID.
	// ValidateBirdweatherSettings rejects the same two shapes, which is what the
	// settings API should keep doing; clearing Enabled here means the load path
	// reaches that validator with the integration already switched off.
	bw := &s.Realtime.Birdweather
	if bw.Enabled {
		switch {
		case bw.ID == "":
			bw.Enabled = false
			s.recordValidationWarning(warnComponentBirdweather,
				"BirdWeather is enabled but no station ID is set; disabling uploads (set realtime.birdweather.id to use it)")
		case !birdweatherIDPattern.MatchString(bw.ID):
			bw.Enabled = false
			s.recordValidationWarning(warnComponentBirdweather,
				"BirdWeather is enabled but the station ID is not 24 alphanumeric characters; disabling uploads")
		}
	}

	// An MQTT client with no broker or no topic publishes nothing.
	mqtt := &s.Realtime.MQTT
	if mqtt.Enabled {
		switch {
		case strings.TrimSpace(mqtt.Broker) == "":
			mqtt.Enabled = false
			s.recordValidationWarning(warnComponentMQTT,
				"MQTT is enabled but no broker URL is set; disabling it (set realtime.mqtt.broker to use it)")
		case strings.TrimSpace(mqtt.Topic) == "":
			mqtt.Enabled = false
			s.recordValidationWarning(warnComponentMQTT,
				"MQTT is enabled but no topic is set; disabling it (set realtime.mqtt.topic to use it)")
		case mqtt.RetrySettings.Enabled && mqtt.RetrySettings.BackoffMultiplier == 0:
			mqtt.RetrySettings.BackoffMultiplier = DefaultRetryBackoffMultiplier
			s.recordValidationWarning(warnComponentMQTT,
				"MQTT retries are enabled but no backoff multiplier is set; using the default %.1f",
				DefaultRetryBackoffMultiplier)
		}
	}

	// An empty listen address is the never-written value and the endpoint has a
	// documented default, so bind it rather than refusing to start. Bound whether
	// or not telemetry is on, for the same reason the equalizer Q is: viper drops
	// this nested default when the parent key is present, and leaving the blank in
	// place would make a later enable from the settings UI fail on a field the
	// operator never saw. Only an enabled endpoint is worth reporting, though.
	telemetry := &s.Realtime.Telemetry
	if telemetry.Listen == "" {
		telemetry.Listen = DefaultTelemetryListen
		if telemetry.Enabled {
			s.recordValidationWarning(warnComponentTelemetry,
				"telemetry is enabled but no listen address is set; using the default %s", DefaultTelemetryListen)
		}
	}
}

// normalizeAudioExport fills in the export fields that a half-written export:
// block leaves at zero. realtime.audio.export is the section users hand-edit most,
// and viper drops a nested default whenever the parent key is present but the child
// is not, so an unfinished edit here is the likeliest way to meet this whole class
// of failure.
//
// A blank lossy bitrate is not repaired here: it is healed and persisted by
// migrateEmptyLossyExportBitrate in Load (before this pass), so the fix reaches
// disk and the warning fires at most once instead of on every load.
func (s *Settings) normalizeAudioExport() {
	export := &s.Realtime.Audio.Export
	if !export.Enabled {
		return
	}

	if export.Length == 0 {
		export.Length = DefaultAudioExportLength
		s.recordValidationWarning(warnComponentAudio,
			"audio export is enabled but no clip length is set; using the default %d seconds",
			DefaultAudioExportLength)
	}

	// Only targetLufs needs this: zero is outside its supported range, while zero
	// is a legal true peak and a legal loudness range.
	if export.Normalization.Enabled && export.Normalization.TargetLUFS == 0 {
		export.Normalization.TargetLUFS = DefaultNormalizationTargetLUFS
		s.recordValidationWarning(warnComponentAudio,
			"audio normalization is enabled but no target loudness is set; using the default %.1f LUFS",
			DefaultNormalizationTargetLUFS)
	}
}

// normalizeRetention fills in the retention limit belonging to the selected
// policy. An empty policy already means "no cleanup", so only the two active
// policies can be left half-configured.
func (s *Settings) normalizeRetention() {
	retention := &s.Realtime.Audio.Export.Retention
	switch retention.Policy {
	case RetentionPolicyAge:
		if retention.MaxAge == "" {
			retention.MaxAge = DefaultRetentionMaxAge
			s.recordValidationWarning(warnComponentAudio,
				"age-based retention is selected but no maximum age is set; using the default %s",
				DefaultRetentionMaxAge)
		}
	case RetentionPolicyUsage:
		if retention.MaxUsage == "" {
			retention.MaxUsage = DefaultRetentionMaxUsage
			s.recordValidationWarning(warnComponentAudio,
				"usage-based retention is selected but no maximum usage is set; using the default %s",
				DefaultRetentionMaxUsage)
		}
	}
}

// normalizeNotificationProviders disables push providers that are missing the one
// field their type cannot work without. A provider that cannot deliver anything is
// exactly the case where refusing to start costs a user their detections for no
// safety gain.
func (s *Settings) normalizeNotificationProviders() {
	push := &s.Notification.Push
	if !push.Enabled {
		return
	}

	for i := range push.Providers {
		p := &push.Providers[i]
		if !p.Enabled {
			continue
		}

		disable := func(format string, args ...any) {
			p.Enabled = false
			s.recordValidationWarning(warnComponentNotification,
				"push provider %q %s", p.Name, fmt.Sprintf(format, args...))
		}

		if reason := pushProviderProblem(p); reason != "" {
			disable("%s; disabling it", reason)
			continue
		}
		if strings.EqualFold(p.Type, pushProviderWebhook) {
			s.normalizeWebhookProvider(p, disable)
		}
	}
}

// normalizeWebhookProvider disables a webhook provider whose endpoint has no URL to
// post to, or declares an auth scheme without the credential it needs. Sending the
// request unauthenticated, or to nowhere, is not an option, so the provider is
// switched off and reported. The zero-endpoints case is handled by
// pushProviderProblem alongside the other per-type requirements.
func (s *Settings) normalizeWebhookProvider(p *PushProviderConfig, disable func(string, ...any)) {
	for i := range p.Endpoints {
		endpoint := &p.Endpoints[i]
		// 1-based to match the stream and filter warnings, and to match how an
		// operator counts the entries in their YAML list.
		if strings.TrimSpace(endpoint.URL) == "" {
			disable("endpoint %d has no URL; disabling the provider", i+1)
			return
		}
		if reason := missingWebhookAuthSecret(&endpoint.Auth); reason != "" {
			disable("endpoint %d cannot authenticate: %s; disabling the provider", i+1, reason)
			return
		}
	}
}

// pushProviderProblem returns a description of the field a push provider's type
// cannot work without and does not have, or "" when the provider is configured. It
// is the single definition of "configured enough to deliver", shared by the fatal
// validator and by the normalization pass that switches an unusable provider off.
func pushProviderProblem(p *PushProviderConfig) string {
	switch strings.ToLower(p.Type) {
	case "":
		return "has no type set; set type to script, shoutrrr, or webhook"
	case pushProviderScript:
		if strings.TrimSpace(p.Command) == "" {
			return "is a script provider with no command"
		}
	case pushProviderShoutrrr:
		if len(p.URLs) == 0 {
			return "is a shoutrrr provider with no URLs"
		}
	case pushProviderWebhook:
		if len(p.Endpoints) == 0 {
			return "is a webhook provider with no endpoints"
		}
	default:
		return fmt.Sprintf("has unknown type %q", p.Type)
	}
	return ""
}

// missingWebhookAuthSecret returns a description of why an endpoint's auth
// configuration cannot be used, or "" when it can. An unrecognised auth type counts:
// the sender rejects it outright (see push_webhook.go), so the endpoint is dead in
// the same way a provider with an unrecognised type is, and the file's policy on
// values the runtime already ignores applies to both.
func missingWebhookAuthSecret(auth *WebhookAuthConfig) string {
	blank := func(values ...string) bool {
		for _, v := range values {
			if strings.TrimSpace(v) != "" {
				return false
			}
		}
		return true
	}

	switch strings.ToLower(auth.Type) {
	case webhookAuthBearer:
		if blank(auth.Token, auth.TokenFile) {
			return "no token or token_file is set"
		}
	case webhookAuthBasic:
		if blank(auth.User, auth.UserFile) {
			return "no user or user_file is set"
		}
		if blank(auth.Pass, auth.PassFile) {
			return "no pass or pass_file is set"
		}
	case webhookAuthCustom:
		if blank(auth.Header) {
			return "no header is set"
		}
		if blank(auth.Value, auth.ValueFile) {
			return "no value or value_file is set"
		}
	case "", webhookAuthNone:
		// No credential to check.
	default:
		return "its auth type is not one of bearer, basic, custom or none"
	}
	return ""
}

// normalizeRealtimeFeatures applies the documented default to enabled features
// whose interval or window was left at zero. Zero never means "immediately" or
// "no window" for any of these, it means the key was never written, so the
// alternative to defaulting is refusing to start over a field the user never saw.
// Non-zero values outside the supported range are left to the fatal validators.
func (s *Settings) normalizeRealtimeFeatures() {
	if sl := &s.Realtime.Audio.SoundLevel; sl.Enabled && sl.Interval == 0 {
		sl.Interval = DefaultSoundLevelInterval
		s.recordValidationWarning(warnComponentAudio,
			"sound level monitoring is enabled but no interval is set; using the default %d seconds",
			DefaultSoundLevelInterval)
	}

	if dt := &s.Realtime.DynamicThreshold; dt.Enabled && dt.ValidHours == 0 {
		dt.ValidHours = DefaultDynamicThresholdValidHours
		s.recordValidationWarning(warnComponentRealtime,
			"dynamic threshold is enabled but validHours is not set; using the default %d hours",
			DefaultDynamicThresholdValidHours)
	}

	// An enabled rarity filter with no bands cannot raise any confirmation count, so
	// it is switched off the way the runtime already treats it. Out-of-range band
	// values are left for the validator, since those do change what is computed.
	if rf := &s.Realtime.RarityFilter; rf.Enabled && len(rf.Bands) == 0 {
		rf.Enabled = false
		s.recordValidationWarning(warnComponentRealtime,
			"rarity filter is enabled but has no bands; disabling it (add at least one band to use it)")
	}
}

// normalizeSpeciesTracking applies the documented defaults to the species tracking
// windows and reset dates. Split out from normalizeRealtimeFeatures so its early
// returns cannot silently skip an unrelated feature added after it.
func (s *Settings) normalizeSpeciesTracking() {
	st := &s.Realtime.SpeciesTracking
	if !st.Enabled {
		return
	}
	if st.NewSpeciesWindowDays == 0 {
		st.NewSpeciesWindowDays = DefaultNewSpeciesWindowDays
		s.recordValidationWarning(warnComponentRealtime,
			"species tracking is enabled but no new-species window is set; using the default %d days",
			DefaultNewSpeciesWindowDays)
	}
	if st.SyncIntervalMinutes == 0 {
		st.SyncIntervalMinutes = DefaultSpeciesSyncIntervalMinutes
		s.recordValidationWarning(warnComponentRealtime,
			"species tracking is enabled but no sync interval is set; using the default %d minutes",
			DefaultSpeciesSyncIntervalMinutes)
	}

	// The month and the day are defaulted independently. Filling in both whenever
	// the month is missing would discard a reset day the user did write, which is
	// the one thing this whole pass exists not to do.
	if yt := &st.YearlyTracking; yt.Enabled {
		if yt.ResetMonth == 0 {
			yt.ResetMonth = DefaultYearlyTrackingResetMonth
			s.recordValidationWarning(warnComponentRealtime,
				"yearly tracking is enabled but no reset month is set; using month %d",
				DefaultYearlyTrackingResetMonth)
		}
		if yt.ResetDay == 0 {
			yt.ResetDay = DefaultYearlyTrackingResetDay
			s.recordValidationWarning(warnComponentRealtime,
				"yearly tracking is enabled but no reset day is set; using day %d",
				DefaultYearlyTrackingResetDay)
		}
		if yt.WindowDays == 0 {
			yt.WindowDays = DefaultYearlyTrackingWindowDays
			s.recordValidationWarning(warnComponentRealtime,
				"yearly tracking is enabled but no window is set; using the default %d days",
				DefaultYearlyTrackingWindowDays)
		}
	}

	seasonal := &st.SeasonalTracking
	if !seasonal.Enabled {
		return // nothing follows; keep any new feature out of this function
	}
	// An empty season map is filled in rather than treated as a reason to switch
	// the feature off. GetDefaultSeasons is the documented default, and it is the
	// same source Load uses for the hemisphere repair it applies after validation -
	// which this state never reached before, since validateSeasonalTrackingSettings
	// rejected an empty map outright. Disabling instead would also put the feature
	// out of reach of that repair, which is gated on Enabled and LocationConfigured.
	if len(seasonal.Seasons) == 0 {
		seasonal.Seasons = GetDefaultSeasons(s.BirdNET.Latitude)
		s.recordValidationWarning(warnComponentRealtime,
			"seasonal tracking is enabled but no seasons are defined; using the defaults for the configured hemisphere")
	}
	if seasonal.WindowDays == 0 {
		seasonal.WindowDays = DefaultSeasonalTrackingWindowDays
		s.recordValidationWarning(warnComponentRealtime,
			"seasonal tracking is enabled but no window is set; using the default %d days",
			DefaultSeasonalTrackingWindowDays)
	}
}

// normalizeWebServer binds the default port when the web server is enabled with
// none set. The web UI is the recovery path for every other misconfiguration, so
// refusing to start because its own port is blank is the least useful failure the
// application can produce.
func (s *Settings) normalizeWebServer() {
	if s.WebServer.Enabled && s.WebServer.Port == "" {
		s.WebServer.Port = DefaultWebServerPort
		s.recordValidationWarning(warnComponentWebServer,
			"the web server is enabled but no port is set; using the default %s", DefaultWebServerPort)
	}
}
