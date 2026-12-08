package classifier

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/conf/conftest"
	"github.com/tphakala/birdnet-go/internal/detection"
)

// scoreForLabel returns the SpeciesScore matching label, or false if absent.
func scoreForLabel(scores []SpeciesScore, label string) (SpeciesScore, bool) {
	for _, s := range scores {
		if s.Label == label {
			return s, true
		}
	}
	return SpeciesScore{}, false
}

// hasScientificName reports whether any score's scientific name matches sci
// (case-insensitive). Used to assert deduplication by scientific name across
// the geomodel ("ScientificName_CommonName") and Perch (scientific-name-only)
// label conventions.
func hasScientificName(scores []SpeciesScore, sci string) bool {
	for _, s := range scores {
		// Compare case-insensitively to match the production dedup, which keys
		// on the lowercased scientific name.
		if strings.EqualFold(detection.ExtractScientificName(s.Label), sci) {
			return true
		}
	}
	return false
}

// buildAllSpeciesOrchestrator wires a primary BirdNET whose range filter is the
// supplied universal predictor plus a single non-primary model returning the
// given labels. The primary is excluded from the non-primary loop by its ID.
func buildAllSpeciesOrchestrator(t *testing.T, settings *conf.Settings, rf *fakeUniversalRangeFilter, nonPrimaryID string, nonPrimaryLabels []string) *Orchestrator {
	t.Helper()

	const primaryID = RegistryIDBirdNETV24

	bn := &BirdNET{
		Settings: settings,
	}
	bn.ModelInfo.ID = primaryID

	nonPrimary := &mockModelInstance{
		id:     nonPrimaryID,
		labels: nonPrimaryLabels,
	}

	o := &Orchestrator{
		Settings: settings,
		models: map[string]*modelEntry{
			primaryID:    {instance: bn},
			nonPrimaryID: {instance: nonPrimary},
		},
	}
	o.settingsAtomic.Store(settings)
	o.rangeFilter = newTestRangeFilterService(rf)
	// Publish the participant snapshot the way a production reload does, so the shared
	// display/gate helper (which reads state.participants, not the live model map) sees
	// both classifiers. Anchored on v2.4 with a universal backend loaded.
	o.rangeFilter.state.Store(&rangeFilterState{
		backend:       rf,
		kind:          rfKindGeomodelV3,
		participants:  []participantLabels{{id: primaryID, labels: settings.BirdNET.Labels}, {id: nonPrimaryID, labels: nonPrimaryLabels}},
		anchoredOnV24: true,
		coveredLabels: settings.BirdNET.Labels,
		generation:    1,
	})
	return o
}

// universalSettings returns settings configured so the primary routes through
// the universal geomodel path in getProbableSpecies.
func universalSettings(t *testing.T) *conf.Settings {
	t.Helper()
	settings := conftest.GetTestSettings()
	settings.BirdNET.Latitude = 60.0
	settings.BirdNET.Longitude = 25.0
	settings.BirdNET.LocationConfigured = true
	settings.BirdNET.RangeFilter.Threshold = 0.01
	return settings
}

// TestGetAllProbableSpecies_GeomodelCoveredBelowThreshold is the regression
// guard for issue #3250: a non-primary species the geomodel knows about but
// that is below the range-filter threshold must NOT be re-added at 1.0. This
// is the bug that ballooned the active species count.
func TestGetAllProbableSpecies_GeomodelCoveredBelowThreshold(t *testing.T) {
	settings := universalSettings(t)
	settings.BirdNET.RangeFilter.PassUnmappedSpecies = true

	// Geomodel knows both species (geoCovered), but only Turdus merula is above
	// the threshold (returned by PredictSpeciesScores).
	rf := &fakeUniversalRangeFilter{
		geoLabels: []string{
			"Turdus merula_Common Blackbird",
			"Parus major_Great Tit",
		},
		scores: []SpeciesScore{
			{Score: 0.9, Label: "Turdus merula_Common Blackbird"},
		},
		rawScores: []float32{0.9, 0.0},
	}

	// Perch (non-primary) emits scientific-name-only labels. Parus major is
	// geomodel-covered-but-below-threshold and must be skipped.
	o := buildAllSpeciesOrchestrator(t, settings, rf, "Perch_V2",
		[]string{"Turdus merula", "Parus major"})

	scores, err := o.GetAllProbableSpeciesWithSettings(time.Now(), 0, settings)
	require.NoError(t, err)

	// Turdus merula is present once (via the primary, ScientificName_CommonName).
	assert.True(t, hasScientificName(scores, "Turdus merula"),
		"above-threshold species should be present from primary")
	// Parus major is geomodel-covered but below threshold: range filter excludes
	// it, so it must NOT appear from the non-primary at all.
	assert.False(t, hasScientificName(scores, "Parus major"),
		"geomodel-covered, below-threshold species must not be re-added (regression #3250)")
}

