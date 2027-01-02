package classifier

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/conf/conftest"
)

// A legacy/current synonym pair from the vendored OpenFauna alias map. The geomodel
// carries the current name while the BirdNET v2.4 classifier still emits the legacy
// one, which is the split that made Laughing Dove disappear under the geomodel.
const (
	aliasLegacyLabel    = "Streptopelia senegalensis_Laughing Dove"
	aliasCanonicalLabel = "Spilopelia senegalensis_Laughing Dove"
	aliasCanonicalKey   = "spilopelia senegalensis"
)

// Two species BirdNET v2.4 ships separately while the alias map maps the second onto
// the first. Any lookup keyed only on the canonical name merges them and reports one
// bird's occurrence probability for the other.
const (
	collidingLabelA = "Dicrurus adsimilis_Fork-tailed Drongo"
	collidingLabelB = "Dicrurus divaricatus_Glossy-backed Drongo"
)

// These tests read settings through BirdNET.currentSettings, which resolves via
// conf.CurrentOrFallback and therefore prefers the process-global snapshot over the
// instance's own pointer. They must publish their fixture globally and must not run in
// parallel, or a sibling test leaving a snapshot published silently supplies their
// settings instead. Go runs every serial top-level test to completion before releasing
// the paused parallel ones, so staying serial is what makes the isolation hold.
func publishTestSettings(t *testing.T, settings *conf.Settings) {
	t.Helper()
	conftest.SetTestSettings(settings)
	t.Cleanup(func() { conftest.SetTestSettings(nil) })
}

func TestBuildOccurrenceIndexAndLookup(t *testing.T) {
	scores := []SpeciesScore{
		{Label: aliasCanonicalLabel, Score: 0.4},
		{Label: "Turdus merula_Common Blackbird", Score: 0.7},
	}
	index := buildOccurrenceIndex(scores)

	tests := []struct {
		name      string
		lookup    string
		wantScore float64
		wantFound bool
	}{
		{name: "exact scientific name", lookup: aliasCanonicalLabel, wantScore: 0.4, wantFound: true},
		{name: "legacy synonym resolves to the canonical entry", lookup: aliasLegacyLabel, wantScore: 0.4, wantFound: true},
		{name: "bare scientific name", lookup: "Turdus merula", wantScore: 0.7, wantFound: true},
		{name: "case and space are normalized", lookup: "  tURdus MERula  ", wantScore: 0.7, wantFound: true},
		{name: "absent species", lookup: "Myotis brandtii", wantFound: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, found := lookupOccurrence(index, tt.lookup)
			assert.Equal(t, tt.wantFound, found)
			if tt.wantFound {
				assert.InDelta(t, tt.wantScore, got, 0.001)
			}
		})
	}
}

func TestBuildOccurrenceIndex_IgnoresSyntheticOverrideScores(t *testing.T) {
	scores := []SpeciesScore{
		{Label: aliasLegacyLabel, Score: 1.0, IsSyntheticOverride: true},
		{Label: aliasCanonicalLabel, Score: 0.4},
	}
	index := buildOccurrenceIndex(scores)

	got, found := lookupOccurrence(index, aliasLegacyLabel)
	require.True(t, found)
	assert.InDelta(t, 0.4, got, 0.001,
		"legacy alias must resolve to the native geomodel probability, not the override sentinel")
}

// TestBuildOccurrenceIndex_CollidingSpeciesKeepOwnScores guards the defect that an
// earlier revision of this code shipped: keying the occurrence cache on the canonical
// name alone merged Dicrurus adsimilis and D. divaricatus, so both reported whichever
// score the map happened to write last, and the cached and uncached paths disagreed
// about which one that was.
func TestBuildOccurrenceIndex_CollidingSpeciesKeepOwnScores(t *testing.T) {
	require.Equal(t, canonicalSpeciesKey(collidingLabelA), canonicalSpeciesKey(collidingLabelB),
		"fixture is only meaningful while the alias map still merges these two species")

	// Descending by score, as getProbableSpecies returns it.
	index := buildOccurrenceIndex([]SpeciesScore{
		{Label: collidingLabelA, Score: 0.9},
		{Label: collidingLabelB, Score: 0.1},
	})

	gotA, foundA := lookupOccurrence(index, collidingLabelA)
	require.True(t, foundA)
	assert.InDelta(t, 0.9, gotA, 0.001, "exact name must win over the alias collapse")

	gotB, foundB := lookupOccurrence(index, collidingLabelB)
	require.True(t, foundB)
	assert.InDelta(t, 0.1, gotB, 0.001, "the merged species must keep its own score")
}

