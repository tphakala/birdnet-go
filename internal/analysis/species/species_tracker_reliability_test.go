// new_species_tracker_reliability_test.go
// High-priority reliability tests for species tracker
// Focuses on critical scenarios that could cause system failures
package species

import (
	"sync"
	"testing"
	"time"

	"github.com/tphakala/birdnet-go/internal/conf"
)

// TestConcurrentAccessUnderLoad runs the read and update methods from many
// goroutines at once so the race detector sees any unguarded map access.
func TestConcurrentAccessUnderLoad(t *testing.T) {
	t.Parallel()

	const (
		numGoroutines       = 20
		opsPerWorker        = 50
		batchSize           = 3
		detectionSpreadDays = 30
	)

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 14,
		SyncIntervalMinutes:  60,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled:    true,
			ResetMonth: 1,
			ResetDay:   1,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled: true,
		},
	}
	tracker := NewTrackerFromSettings(nil, settings)
	species := []string{"Species_0", "Species_1", "Species_2", "Species_3", "Species_4"}
	now := time.Now()

	// Each worker rotates through these operations, so every one runs
	// concurrently with every other.
	ops := []func(k int, at time.Time){
		func(k int, at time.Time) { _, _ = tracker.CheckAndUpdateSpecies(species[k], at) },
		func(k int, at time.Time) { _ = tracker.GetSpeciesStatus(species[k], at) },
		func(k int, at time.Time) {
			_ = tracker.GetBatchSpeciesStatus(species[k:min(k+batchSize, len(species))], at)
		},
		func(k int, _ time.Time) { _ = tracker.IsNewSpecies(species[k]) },
	}

	var wg sync.WaitGroup
	for g := range numGoroutines {
		wg.Go(func() {
			for j := range opsPerWorker {
				detectionTime := now.AddDate(0, 0, -(j % detectionSpreadDays))
				ops[(g+j)%len(ops)]((g+j)%len(species), detectionTime)
			}
		})
	}
	wg.Wait()
}
