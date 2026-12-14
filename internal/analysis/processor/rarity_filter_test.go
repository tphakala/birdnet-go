package processor

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/classifier"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/detection"
)

// defaultRarityBands returns the shipped default bands.
func defaultRarityBands() []conf.RarityBand {
	return []conf.RarityBand{
		{MaxOccurrence: conf.DefaultRarityRareMaxOccurrence, MinDetections: conf.DefaultRarityRareMinDetections},
		{MaxOccurrence: conf.DefaultRarityUncommonMaxOccurrence, MinDetections: conf.DefaultRarityUncommonMinDetections},
	}
}

// TestRarityMinDetections checks that the strictest matching band sets the count and
// that invalid or missing occurrence data never raises it.
func TestRarityMinDetections(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		enabled    bool
		bands      []conf.RarityBand
		valid      bool
		occurrence float64
		want       int
	}{
		{name: "disabled", enabled: false, bands: defaultRarityBands(), valid: true, occurrence: 0.05, want: 0},
		{name: "invalid occurrence is not read as rare", enabled: true, bands: defaultRarityBands(), valid: false, occurrence: 0, want: 0},
		{name: "genuine zero is rare", enabled: true, bands: defaultRarityBands(), valid: true, occurrence: 0, want: 3},
		{name: "below rare bound", enabled: true, bands: defaultRarityBands(), valid: true, occurrence: 0.0999, want: 3},
		{name: "at rare bound falls to next band", enabled: true, bands: defaultRarityBands(), valid: true, occurrence: 0.10, want: 2},
		{name: "within uncommon band", enabled: true, bands: defaultRarityBands(), valid: true, occurrence: 0.5, want: 2},
		{name: "at top bound matches no band", enabled: true, bands: defaultRarityBands(), valid: true, occurrence: 0.90, want: 0},
		{name: "common species", enabled: true, bands: defaultRarityBands(), valid: true, occurrence: 1.0, want: 0},
		{name: "no bands", enabled: true, bands: nil, valid: true, occurrence: 0.05, want: 0},
		{name: "NaN occurrence is not read as rare", enabled: true, bands: defaultRarityBands(), valid: true, occurrence: math.NaN(), want: 0},
		{
			name:    "unsorted bands still pick the strictest match",
			enabled: true,
			bands: []conf.RarityBand{
				{MaxOccurrence: 0.90, MinDetections: 2},
				{MaxOccurrence: 0.10, MinDetections: 3},
			},
			valid:      true,
			occurrence: 0.05,
			want:       3,
		},
		// Validation accepts bands whose counts rise with the occurrence bound (only
		// the bounds must be distinct). Taking the tightest band alone would then
		// require fewer confirmations for a rarer species than for a commoner one, so
		// the strictest matching band must win instead.
		{
			name:    "non-monotonic bands do not under-filter a rare species",
			enabled: true,
			bands: []conf.RarityBand{
				{MaxOccurrence: 0.10, MinDetections: 2},
				{MaxOccurrence: 0.90, MinDetections: 5},
			},
			valid:      true,
			occurrence: 0.05,
			want:       5,
		},
		{
			name:    "non-monotonic bands keep the commoner species count",
			enabled: true,
			bands: []conf.RarityBand{
				{MaxOccurrence: 0.10, MinDetections: 2},
				{MaxOccurrence: 0.90, MinDetections: 5},
			},
			valid:      true,
			occurrence: 0.5,
			want:       5,
		},
		// ValidateSettings rejects a non-finite bound, so this only guards a
		// RarityFilterSettings built in code: occurrence >= NaN is false, so a
		// NaN-bounded band would otherwise match and apply to every species.
		{
			name:    "NaN band bound never matches",
			enabled: true,
			bands: []conf.RarityBand{
				{MaxOccurrence: math.NaN(), MinDetections: 5},
				{MaxOccurrence: 0.10, MinDetections: 3},
			},
			valid:      true,
			occurrence: 0.5,
			want:       0,
		},
		{
			name:    "NaN band bound does not mask a real band",
			enabled: true,
			bands: []conf.RarityBand{
				{MaxOccurrence: math.NaN(), MinDetections: 5},
				{MaxOccurrence: 0.10, MinDetections: 3},
			},
			valid:      true,
			occurrence: 0.05,
			want:       3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rf := &conf.RarityFilterSettings{Enabled: tt.enabled, Bands: tt.bands}
			assert.Equal(t, tt.want, rarityMinDetections(rf, tt.valid, tt.occurrence))
		})
	}
}