// newAliasedGeomodelBirdNET builds a primary model whose classifier labels use the
// legacy synonym while the geomodel labels use the current name, the configuration
// that separates the occurrence cache's keys from the caller's lookup key. Each
// configure function runs before the settings are published, so a caller can shape the
// fixture without writing to the snapshot afterwards: a published snapshot is
// read-only, and replacing it would make the range filter rebuild.
func newAliasedGeomodelBirdNET(t *testing.T, geoScore float32, configure ...func(*conf.Settings)) (*Orchestrator, *fakeRangeFilter) {
	t.Helper()

	classifierLabels := []string{aliasLegacyLabel, "Turdus merula_Common Blackbird"}
	geomodelLabels := []string{aliasCanonicalLabel, "Turdus merula_Amsel"}

	settings := &conf.Settings{}
	settings.BirdNET.Labels = classifierLabels
	settings.BirdNET.LocationConfigured = true
	settings.BirdNET.Latitude = 60.1
	settings.BirdNET.Longitude = 24.9
	settings.BirdNET.RangeFilter.Model = conf.RangeFilterModelV3
	settings.BirdNET.RangeFilter.Threshold = 0.01
	for _, configure := range configure {
		configure(settings)
	}
	publishTestSettings(t, settings)

	inner := &fakeRangeFilter{scores: []float32{geoScore, geoScore}}
	mapped := newMappedRangeFilter(inner, classifierLabels, geomodelLabels, 0.0)

	bn := &BirdNET{
		Settings:  settings,
		ModelInfo: ModelInfo{ID: RegistryIDBirdNETV3, Name: ModelNameBirdNETv30},
	}
	bn.settingsAtomic.Store(settings)
	o := &Orchestrator{
		Settings:    settings,
		models:      map[string]*modelEntry{RegistryIDBirdNETV24: {instance: bn}},
		rangeFilter: newTestRangeFilterService(mapped),
	}
	o.settingsAtomic.Store(settings)
	// Publish the covered-label space a real reload records, so GetRarityContext (which
	// reports ClassifierLabels from the built-over coveredLabels) sees the classifier
	// vocabulary rather than an empty set.
	o.rangeFilter.state.Store(&rangeFilterState{
		backend:       mapped,
		kind:          rfKindGeomodelV3,
		coveredLabels: classifierLabels,
		participants:  []participantLabels{{id: RegistryIDBirdNETV24, labels: classifierLabels}},
		anchoredOnV24: true,
		generation:    1,
	})
	t.Cleanup(o.Delete)

	return o, inner
}

// TestGetSpeciesOccurrenceAtTime_AliasHitsCache guards the split that made the
// occurrence cache useless for taxonomic synonyms. The universal geomodel path labels
// its scores with geomodel names, so a cache keyed on the raw name alone never matched
// a caller passing the classifier's legacy name: every lookup missed, fell through to a
// full probable-species recomputation on the per-detection path, and then still returned
// 0.0 because the fallback scan compared raw names too.
func TestGetSpeciesOccurrenceAtTime_AliasHitsCache(t *testing.T) {
	const wantScore = 0.42
	o, inner := newAliasedGeomodelBirdNET(t, wantScore)
	at := time.Date(2026, 5, 14, 12, 0, 0, 0, time.Local)

	got, valid := o.GetSpeciesOccurrenceAtTime(aliasLegacyLabel, at)
	assert.InDelta(t, wantScore, got, 0.001,
		"legacy classifier label must resolve to the geomodel's canonical score")
	assert.True(t, valid, "a cached geomodel score is a genuine prediction")
	require.Equal(t, 1, inner.calls,
		"first lookup should populate the cache and answer from it, not also run the fallback")

	got, valid = o.GetSpeciesOccurrenceAtTime(aliasLegacyLabel, at)
	assert.InDelta(t, wantScore, got, 0.001)
	assert.True(t, valid)
	assert.Equal(t, 1, inner.calls, "second lookup must be served entirely from cache")
}

// TestGetSpeciesOccurrenceAtTime_CanonicalNameAlsoResolves covers the other direction:
// detections are normalized to the canonical name before storage, so the canonical name
// must resolve against a classifier whose labels are still legacy.
func TestGetSpeciesOccurrenceAtTime_CanonicalNameAlsoResolves(t *testing.T) {
	const wantScore = 0.42
	o, _ := newAliasedGeomodelBirdNET(t, wantScore)
	at := time.Date(2026, 5, 14, 12, 0, 0, 0, time.Local)

	got, valid := o.GetSpeciesOccurrenceAtTime(aliasCanonicalLabel, at)
	assert.InDelta(t, wantScore, got, 0.001)
	assert.True(t, valid)
}

