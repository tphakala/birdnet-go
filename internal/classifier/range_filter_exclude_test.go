package classifier

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/conf/conftest"
)

// forwardOnlyExcludeMatcher builds an excludeMatcher from a struct literal that sets
// only entries. Such a matcher matches forward only (scientific or common name equality
// against an entry) and never runs the embedded OpenFauna dataset pass that
// newExcludeMatcher makes to reverse-resolve localized entries. Tests whose assertion
// is plain forward matching use it; a test that needs an entry resolved through the
// dataset must call newExcludeMatcher.
func forwardOnlyExcludeMatcher(entries ...string) excludeMatcher {
	return excludeMatcher{entries: entries}
}

// TestExcludeMatcher_ForwardMatch characterizes the forward matching (scientific or
// common name equality) that the matcher preserves from the old
// isSpeciesExcluded/matchesSpecies path.
func TestExcludeMatcher_ForwardMatch(t *testing.T) {
	t.Parallel()
	m := forwardOnlyExcludeMatcher("Turdus merula", "Great Tit")
	assert.True(t, m.matches("Turdus merula_Common Blackbird"), "scientific-name forward match")
	assert.True(t, m.matches("Parus major_Great Tit"), "common-name forward match")
	assert.False(t, m.matches("Corvus corax_Northern Raven"), "unrelated species not excluded")
}

// TestExcludeMatcher_ReverseResolution is the core gap the reverse lookup fixes: a
// non-primary model emits a scientific-only label ("Vulpes vulpes"), whose parsed common
// name falls back to the scientific name, so a localized exclude entry (the Finnish
// "kettu") cannot forward-match. The localized name lives only in OpenFauna, so the
// matcher must reverse-resolve "kettu" -> "Vulpes vulpes" to exclude the label. The
// lower-cased entry and the upper-cased label also prove the reverse match is
// case-insensitive on both sides. "Great Tit" is an entry that both forward-matches a
// localized "Scientific_Common" label and reverse-resolves to a scientific name, so the
// two paths coexist and the same entry drops the scientific-only "Parus major" too.
// Every row shares one matcher because building it is the one dataset pass.
func TestExcludeMatcher_ReverseResolution(t *testing.T) {
	t.Parallel()
	m := newExcludeMatcher([]string{"kettu", "Great Tit"}, "fi")

	tests := []struct {
		name  string
		label string
		want  bool
	}{
		{"localized entry reverse-resolves to the scientific-only label", "Vulpes vulpes", true},
		{"reverse match is case-insensitive on entry and label", "VULPES VULPES", true},
		{"entry that also forward-matches the localized label", "Parus major_Great Tit", true},
		{"the same entry also drops the scientific-only label", "Parus major", true},
		{"reverse resolution does not over-exclude an unrelated species", "Turdus merula_Common Blackbird", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, m.matches(tt.label))
		})
	}
}

// TestExcludeMatcher_Empty verifies a zero/empty exclude list yields a cheap no-op
// matcher (no matches).
func TestExcludeMatcher_Empty(t *testing.T) {
	t.Parallel()
	m := newExcludeMatcher(nil, "fi")
	assert.False(t, m.matches("Turdus merula_Common Blackbird"))
	assert.False(t, m.matches("Vulpes vulpes"))
}

// TestExcludeMatcher_UnresolvableEntryMatchesNothing verifies that a non-empty exclude
// list whose entry reverse-resolves to nothing (a scientific-name-only entry that is not
// a localized common name) excludes no unrelated label. It keeps its own matcher: in the
// shared matcher of TestExcludeMatcher_ReverseResolution the other entries resolve, so
// the path where nothing resolves would not run.
func TestExcludeMatcher_UnresolvableEntryMatchesNothing(t *testing.T) {
	t.Parallel()
	m := newExcludeMatcher([]string{"Zzz Notaspecies"}, "fi")
	assert.False(t, m.matches("Turdus merula_Common Blackbird"))
	assert.False(t, m.matches("Vulpes vulpes"))
}