// TestEffectiveMinDetections checks that the rarity count only raises the false positive count and that the bat model is exempt.
func TestEffectiveMinDetections(t *testing.T) {
	t.Parallel()

	overlapOf := func(s *conf.Settings) time.Duration {
		return time.Duration(s.BirdNET.Overlap * float64(time.Second))
	}

	// The item carries the collection window a pending detection really gets: the
	// default 15s detection window, which at the 3s clip holds five analysis windows,
	// so the shipped bands stay reachable and the clamp does not bite.
	created := time.Date(2026, 5, 14, 12, 0, 0, 0, time.UTC)
	newItem := func(modelID string, occurrence float64, valid bool) *PendingDetection {
		return &PendingDetection{
			BestModelID:   modelID,
			CreatedAt:     created,
			FlushDeadline: created.Add(15 * time.Second),
			Detection: Detections{Result: detection.Result{
				Species:         detection.Species{CommonName: "Rare Bird", ScientificName: "Rarus avis"},
				Occurrence:      occurrence,
				OccurrenceValid: valid,
			}},
		}
	}

	// Level 0 (the default) gives every bird model a false positive count of 1, so any
	// rarity band (at least 1) that exceeds it is observable.
	settings := &conf.Settings{}
	settings.Realtime.RarityFilter = conf.RarityFilterSettings{Enabled: true, Bands: defaultRarityBands()}
	birdBase := MinDetectionsForModel(settings, classifier.RegistryIDBirdNETV24, overlapOf(settings))
	batBase := MinDetectionsForModel(settings, classifier.RegistryIDBat, overlapOf(settings))
	require.Less(t, birdBase, conf.DefaultRarityRareMinDetections,
		"test precondition: the rare band must exceed the false positive count")

	t.Run("rare bird raises the count", func(t *testing.T) {
		t.Parallel()
		got := effectiveMinDetections(settings, newItem(classifier.RegistryIDBirdNETV24, 0.05, true), overlapOf(settings))
		assert.Equal(t, minDetectionRequirement{
			count:         conf.DefaultRarityRareMinDetections,
			rarityApplied: true,
			bandCount:     conf.DefaultRarityRareMinDetections,
		}, got)
	})

	t.Run("common bird keeps the false positive filter count", func(t *testing.T) {
		t.Parallel()
		got := effectiveMinDetections(settings, newItem(classifier.RegistryIDBirdNETV24, 0.95, true), overlapOf(settings))
		assert.Equal(t, minDetectionRequirement{count: birdBase}, got)
	})

	t.Run("invalid occurrence keeps the false positive filter count", func(t *testing.T) {
		t.Parallel()
		got := effectiveMinDetections(settings, newItem(classifier.RegistryIDBirdNETV24, 0, false), overlapOf(settings))
		assert.Equal(t, minDetectionRequirement{count: birdBase}, got)
	})

	t.Run("force-included bird keeps the false positive filter count", func(t *testing.T) {
		t.Parallel()
		included := conf.CloneSettings(settings)
		included.Realtime.Species.Include = []string{"Rare Bird"}
		got := effectiveMinDetections(included, newItem(classifier.RegistryIDBirdNETV24, 0.05, true), overlapOf(included))
		assert.Equal(t, minDetectionRequirement{count: birdBase}, got,
			"a species the user force-included must not need extra confirmations")
	})

	// The include list is read from the flush's settings snapshot, so adding a species
	// to it applies to the detections already pending (and removing it applies again
	// just as fast): nothing about the exemption is captured when the species is
	// scored.
	t.Run("the include list is read at flush time", func(t *testing.T) {
		t.Parallel()
		item := newItem(classifier.RegistryIDBirdNETV24, 0.05, true)
		pendingSince := conf.CloneSettings(settings)
		require.True(t, effectiveMinDetections(pendingSince, item, overlapOf(pendingSince)).rarityApplied,
			"test precondition: the species is banded while it is not on the include list")

		pendingSince.Realtime.Species.Include = []string{"rarus avis"}
		got := effectiveMinDetections(pendingSince, item, overlapOf(pendingSince))
		assert.Equal(t, minDetectionRequirement{count: birdBase}, got,
			"a species force-included while its detection is pending must be exempt at the flush")
	})

	// A band may ask for more confirmations than the configured detection window can
	// produce. Requiring an unreachable count would discard every species under that
	// band instead of filtering it, so the count is capped at what the window holds.
	t.Run("an unreachable count is capped at the window", func(t *testing.T) {
		t.Parallel()
		short := conf.CloneSettings(settings)
		short.Realtime.RarityFilter.Bands = []conf.RarityBand{{MaxOccurrence: 0.10, MinDetections: 5}}

		item := newItem(classifier.RegistryIDBirdNETV24, 0.05, true)
		full := effectiveMinDetections(short, item, overlapOf(short))
		assert.Equal(t, minDetectionRequirement{count: 5, rarityApplied: true, bandCount: 5}, full,
			"this item's 15s window holds five 3s analysis windows, so five is reachable")

		// Export length 10 with a 5s precapture leaves a 5s detection window: two 3s
		// analysis windows, so at most two confirmations.
		item.FlushDeadline = item.CreatedAt.Add(5 * time.Second)
		capped := effectiveMinDetections(short, item, overlapOf(short))
		assert.Equal(t, minDetectionRequirement{count: 2, rarityApplied: true, bandCount: 5}, capped,
			"a count the window cannot reach must be capped, not left to discard every detection")
		assert.Equal(t, 5, capped.bandCount,
			"the configured band stays reported, so a capped band is visible on the flush log")
	})

	t.Run("bat model is never raised", func(t *testing.T) {
		t.Parallel()
		got := effectiveMinDetections(settings, newItem(classifier.RegistryIDBat, 0.05, true), overlapOf(settings))
		assert.Equal(t, minDetectionRequirement{count: batBase}, got)
	})

	t.Run("every bat-group model is exempt", func(t *testing.T) {
		t.Parallel()
		got := effectiveMinDetections(settings, newItem(classifier.RegistryIDBSGBat, 0.05, true), overlapOf(settings))
		assert.False(t, got.rarityApplied, "a BSG_BAT detection must not go through the rarity bands")
	})

	t.Run("never lowers a stricter false positive filter count", func(t *testing.T) {
		t.Parallel()
		strict := conf.CloneSettings(settings)
		strict.Realtime.FalsePositiveFilter.Level = 5
		strict.BirdNET.Overlap = 2.4
		strictBase := MinDetectionsForModel(strict, classifier.RegistryIDBirdNETV24, overlapOf(strict))
		require.Greater(t, strictBase, conf.DefaultRarityRareMinDetections,
			"test precondition: level 5 must exceed the rare band")

		got := effectiveMinDetections(strict, newItem(classifier.RegistryIDBirdNETV24, 0.05, true), overlapOf(strict))
		assert.Equal(t, minDetectionRequirement{
			count:     strictBase,
			bandCount: conf.DefaultRarityRareMinDetections,
		}, got)
	})
}

