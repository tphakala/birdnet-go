package classifier

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
)

// benchOccurrenceService builds a range-filter service whose geomodel spans n species,
// the shape the occurrence index has in production (scored at occurrenceScoreFloor over
// the whole vocabulary: BirdNET v2.4 ships 6521 labels).
func benchOccurrenceService(tb testing.TB, n int) (*rangeFilterService, *conf.Settings, string) {
	tb.Helper()

	classifierLabels := make([]string, n)
	geomodelLabels := make([]string, n)
	scores := make([]float32, n)
	for i := range n {
		label := fmt.Sprintf("Genus%05d species_Common Bird %05d", i, i)
		classifierLabels[i] = label
		geomodelLabels[i] = label
		scores[i] = float32(i%100) / 100.0
	}

	settings := &conf.Settings{}
	settings.BirdNET.Labels = classifierLabels
	settings.BirdNET.LocationConfigured = true
	settings.BirdNET.Latitude = 60.1
	settings.BirdNET.Longitude = 24.9
	settings.BirdNET.RangeFilter.Model = conf.RangeFilterModelV3
	settings.BirdNET.RangeFilter.Threshold = 0.01

	inner := &fakeRangeFilter{scores: scores}
	mapped := newMappedRangeFilter(inner, classifierLabels, geomodelLabels, 0.0)
	rfs := newTestRangeFilterService(mapped)
	rfs.state.Store(&rangeFilterState{
		backend:       mapped,
		kind:          rfKindGeomodelV3,
		coveredLabels: classifierLabels,
		participants:  []participantLabels{{id: RegistryIDBirdNETV24, labels: classifierLabels}},
		anchoredOnV24: true,
		generation:    1,
	})
	tb.Cleanup(rfs.close)

	// Look up a species in the middle of the vocabulary.
	return rfs, settings, classifierLabels[n/2]
}

// BenchmarkOccurrenceAtTime_CacheHit measures the per-detection cost of resolving one
// species against a warm occurrence index.
func BenchmarkOccurrenceAtTime_CacheHit(b *testing.B) {
	for _, n := range []int{300, 6521} {
		b.Run(fmt.Sprintf("species=%d", n), func(b *testing.B) {
			rfs, settings, species := benchOccurrenceService(b, n)
			at := time.Date(2026, 5, 14, 12, 0, 0, 0, time.Local)
			_, valid := rfs.occurrenceAtTime(species, at, settings)
			require.True(b, valid, "fixture did not produce a valid occurrence for %q", species)

			// Validity is collected in the loop and asserted after it, so the
			// assertion never lands in the measured path.
			stayedValid := true
			b.ReportAllocs()
			for b.Loop() {
				if _, ok := rfs.occurrenceAtTime(species, at, settings); !ok {
					stayedValid = false
				}
			}
			require.True(b, stayedValid, "occurrence became invalid during the measured loop")
		})
	}
}