// TestExcludeMatcher_CaseInsensitive proves the forward match (scientific or common name
// equality) ignores case. The reverse match's case handling is covered by the
// "VULPES VULPES" row of TestExcludeMatcher_ReverseResolution.
func TestExcludeMatcher_CaseInsensitive(t *testing.T) {
	t.Parallel()
	m := forwardOnlyExcludeMatcher("TURDUS MERULA")
	assert.True(t, m.matches("Turdus merula_Mustarastas"),
		"forward scientific-name match must be case-insensitive")
}

// excludeTestSettings builds a v3-geomodel snapshot like overrideTestSettings but
// configured for the exclude side: the geomodel surfaces a scientific-only non-primary
// label ("Vulpes vulpes", the fox) that a localized Finnish exclude entry ("Kettu")
// must drop via OpenFauna reverse resolution.
func excludeTestSettings(t *testing.T) (*conf.Settings, *fakeUniversalRangeFilter) {
	t.Helper()
	settings := conftest.GetTestSettings()
	settings.BirdNET.Latitude = 60.0
	settings.BirdNET.Longitude = 25.0
	settings.BirdNET.LocationConfigured = true
	settings.BirdNET.RangeFilter.Threshold = 0.01
	settings.BirdNET.Locale = "fi"
	settings.BirdNET.Labels = []string{
		"Turdus merula_Mustarastas",
		"Parus major_Talitiainen",
	}
	settings.Realtime.Species.Exclude = []string{"Kettu"}

	rf := &fakeUniversalRangeFilter{
		geoLabels: []string{"Turdus merula_Common Blackbird", "Vulpes vulpes"},
		scores: []SpeciesScore{
			{Score: 0.9, Label: "Turdus merula_Common Blackbird"},
			{Score: 0.8, Label: "Vulpes vulpes"},
		},
		rawScores: []float32{0.9, 0.8},
	}
	return settings, rf
}

// TestBuildRangeFilter_LocalizedExclude_DropsScientificOnlyNonPrimaryLabel proves the
// wiring of the exclude reverse-resolution on the BuildRangeFilter path: a localized
// exclude entry must reverse-resolve and remove the scientific-only label from the
// inclusion working set.
func TestBuildRangeFilter_LocalizedExclude_DropsScientificOnlyNonPrimaryLabel(t *testing.T) {
	settings, rf := excludeTestSettings(t)
	conftest.SetTestSettings(settings)
	t.Cleanup(func() { conftest.SetTestSettings(nil) })

	o := buildTestOrchestrator(t, settings, rf)
	require.NoError(t, BuildRangeFilter(o))

	included := conf.GetSettings().GetIncludedSpecies()
	assert.NotContains(t, included, "Vulpes vulpes",
		"a localized exclude entry must reverse-resolve and drop the scientific-only non-primary label")
	assert.Contains(t, included, "Turdus merula_Common Blackbird",
		"an unrelated in-range species must stay included")
}

// TestGetProbableSpecies_LocalizedExclude_DropsScientificOnlyNonPrimaryLabel proves the
// same on the getProbableSpecies path (daily UpdateRangeFilterAction / species-list API).
func TestGetProbableSpecies_LocalizedExclude_DropsScientificOnlyNonPrimaryLabel(t *testing.T) {
	settings, rf := excludeTestSettings(t)

	rfs := newTestRangeFilterService(rf)

	scores, _, _, _, err := rfs.probableSpecies(time.Now(), 0, settings)
	require.NoError(t, err)

	labels := make([]string, 0, len(scores))
	for _, ss := range scores {
		labels = append(labels, ss.Label)
	}
	assert.NotContains(t, labels, "Vulpes vulpes",
		"the daily path must also reverse-resolve a localized exclude entry")
	assert.Contains(t, labels, "Turdus merula_Common Blackbird",
		"an unrelated in-range species must stay included")
}