// TestMinDetectionRequirementDiscardReason checks the discard reason names the rarity filter only when it raised the count.
func TestMinDetectionRequirementDiscardReason(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "false positive, matched 1/2 times",
		minDetectionRequirement{count: 2}.discardReason(1))
	assert.Equal(t, "rarity filter, matched 2/3 times",
		minDetectionRequirement{count: 3, rarityApplied: true}.discardReason(2))
}

// TestShouldDiscardDetection_RarityReason checks that a detection below a count the
// rarity filter raised is discarded with the rarity reason, not as a false positive.
func TestShouldDiscardDetection_RarityReason(t *testing.T) {
	t.Parallel()

	p := &Processor{Settings: &conf.Settings{}}
	item := &PendingDetection{Count: 2, Detection: Detections{Result: detection.Result{
		Species: detection.Species{CommonName: "Rare Bird"},
	}}}

	discard, reason := p.shouldDiscardDetection(item, p.Settings, minDetectionRequirement{count: 3, rarityApplied: true}, &privacyCheck{}, nil)
	assert.True(t, discard)
	assert.Equal(t, "rarity filter, matched 2/3 times", reason)

	discard, _ = p.shouldDiscardDetection(item, p.Settings, minDetectionRequirement{count: 2, rarityApplied: true}, &privacyCheck{}, nil)
	assert.False(t, discard, "a detection that reaches the raised count is kept")
}

