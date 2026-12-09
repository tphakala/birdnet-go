// new_species_tracker_time_edge_test.go
// Time-based edge cases and boundary condition tests for species tracker
// Critical for data integrity across time boundaries and clock changes
package species

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
)

// TestInvalidDetectionTimes tests tracker behavior with invalid/edge case times
// Critical for handling malformed input and preventing crashes
func TestInvalidDetectionTimes(t *testing.T) {
	t.Parallel()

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
	require.NotNil(t, tracker)

	tests := []struct {
		name     string
		testTime time.Time
	}{
		{"zero_time", time.Time{}},
		{"far_past", time.Date(1800, 1, 1, 0, 0, 0, 0, time.UTC)},
		{"far_future", time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			species := fmt.Sprintf("Invalid_Time_Species_%s", tt.name)
			assert.NotPanics(t, func() {
				tracker.CheckAndUpdateSpecies(species, tt.testTime)
				tracker.GetSpeciesStatus(species, tt.testTime)
			})
		})
	}
}