// TestGetSpeciesOccurrenceAtTime_UnknownSpecies covers a species the geomodel cannot
// score. The index is built over the whole geomodel vocabulary, so its absence there is
// authoritative and must be answered from that one prediction: an earlier revision ran
// a second, full recomputation that could only miss again, once per detection.
func TestGetSpeciesOccurrenceAtTime_UnknownSpecies(t *testing.T) {
	o, inner := newAliasedGeomodelBirdNET(t, 0.42)
	at := time.Date(2026, 5, 14, 12, 0, 0, 0, time.Local)

	got, valid := o.GetSpeciesOccurrenceAtTime("Myotis brandtii_Brandt's Bat", at)
	assert.InDelta(t, 0.0, got, 0.001, "a species the range filter cannot score has no occurrence")
	assert.False(t, valid, "a species missing from the prediction has no genuine score")
	assert.Equal(t, 1, inner.calls,
		"a species absent from the index must not trigger a second prediction")

	_, _ = o.GetSpeciesOccurrenceAtTime("Myotis brandtii_Brandt's Bat", at)
	assert.Equal(t, 1, inner.calls, "the repeat lookup must be served from the cached index")
}

// TestGetSpeciesOccurrenceAtTime_InvalidWithoutGenuinePrediction guards the #3935
// distinction for the per-detection score: the synthetic zero returned when no location
// is configured or no backend is loaded must be reported as not valid, so the rarity
// filter never reads it as "extremely rare".
func TestGetSpeciesOccurrenceAtTime_InvalidWithoutGenuinePrediction(t *testing.T) {
	at := time.Date(2026, 5, 14, 12, 0, 0, 0, time.Local)

	t.Run("no_location", func(t *testing.T) {
		o, _ := newAliasedGeomodelBirdNET(t, 0.42)
		noLocation := conf.CloneSettings(o.CurrentSettings())
		noLocation.BirdNET.LocationConfigured = false

		got, valid := o.rangeFilter.occurrenceAtTime(aliasLegacyLabel, at, noLocation)
		assert.Zero(t, got)
		assert.False(t, valid, "no location configured must not yield a valid score")
	})

	t.Run("cache_miss_never_caches_fail_open_scores", func(t *testing.T) {
		o, _ := newAliasedGeomodelBirdNET(t, 0.42)
		noLocation := conf.CloneSettings(o.CurrentSettings())
		noLocation.BirdNET.LocationConfigured = false

		// Reaching the cache with a fail-open prediction (as in a reload race after the
		// caller's checks) must neither return nor cache the synthetic zeros.
		scores, err := o.rangeFilter.getCachedSpeciesScores(at, noLocation)
		require.NoError(t, err)
		assert.Empty(t, scores)
		o.rangeFilter.speciesCacheMu.RLock()
		cached := len(o.rangeFilter.speciesCache)
		o.rangeFilter.speciesCacheMu.RUnlock()
		assert.Zero(t, cached, "fail-open scores must not be cached")
	})

	t.Run("no_backend", func(t *testing.T) {
		got, valid := newTestRangeFilterService(nil).occurrenceAtTime(aliasLegacyLabel, at, &conf.Settings{})
		assert.Zero(t, got)
		assert.False(t, valid, "no backend loaded must not yield a valid score")
	})
}

// TestBuildRangeFilter_ClearsOccurrenceCache guards the hot-reload rule for the
// per-day occurrence index. The index is built from the rebuild's own inputs — the
// exclude list drops a species from it entirely — while its cache key carries only
// the day, the location and the model, so an entry cached under the previous settings
// would keep answering until the day rolled over or the backend reloaded. A rebuild
// runs on exactly those settings changes, so it must drop the cache.
func TestBuildRangeFilter_ClearsOccurrenceCache(t *testing.T) {
	o, _ := newAliasedGeomodelBirdNET(t, 0.42)

	_, valid := o.GetSpeciesOccurrenceAtTime(aliasLegacyLabel, time.Now())
	require.True(t, valid, "test precondition: the lookup must produce a genuine score")
	require.Equal(t, 1, o.rangeFilter.speciesCacheLen(),
		"test precondition: the lookup must have cached the day's index")

	require.NoError(t, BuildRangeFilter(o))
	assert.Zero(t, o.rangeFilter.speciesCacheLen(),
		"a range-filter rebuild must drop the occurrence index it was built from")
}