// TestGetAllProbableSpecies_NoDuplicateByScientificName verifies that a
// non-primary species already present via the primary (as
// ScientificName_CommonName) is not duplicated when the non-primary emits the
// scientific name only.
func TestGetAllProbableSpecies_NoDuplicateByScientificName(t *testing.T) {
	settings := universalSettings(t)
	settings.BirdNET.RangeFilter.PassUnmappedSpecies = true

	rf := &fakeUniversalRangeFilter{
		geoLabels: []string{"Turdus merula_Common Blackbird"},
		scores: []SpeciesScore{
			{Score: 0.9, Label: "Turdus merula_Common Blackbird"},
		},
		rawScores: []float32{0.9},
	}

	o := buildAllSpeciesOrchestrator(t, settings, rf, "Perch_V2",
		[]string{"Turdus merula"})

	scores, err := o.GetAllProbableSpeciesWithSettings(time.Now(), 0, settings)
	require.NoError(t, err)

	count := 0
	for _, s := range scores {
		if detection.ExtractScientificName(s.Label) == "Turdus merula" {
			count++
		}
	}
	assert.Equal(t, 1, count, "species present via primary must not be duplicated by the non-primary")
}

// TestGetAllProbableSpecies_UnmappedPassThrough verifies that a non-primary
// species the geomodel does not know about is passed through at score 1.0 when
// PassUnmappedSpecies is enabled.
func TestGetAllProbableSpecies_UnmappedPassThrough(t *testing.T) {
	settings := universalSettings(t)
	settings.BirdNET.RangeFilter.PassUnmappedSpecies = true

	rf := &fakeUniversalRangeFilter{
		geoLabels: []string{"Turdus merula_Common Blackbird"},
		scores: []SpeciesScore{
			{Score: 0.9, Label: "Turdus merula_Common Blackbird"},
		},
		rawScores: []float32{0.9},
	}

	// Aratinga is not in the geomodel at all (unmapped).
	o := buildAllSpeciesOrchestrator(t, settings, rf, "Perch_V2",
		[]string{"Aratinga solstitialis"})

	scores, err := o.GetAllProbableSpeciesWithSettings(time.Now(), 0, settings)
	require.NoError(t, err)

	got, ok := scoreForLabel(scores, "Aratinga solstitialis")
	require.True(t, ok, "geomodel-unmapped species should be added when PassUnmappedSpecies is true")
	assert.InDelta(t, 1.0, got.Score, 0.0001, "pass-through species must be scored 1.0")
}

// TestGetAllProbableSpecies_UnmappedBlockedWhenDisabled verifies that a
// geomodel-unmapped non-primary species is NOT added when PassUnmappedSpecies
// is disabled.
func TestGetAllProbableSpecies_UnmappedBlockedWhenDisabled(t *testing.T) {
	settings := universalSettings(t)
	settings.BirdNET.RangeFilter.PassUnmappedSpecies = false

	rf := &fakeUniversalRangeFilter{
		geoLabels: []string{"Turdus merula_Common Blackbird"},
		scores: []SpeciesScore{
			{Score: 0.9, Label: "Turdus merula_Common Blackbird"},
		},
		rawScores: []float32{0.9},
	}

	o := buildAllSpeciesOrchestrator(t, settings, rf, "Perch_V2",
		[]string{"Aratinga solstitialis"})

	scores, err := o.GetAllProbableSpeciesWithSettings(time.Now(), 0, settings)
	require.NoError(t, err)

	_, ok := scoreForLabel(scores, "Aratinga solstitialis")
	assert.False(t, ok, "geomodel-unmapped species must be blocked when PassUnmappedSpecies is false")
}

