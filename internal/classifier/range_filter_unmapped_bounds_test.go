package classifier

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf/conftest"
)

// TestScoreProbableSpecies_PassUnmapped_MappingLongerThanLabels_SkipsOutOfRange calls
// scoreProbableSpecies directly because no production path hands it a mapping longer
// than the labels it indexes: a mappedRangeFilter builds classifierToGeo and
// classifierLabels together in newMappedRangeFilter, so both have one length. The
// bounds check on the label index is a defensive guard, and only an input built by
// hand reaches it. Without the guard these rows index past the end of the labels.
func TestScoreProbableSpecies_PassUnmapped_MappingLongerThanLabels_SkipsOutOfRange(t *testing.T) {
	t.Parallel()

	const (
		blackbird  = "Turdus merula_Common Blackbird"
		greatTit   = "Parus major_Great Tit"
		flycatcher = "Ficedula hypoleuca_Pied Flycatcher"
	)

	tests := []struct {
		name          string
		coveredLabels []string
		settingLabels []string
		// mapping is the cached classifier-to-geomodel mapping. Index 0 maps to
		// geomodel index 0; -1 means the classifier label has no geomodel match.
		mapping       []int
		wantLabels    []string
		wantUnmapped  int
		whyBackfilled string
	}{
		{
			name:          "mapping_longer_than_covered_labels",
			coveredLabels: []string{blackbird, greatTit},
			mapping:       []int{0, -1, -1, -1},
			wantLabels:    []string{blackbird, greatTit},
			wantUnmapped:  1,
			whyBackfilled: "the unmapped label inside the covered labels is still added",
		},
		{
			name:          "mapping_longer_than_settings_labels_when_nothing_is_covered",
			settingLabels: []string{blackbird, greatTit},
			mapping:       []int{0, -1, -1},
			wantLabels:    []string{blackbird, greatTit},
			wantUnmapped:  1,
			whyBackfilled: "with no covered labels the settings labels are indexed, and the unmapped one inside them is still added",
		},
		{
			name:          "mapping_as_long_as_covered_labels",
			coveredLabels: []string{blackbird, greatTit, flycatcher},
			mapping:       []int{0, -1, -1},
			wantLabels:    []string{blackbird, greatTit, flycatcher},
			wantUnmapped:  2,
			whyBackfilled: "every unmapped covered label is added when the mapping fits the labels",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			settings := conftest.GetTestSettings()
			settings.BirdNET.RangeFilter.PassUnmappedSpecies = true
			settings.BirdNET.Labels = tt.settingLabels

			rawScores := []SpeciesScore{{Label: blackbird, Score: 0.9}}
			allGeoLabels := []string{blackbird}

			var (
				scored   []SpeciesScore
				unmapped int
			)
			require.NotPanics(t, func() {
				scored, unmapped = scoreProbableSpecies(nil, excludeMatcher{}, rawScores, allGeoLabels, tt.mapping, tt.coveredLabels, settings)
			}, "a mapping index past the labels must be skipped, not indexed")

			assert.Equal(t, tt.wantUnmapped, unmapped, tt.whyBackfilled)
			assert.ElementsMatch(t, tt.wantLabels, speciesScoreLabels(scored), tt.whyBackfilled)
		})
	}
}