func TestGetRarityContext_UniversalGeomodel(t *testing.T) {
	orch, _ := newAliasedGeomodelBirdNET(t, 0.5)

	rc, err := orch.GetRarityContext(time.Now())
	require.NoError(t, err)
	scores, classifierLabels, filterActive := rc.Scores, rc.ClassifierLabels, rc.FilterActive

	assert.Same(t, orch.Settings, rc.Settings, "GetRarityContext returns the exact settings snapshot the scores were produced from")
	assert.True(t, filterActive, "a loaded range filter reports active so rarity is honest (#3935)")
	assert.NotEmpty(t, scores, "universal geomodel path should return scored species")
	require.NotNil(t, rc.Geomodel, "universal geomodel path should return a geomodel vocabulary")
	assert.Contains(t, rc.Geomodel.Labels, aliasCanonicalLabel,
		"geomodel vocabulary should come back so coverage is checked against it")
	assert.Contains(t, classifierLabels, aliasLegacyLabel,
		"classifier vocabulary should come back as the fallback for non-geomodel backends")

	// The classifier labels must be a copy: a caller mutating them must not corrupt the
	// live settings the model classifies against. The geomodel vocabulary's Labels are
	// deliberately NOT copied (they alias the range filter's immutable label slice, as
	// PrimaryRangeFilterCoverage and RangeFilterStatus also return it), so this
	// asymmetry is contractual rather than accidental.
	classifierLabels[0] = "mutated"
	assert.Equal(t, aliasLegacyLabel, orch.Settings.BirdNET.Labels[0])
}

// TestGetRarityContext_NoGeomodel covers the case where no universal geomodel produced
// the scores, so the caller must fall back to the classifier vocabulary rather than
// treat every species as uncovered. Location is unconfigured here, which is one of the
// four states that yields an empty geomodel vocabulary; the TFLite meta model and the
// plain ONNX range filter reach the same state by taking the legacy path.
func TestGetRarityContext_NoGeomodel(t *testing.T) {
	settings := &conf.Settings{}
	settings.BirdNET.Labels = []string{"Turdus merula_Common Blackbird"}
	settings.BirdNET.LocationConfigured = false
	publishTestSettings(t, settings)

	bn := &BirdNET{
		Settings:  settings,
		ModelInfo: ModelInfo{ID: BirdNET_V2_4, Name: ModelNameBirdNETv24},
	}
	rf := &fakeRangeFilter{scores: []float32{0.5}}
	orch := &Orchestrator{
		Settings:    settings,
		models:      map[string]*modelEntry{RegistryIDBirdNETV24: {instance: bn}},
		rangeFilter: newTestRangeFilterService(rf),
	}
	// Publish the covered-label space a reload records, so ClassifierLabels reports the
	// classifier vocabulary (GetRarityContext reads state.coveredLabels).
	orch.rangeFilter.state.Store(&rangeFilterState{
		backend:       rf,
		coveredLabels: settings.BirdNET.Labels,
		participants:  []participantLabels{{id: RegistryIDBirdNETV24, labels: settings.BirdNET.Labels}},
		anchoredOnV24: true,
	})
	t.Cleanup(orch.Delete)

	rc, err := orch.GetRarityContext(time.Now())
	require.NoError(t, err)
	classifierLabels, filterActive := rc.ClassifierLabels, rc.FilterActive

	assert.Same(t, settings, rc.Settings, "GetRarityContext returns the exact settings snapshot the scores were produced from")
	// Location is unconfigured here, so getProbableSpecies returns synthetic zero
	// scores even though a filter is loaded; filterActive must be false so rarity is
	// reported as unknown rather than a bogus "very rare" (#3935).
	assert.False(t, filterActive, "unconfigured location yields synthetic zeros, so the filter is not active for rarity")
	assert.Nil(t, rc.Geomodel, "no universal geomodel means no geomodel vocabulary")
	assert.Contains(t, classifierLabels, "Turdus merula_Common Blackbird")
}