// TestGetAllProbableSpecies_ExcludeHonored verifies that an excluded species is
// never listed: neither a Perch label regardless of mapping state, nor a species
// the geomodel itself scores.
func TestGetAllProbableSpecies_ExcludeHonored(t *testing.T) {
	settings := universalSettings(t)
	settings.BirdNET.RangeFilter.PassUnmappedSpecies = true
	// Aratinga solstitialis is a Perch label (dropped by the participant
	// backfill); Parus major is scored by the geomodel (dropped by the range-filter
	// scoring call).
	settings.Realtime.Species.Exclude = []string{"Aratinga solstitialis", "Parus major"}

	rf := &fakeUniversalRangeFilter{
		geoLabels: []string{"Turdus merula_Common Blackbird", "Parus major_Great Tit"},
		scores: []SpeciesScore{
			{Score: 0.9, Label: "Turdus merula_Common Blackbird"},
			{Score: 0.8, Label: "Parus major_Great Tit"},
		},
		rawScores: []float32{0.9, 0.8},
	}

	o := buildAllSpeciesOrchestrator(t, settings, rf, "Perch_V2",
		[]string{"Aratinga solstitialis"})

	scores, err := o.GetAllProbableSpeciesWithSettings(time.Now(), 0, settings)
	require.NoError(t, err)

	_, ok := scoreForLabel(scores, "Aratinga solstitialis")
	assert.False(t, ok, "excluded species must never be added even when unmapped and pass-through is enabled")

	_, ok = scoreForLabel(scores, "Parus major_Great Tit")
	assert.False(t, ok, "an excluded species the geomodel scores must be dropped from the listing")

	_, ok = scoreForLabel(scores, "Turdus merula_Common Blackbird")
	assert.True(t, ok, "a species that is not excluded stays listed")
}

// TestGetAllProbableSpecies_NonUniversalPrimary verifies that when the primary
// has no geomodel (legacy TFLite range filter, not universal), non-primary
// labels are added at 1.0, deduped by scientific name, and exclude is honored
// without gating on PassUnmappedSpecies. This preserves prior behavior for
// multi-classifier setups that have no geomodel.
func TestGetAllProbableSpecies_NonUniversalPrimary(t *testing.T) {
	settings := universalSettings(t)
	// PassUnmappedSpecies is irrelevant on the non-universal path; set false to
	// prove the non-primary labels are still added.
	settings.BirdNET.RangeFilter.PassUnmappedSpecies = false
	settings.Realtime.Species.Exclude = []string{"Corvus corax"}
	settings.BirdNET.Labels = []string{"Turdus merula_Common Blackbird"}

	// A non-universal range filter: implements inference.RangeFilter only.
	primaryRF := &fakeRangeFilter{scores: []float32{0.9}}

	bn := &BirdNET{
		Settings: settings,
	}
	bn.ModelInfo.ID = "BirdNET_V2.4"

	nonPrimary := &mockModelInstance{
		id: "Perch_V2",
		labels: []string{
			"Turdus merula", // already present via primary (deduped by sci)
			"Parus major",   // new, should be added at 1.0
			"Corvus corax",  // excluded, must not be added
		},
	}

	o := &Orchestrator{
		Settings:    settings,
		rangeFilter: newTestRangeFilterService(primaryRF),
		models: map[string]*modelEntry{
			"BirdNET_V2.4": {instance: bn},
			"Perch_V2":     {instance: nonPrimary},
		},
	}
	// Publish the participant snapshot a reload builds; the legacy (non-universal) backend
	// has no geomodel vocabulary, so the shared helper fails the non-v2.4 participant open.
	o.rangeFilter.state.Store(&rangeFilterState{
		backend:       primaryRF,
		kind:          rfKindMDataV2,
		participants:  []participantLabels{{id: "BirdNET_V2.4", labels: settings.BirdNET.Labels}, {id: "Perch_V2", labels: nonPrimary.labels}},
		anchoredOnV24: true,
		coveredLabels: settings.BirdNET.Labels,
		generation:    1,
	})

	scores, err := o.GetAllProbableSpeciesWithSettings(time.Now(), 0, settings)
	require.NoError(t, err)

	// Parus major is new and added at 1.0.
	got, ok := scoreForLabel(scores, "Parus major")
	require.True(t, ok, "non-universal primary: new non-primary label should be added")
	assert.InDelta(t, 1.0, got.Score, 0.0001, "non-universal primary: added label scored 1.0")

	// Turdus merula present exactly once (deduped by scientific name).
	count := 0
	for _, s := range scores {
		if detection.ExtractScientificName(s.Label) == "Turdus merula" {
			count++
		}
	}
	assert.Equal(t, 1, count, "non-universal primary: species present via primary must not be duplicated")

	// Corvus corax excluded.
	assert.False(t, hasScientificName(scores, "Corvus corax"),
		"non-universal primary: excluded species must not be added")
}

