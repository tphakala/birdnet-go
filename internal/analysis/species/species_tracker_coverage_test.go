package species

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore/mocks"
)

// TestIsSameSeasonPeriod tests season period comparison
func TestIsSameSeasonPeriodComprehensive(t *testing.T) {
	t.Parallel()

	ds := mocks.NewMockInterface(t)
	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 14,
		SyncIntervalMinutes:  60,
	}

	tracker := NewTrackerFromSettings(ds, settings)

	testCases := []struct {
		time1       time.Time
		time2       time.Time
		expected    bool
		description string
	}{
		{
			time.Date(2024, 7, 15, 10, 0, 0, 0, time.UTC),
			time.Date(2024, 7, 15, 14, 0, 0, 0, time.UTC),
			true,
			"Same day different hours",
		},
		{
			time.Date(2024, 7, 15, 0, 0, 0, 0, time.UTC),
			time.Date(2024, 7, 16, 0, 0, 0, 0, time.UTC),
			true,
			"Adjacent days",
		},
		{
			time.Date(2024, 7, 15, 0, 0, 0, 0, time.UTC),
			time.Date(2024, 7, 21, 0, 0, 0, 0, time.UTC),
			true,
			"Within 7 day buffer",
		},
		{
			time.Date(2024, 7, 15, 0, 0, 0, 0, time.UTC),
			time.Date(2024, 7, 23, 0, 0, 0, 0, time.UTC),
			false,
			"Beyond 7 day buffer",
		},
		{
			time.Date(2024, 7, 15, 0, 0, 0, 0, time.UTC),
			time.Date(2025, 7, 15, 0, 0, 0, 0, time.UTC),
			false,
			"Different years",
		},
		{
			time.Date(2024, 7, 15, 0, 0, 0, 0, time.UTC),
			time.Date(2024, 7, 8, 0, 0, 0, 0, time.UTC),
			true,
			"Within 7 days backwards",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			tracker.mu.Lock()
			result := tracker.isSameSeasonPeriod(tc.time1, tc.time2)
			tracker.mu.Unlock()
			assert.Equal(t, tc.expected, result, tc.description)
		})
	}
}

// TestConcurrentOperationsStress tests heavy concurrent usage
func TestConcurrentOperationsStress(t *testing.T) {
	settings := &conf.SpeciesTrackingSettings{
		Enabled:                      true,
		NewSpeciesWindowDays:         14,
		SyncIntervalMinutes:          60,
		NotificationSuppressionHours: 24,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled:    true,
			ResetMonth: 1,
			ResetDay:   1,
			WindowDays: 30,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled:    true,
			WindowDays: 21,
		},
	}

	// A nil datastore keeps the test in memory: RecordNotificationSent skips
	// persistence when ds is nil, and PruneOldEntries never uses it.
	tracker := NewTrackerFromSettings(nil, settings)

	var wg sync.WaitGroup
	numGoroutines := 20
	numOperations := 100
	species := []string{"Species1", "Species2", "Species3", "Species4", "Species5"}
	now := time.Now()

	// Stress test with many concurrent operations
	for i := range numGoroutines {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range numOperations {
				sp := species[j%len(species)]
				op := (id + j) % 10

				switch op {
				case 0, 1:
					_ = tracker.UpdateSpecies(sp, now.Add(time.Duration(j)*time.Hour))
				case 2, 3:
					_ = tracker.GetSpeciesStatus(sp, now)
				case 4:
					_ = tracker.IsNewSpecies(sp)
				case 5:
					_, _ = tracker.CheckAndUpdateSpecies(sp, now)
				case 6:
					_ = tracker.GetBatchSpeciesStatus(species[:2], now)
				case 7:
					tracker.RecordNotificationSent(sp, now)
				case 8:
					_ = tracker.ShouldSuppressNotification(sp, now)
				case 9:
					_ = tracker.PruneOldEntries()
				}
			}
		}(i)
	}

	wg.Wait()

	// Verify tracker is still in consistent state
	assert.Positive(t, tracker.GetSpeciesCount(), "Should have tracked some species")
}