// TestGetRarityContext_NoBackend covers the synthetic-zeros state distinct from
// TestGetRarityContext_NoGeomodel: a configured location but NO range-filter backend
// loaded (the geomodel failed to load, or none is configured). probableSpecies must
// still report filterActive=false and a nil geomodel so rarity is reported unknown
// rather than a bogus score, keeping computeRarity's !FilterActive short-circuit honest.
func TestGetRarityContext_NoBackend(t *testing.T) {
	settings := &conf.Settings{}
	settings.BirdNET.Labels = []string{"Turdus merula_Common Blackbird"}
	settings.BirdNET.LocationConfigured = true
	settings.BirdNET.Latitude = 60.1
	settings.BirdNET.Longitude = 24.9
	publishTestSettings(t, settings)

	bn := &BirdNET{
		Settings:  settings,
		ModelInfo: ModelInfo{ID: BirdNET_V2_4, Name: ModelNameBirdNETv24},
	}
	orch := &Orchestrator{
		Settings:    settings,
		models:      map[string]*modelEntry{RegistryIDBirdNETV24: {instance: bn}},
		rangeFilter: newTestRangeFilterService(nil), // no backend loaded
	}
	// Even with no backend, a reload publishes the covered-label space (the fail-open set),
	// so ClassifierLabels reports the classifier vocabulary.
	orch.rangeFilter.state.Store(&rangeFilterState{
		coveredLabels: settings.BirdNET.Labels,
		participants:  []participantLabels{{id: RegistryIDBirdNETV24, labels: settings.BirdNET.Labels}},
		anchoredOnV24: true,
	})
	t.Cleanup(orch.Delete)

	rc, err := orch.GetRarityContext(time.Now())
	require.NoError(t, err)
	classifierLabels, filterActive := rc.ClassifierLabels, rc.FilterActive

	assert.Same(t, settings, rc.Settings, "GetRarityContext returns the exact settings snapshot the scores were produced from")
	// Location is configured but no backend is loaded, so predict returns predictNotLoaded
	// and probableSpecies hands back synthetic zeros; filterActive must be false so rarity
	// is reported unknown rather than a bogus "very rare" (#3935).
	assert.False(t, filterActive, "a configured location with no range-filter backend yields synthetic zeros, so the filter is not active for rarity")
	assert.Nil(t, rc.Geomodel, "no backend means no geomodel vocabulary")
	assert.Contains(t, classifierLabels, "Turdus merula_Common Blackbird")
}

func TestGetRarityContext_NilPrimary(t *testing.T) {
	// Publish a distinct snapshot so the no-primary branch has a known settings value to
	// return, and assert GetRarityContext hands back exactly that rather than nil or a
	// stale generation.
	distinct := &conf.Settings{}
	publishTestSettings(t, distinct)
	orch := &Orchestrator{}

	rc, err := orch.GetRarityContext(time.Now())
	require.NoError(t, err)
	assert.False(t, rc.FilterActive, "no primary model means no active range filter")
	assert.Nil(t, rc.Scores)
	assert.Nil(t, rc.Geomodel)
	assert.Nil(t, rc.ClassifierLabels)
	assert.Same(t, distinct, rc.Settings, "with no primary, GetRarityContext returns the orchestrator's current settings snapshot")
}

// TestIndexedOccurrence checks that an indexed score is clamped to [0, 1] and that the unscored backfill marker is reported as not a valid prediction.
func TestIndexedOccurrence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		indexed   float64
		want      float64
		wantValid bool
	}{
		{name: "genuine score", indexed: 0.42, want: 0.42, wantValid: true},
		{name: "genuine zero", indexed: 0, want: 0, wantValid: true},
		{name: "above range is clamped", indexed: 1.5, want: 1, wantValid: true},
		{name: "unscored backfill", indexed: unscoredOccurrence, want: 0, wantValid: false},
		{name: "NaN", indexed: math.NaN(), want: 0, wantValid: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, valid := indexedOccurrence(tt.indexed)
			assert.InDelta(t, tt.want, got, 0.001)
			assert.Equal(t, tt.wantValid, valid)
		})
	}
}

// TestGetSpeciesOccurrenceAtTime_IncludedBelowThresholdKeepsGenuineScore guards the
// user-included species whose geomodel score is under the inclusion threshold. The
// inclusion list holds only a synthetic override row for it, so the occurrence index
// must be scored independently of the threshold to keep the genuine score.
func TestGetSpeciesOccurrenceAtTime_IncludedBelowThresholdKeepsGenuineScore(t *testing.T) {
	const belowThreshold = 0.005 // under the 0.01 inclusion threshold set by the helper
	o, _ := newAliasedGeomodelBirdNET(t, belowThreshold, func(s *conf.Settings) {
		s.Realtime.Species.Include = []string{aliasCanonicalLabel}
	})
	at := time.Date(2026, 5, 14, 12, 0, 0, 0, time.Local)

	got, valid := o.GetSpeciesOccurrenceAtTime(aliasCanonicalLabel, at)
	assert.True(t, valid, "an included species the geomodel scores has a genuine occurrence")
	assert.InDelta(t, belowThreshold, got, 0.0001,
		"the genuine geomodel score must be used, not the synthetic override score")
}