// TestGetAllProbableSpecies_BatModelAlwaysActive verifies that bat-model species
// are included as always-active (score 1.0) even though the bat model is skipped
// by the range-filter loop: bats have no geomodel, so they cannot be
// location-filtered. The exclude list is still honored, and PassUnmappedSpecies
// is irrelevant to bats (they are not geomodel-mapped at all).
func TestGetAllProbableSpecies_BatModelAlwaysActive(t *testing.T) {
	settings := universalSettings(t)
	// Prove bats are added regardless of the geomodel pass-through gate.
	settings.BirdNET.RangeFilter.PassUnmappedSpecies = false
	settings.Realtime.Species.Exclude = []string{"Pipistrellus pipistrellus"}

	rf := &fakeUniversalRangeFilter{
		geoLabels: []string{"Turdus merula_Common Blackbird"},
		scores: []SpeciesScore{
			{Score: 0.9, Label: "Turdus merula_Common Blackbird"},
		},
		rawScores: []float32{0.9},
	}

	const primaryID = RegistryIDBirdNETV24
	bn := &BirdNET{
		Settings: settings,
	}
	bn.ModelInfo.ID = primaryID

	batModel := &mockModelInstance{
		id: RegistryIDBat,
		labels: []string{
			"Myotis daubentonii",        // included at 1.0
			"Pipistrellus pipistrellus", // excluded, must not appear
		},
	}

	o := &Orchestrator{
		Settings:    settings,
		rangeFilter: newTestRangeFilterService(rf),
		models: map[string]*modelEntry{
			primaryID:     {instance: bn},
			RegistryIDBat: {instance: batModel},
		},
	}

	scores, err := o.GetAllProbableSpeciesWithSettings(time.Now(), 0, settings)
	require.NoError(t, err)

	got, ok := scoreForLabel(scores, "Myotis daubentonii")
	require.True(t, ok, "bat species must be included as always-active even with PassUnmappedSpecies disabled")
	assert.InDelta(t, 1.0, got.Score, 0.0001, "bat species must be scored 1.0 (always active)")

	assert.False(t, hasScientificName(scores, "Pipistrellus pipistrellus"),
		"excluded bat species must not be added")
}