// TestSpeciesManuallyIncluded checks the include-list match: by common or scientific
// name, case-insensitively, and across a legacy/canonical scientific-name pair, which
// is the pair the geomodel and the classifier can label differently.
func TestSpeciesManuallyIncluded(t *testing.T) {
	t.Parallel()

	const (
		legacySci    = "Streptopelia senegalensis"
		canonicalSci = "Spilopelia senegalensis"
		commonName   = "Laughing Dove"
	)

	tests := []struct {
		name           string
		include        []string
		commonName     string
		scientificName string
		want           bool
	}{
		{name: "empty list", include: nil, commonName: commonName, scientificName: canonicalSci},
		{name: "common name", include: []string{commonName}, commonName: commonName, scientificName: canonicalSci, want: true},
		{name: "common name ignores case", include: []string{"laughing dove"}, commonName: commonName, scientificName: canonicalSci, want: true},
		{name: "scientific name", include: []string{canonicalSci}, commonName: commonName, scientificName: canonicalSci, want: true},
		{
			name:           "legacy scientific name matches the canonical detection",
			include:        []string{legacySci},
			commonName:     commonName,
			scientificName: canonicalSci,
			want:           true,
		},
		{
			name:           "canonical scientific name matches a legacy detection",
			include:        []string{canonicalSci},
			commonName:     commonName,
			scientificName: legacySci,
			want:           true,
		},
		{
			name:           "another species is not included",
			include:        []string{canonicalSci},
			commonName:     "Common Blackbird",
			scientificName: "Turdus merula",
		},
		{
			name:           "an empty entry matches nothing",
			include:        []string{""},
			commonName:     "",
			scientificName: "",
		},
		{
			name:           "a blank entry cannot claim a scientific-name-only detection",
			include:        []string{"   "},
			commonName:     "",
			scientificName: canonicalSci,
		},
		{
			// Documents the gap in the helper's doc comment: the range-filter rebuild
			// resolves an English entry through the geomodel's Scientific_English
			// labels and force-includes the species, but the detection carries the
			// localized common name, so the exemption does not reach it here.
			name:           "an english entry does not match a localized common name",
			include:        []string{commonName},
			commonName:     "Palmukyyhky",
			scientificName: canonicalSci,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want,
				speciesManuallyIncluded(tt.commonName, tt.scientificName, tt.include))
		})
	}
}

// TestReachableConfirmations checks the cap the rarity filter is held to: one
// confirmation per analysis step from the hit that created the pending detection up to
// its flush deadline, excluding a hit landing exactly on the deadline.
func TestReachableConfirmations(t *testing.T) {
	t.Parallel()

	created := time.Date(2026, 5, 14, 12, 0, 0, 0, time.UTC)
	settings := &conf.Settings{}

	tests := []struct {
		name        string
		modelID     string
		window      time.Duration
		baseOverlap time.Duration
		want        int
	}{
		{
			// realtime.audio.export.length 15 minus a 3s precapture, at the 3s clip.
			name:   "the default 12s window holds four 3s windows",
			window: 12 * time.Second,
			want:   4,
		},
		{name: "a 15s window holds five", window: 15 * time.Second, want: 5},
		{name: "a 5s window holds two", window: 5 * time.Second, want: 2},
		{name: "a 7s window holds three", window: 7 * time.Second, want: 3},
		{
			name:        "overlap shortens the step and holds more",
			window:      12 * time.Second,
			baseOverlap: 1500 * time.Millisecond,
			want:        8,
		},
		{
			// Perch derives its step from its own 5s buffer, not the 3s base clip.
			name:    "a model with its own cadence uses it",
			modelID: classifier.RegistryIDPerchV2,
			window:  12 * time.Second,
			want:    3,
		},
		{name: "no window still allows the creating hit", window: 0, want: 1},
		{name: "a negative window still allows the creating hit", window: -time.Second, want: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			modelID := tt.modelID
			if modelID == "" {
				modelID = classifier.RegistryIDBirdNETV24
			}
			item := &PendingDetection{
				BestModelID:   modelID,
				CreatedAt:     created,
				FlushDeadline: created.Add(tt.window),
			}
			assert.Equal(t, tt.want, reachableConfirmations(settings, item, tt.baseOverlap))
		})
	}
}