// TestGetAllProbableSpecies_SortedByScoreDescending verifies that always-active
// secondary-model species (score 1.0), which are appended after the primary's
// pre-sorted range-filtered scores, are re-sorted into the merged result so the
// full list stays ordered by score descending. Without the final re-sort a 1.0
// bat species trails behind a low-probability bird, which the CSV export and the
// range-filter test preview render in raw (unsorted) order.
func TestGetAllProbableSpecies_SortedByScoreDescending(t *testing.T) {
	settings := universalSettings(t)
	settings.BirdNET.RangeFilter.PassUnmappedSpecies = false

	// Primary returns a single low-probability bird; the bat is appended at 1.0
	// after the primary's descending sort, so an unsorted merge would place it last.
	rf := &fakeUniversalRangeFilter{
		geoLabels: []string{"Turdus merula_Common Blackbird"},
		scores: []SpeciesScore{
			{Score: 0.02, Label: "Turdus merula_Common Blackbird"},
		},
		rawScores: []float32{0.02},
	}

	const primaryID = RegistryIDBirdNETV24
	bn := &BirdNET{
		Settings: settings,
	}
	bn.ModelInfo.ID = primaryID

	batModel := &mockModelInstance{
		id:     RegistryIDBat,
		labels: []string{"Myotis daubentonii"},
	}

	o := &Orchestrator{
		Settings:    settings,
		rangeFilter: newTestRangeFilterService(rf),
		models: map[string]*modelEntry{
			primaryID:     {instance: bn},
			RegistryIDBat: {instance: batModel},
		},
	}

	scores, err := o.GetAllProbableSpeciesWithSettings(time.Now(), 0, settings)
	require.NoError(t, err)
	require.Len(t, scores, 2)

	// The always-active bat (1.0) must sort ahead of the low-probability bird (0.02).
	assert.Equal(t, "Myotis daubentonii", scores[0].Label,
		"always-active 1.0 species must sort before lower-scored birds")
	assert.InDelta(t, 1.0, scores[0].Score, 0.0001)

	// The merged list as a whole must be ordered by score descending.
	assert.True(t, sort.IsSorted(ByScore(scores)),
		"merged species list must be sorted by score descending")
}

// TestGetAllProbableSpecies_BatModelDedupedByScientificName verifies that a bat
// species already represented via another model is not duplicated by the bat
// always-active pass.
func TestGetAllProbableSpecies_BatModelDedupedByScientificName(t *testing.T) {
	settings := universalSettings(t)
	settings.BirdNET.RangeFilter.PassUnmappedSpecies = true

	rf := &fakeUniversalRangeFilter{
		geoLabels: []string{"Turdus merula_Common Blackbird"},
		scores: []SpeciesScore{
			{Score: 0.9, Label: "Turdus merula_Common Blackbird"},
		},
		rawScores: []float32{0.9},
	}

	const primaryID = RegistryIDBirdNETV24
	bn := &BirdNET{
		Settings: settings,
	}
	bn.ModelInfo.ID = primaryID

	// A non-bat secondary model emits the same scientific name (geomodel-unmapped,
	// so it passes through at 1.0); the bat model must not duplicate it.
	perch := &mockModelInstance{id: "Perch_V2", labels: []string{"Myotis daubentonii"}}
	batModel := &mockModelInstance{id: RegistryIDBat, labels: []string{"Myotis daubentonii"}}

	o := &Orchestrator{
		Settings:    settings,
		rangeFilter: newTestRangeFilterService(rf),
		models: map[string]*modelEntry{
			primaryID:     {instance: bn},
			"Perch_V2":    {instance: perch},
			RegistryIDBat: {instance: batModel},
		},
	}

	scores, err := o.GetAllProbableSpeciesWithSettings(time.Now(), 0, settings)
	require.NoError(t, err)

	count := 0
	for _, s := range scores {
		if detection.ExtractScientificName(s.Label) == "Myotis daubentonii" {
			count++
		}
	}
	assert.Equal(t, 1, count, "bat species already represented via another model must not be duplicated")
}

// TestGetAllProbableSpecies_DeterministicDedupByModelID verifies that when two
// non-primary models emit different labels for the same scientific name, the
// surviving label is deterministic: refs are sorted by model ID, so the
// lower-ID model is processed first and its label wins the scientific-name
// dedup (independent of Go's randomized map iteration order).
func TestGetAllProbableSpecies_DeterministicDedupByModelID(t *testing.T) {
	settings := universalSettings(t)
	settings.BirdNET.RangeFilter.PassUnmappedSpecies = true

	rf := &fakeUniversalRangeFilter{
		geoLabels: []string{"Turdus merula_Common Blackbird"},
		scores: []SpeciesScore{
			{Score: 0.9, Label: "Turdus merula_Common Blackbird"},
		},
		rawScores: []float32{0.9},
	}

	const primaryID = RegistryIDBirdNETV24
	bn := &BirdNET{
		Settings: settings,
	}
	bn.ModelInfo.ID = primaryID

	// Both secondary models emit the same scientific name (geomodel-unmapped, so
	// it passes through) but with different label strings. The lower model ID
	// ("aaa_model") is processed first and its label survives.
	lower := &mockModelInstance{id: "aaa_model", labels: []string{"Aratinga solstitialis"}}
	higher := &mockModelInstance{id: "zzz_model", labels: []string{"Aratinga solstitialis_Sun Parakeet"}}

	o := &Orchestrator{
		Settings:    settings,
		rangeFilter: newTestRangeFilterService(rf),
		models: map[string]*modelEntry{
			primaryID:   {instance: bn},
			"aaa_model": {instance: lower},
			"zzz_model": {instance: higher},
		},
	}
	// Publish the participant snapshot in the deterministic order a reload builds (v2.4
	// first, then byte-sorted by ID), so the lower model ID is processed first and its label
	// wins the scientific-name dedup independent of Go's randomized map iteration.
	o.rangeFilter.state.Store(&rangeFilterState{
		backend:       rf,
		kind:          rfKindGeomodelV3,
		participants:  []participantLabels{{id: primaryID, labels: settings.BirdNET.Labels}, {id: "aaa_model", labels: lower.labels}, {id: "zzz_model", labels: higher.labels}},
		anchoredOnV24: true,
		coveredLabels: settings.BirdNET.Labels,
		generation:    1,
	})

	scores, err := o.GetAllProbableSpeciesWithSettings(time.Now(), 0, settings)
	require.NoError(t, err)

	count := 0
	for _, s := range scores {
		if strings.EqualFold(detection.ExtractScientificName(s.Label), "Aratinga solstitialis") {
			count++
		}
	}
	assert.Equal(t, 1, count, "shared scientific name must appear exactly once")

	_, lowerPresent := scoreForLabel(scores, "Aratinga solstitialis")
	assert.True(t, lowerPresent, "lower model ID label must survive the scientific-name dedup")
	_, higherPresent := scoreForLabel(scores, "Aratinga solstitialis_Sun Parakeet")
	assert.False(t, higherPresent, "higher model ID label must be deduped away")
}

// TestGetAllProbableSpecies_AnyBatGroupModelAlwaysActive verifies that the
// always-active pass covers every loaded bat-group model, not only the Bat ID, and
// still skips a non-bat secondary.
func TestGetAllProbableSpecies_AnyBatGroupModelAlwaysActive(t *testing.T) {
	// Not parallel: mutates the package-global ModelRegistry.
	const otherBatID = "test-other-bat-group"
	ModelRegistry[otherBatID] = ModelInfo{ID: otherBatID, taxonGroup: TaxonGroupBat}
	t.Cleanup(func() { delete(ModelRegistry, otherBatID) })

	settings := universalSettings(t)
	settings.BirdNET.RangeFilter.PassUnmappedSpecies = false

	rf := &fakeUniversalRangeFilter{
		geoLabels: []string{"Turdus merula_Common Blackbird"},
		scores:    []SpeciesScore{{Score: 0.9, Label: "Turdus merula_Common Blackbird"}},
		rawScores: []float32{0.9},
	}

	const primaryID = RegistryIDBirdNETV24
	bn := &BirdNET{Settings: settings}
	bn.ModelInfo.ID = primaryID

	o := &Orchestrator{
		Settings:    settings,
		rangeFilter: newTestRangeFilterService(rf),
		models: map[string]*modelEntry{
			primaryID:         {instance: bn},
			RegistryIDBat:     {instance: &mockModelInstance{id: RegistryIDBat, labels: []string{"Myotis daubentonii"}}},
			otherBatID:        {instance: &mockModelInstance{id: otherBatID, labels: []string{"Nyctalus noctula"}}},
			RegistryIDPerchV2: {instance: &mockModelInstance{id: RegistryIDPerchV2, labels: []string{"Rana temporaria"}}},
		},
	}

	scores, err := o.GetAllProbableSpeciesWithSettings(time.Now(), 0, settings)
	require.NoError(t, err)

	for _, label := range []string{"Myotis daubentonii", "Nyctalus noctula"} {
		got, ok := scoreForLabel(scores, label)
		require.True(t, ok, "bat-group species %q must be included as always-active", label)
		assert.InDelta(t, 1.0, got.Score, 0.0001)
	}
	assert.False(t, hasScientificName(scores, "Rana temporaria"),
		"a non-bat secondary must not be added by the bat always-active pass")
}
