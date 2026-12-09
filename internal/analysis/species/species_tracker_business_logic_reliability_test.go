// new_species_tracker_business_logic_reliability_test.go
// Critical reliability tests for core business logic functions
// Targets high-impact functions that drive species status calculations and seasonal logic
package species

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/datastore/mocks"
)

// TestComputeCurrentSeason_CriticalReliability tests season calculation logic
// CRITICAL: Season calculations affect seasonal tracking accuracy across the entire system
func TestComputeCurrentSeason_CriticalReliability(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		currentTime    time.Time
		expectedSeason string
		description    string
	}{
		{
			"spring_start_march_21",
			time.Date(2024, 3, 21, 12, 0, 0, 0, time.UTC),
			"spring",
			"Spring equinox should be calculated as Spring",
		},
		{
			"spring_end_june_20",
			time.Date(2024, 6, 20, 12, 0, 0, 0, time.UTC),
			"spring",
			"Last day of spring should be Spring",
		},
		{
			"summer_start_june_21",
			time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC),
			"summer",
			"Summer solstice should be calculated as Summer",
		},
		{
			"summer_end_september_20",
			time.Date(2024, 9, 20, 12, 0, 0, 0, time.UTC),
			"summer",
			"Last day of summer should be Summer",
		},
		{
			"autumn_start_september_21",
			time.Date(2024, 9, 21, 12, 0, 0, 0, time.UTC),
			"summer",
			"September 21 should be Summer (Fall starts Sept 22)",
		},
		{
			"autumn_start_september_22",
			time.Date(2024, 9, 22, 12, 0, 0, 0, time.UTC),
			"fall",
			"September 22 should be Fall (actual Autumn equinox)",
		},
		{
			"autumn_end_december_20",
			time.Date(2024, 12, 20, 12, 0, 0, 0, time.UTC),
			"fall",
			"Last day of autumn should be Autumn",
		},
		{
			"winter_start_december_21",
			time.Date(2024, 12, 21, 12, 0, 0, 0, time.UTC),
			"winter",
			"Winter solstice should be calculated as Winter",
		},
		{
			"winter_january",
			time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC),
			"winter",
			"Mid-January should be Winter",
		},
		{
			"winter_february",
			time.Date(2024, 2, 15, 12, 0, 0, 0, time.UTC),
			"winter",
			"Mid-February should be Winter",
		},
		{
			"winter_end_march_19",
			time.Date(2024, 3, 19, 12, 0, 0, 0, time.UTC),
			"winter",
			"March 19 should be Winter (last day before Spring starts)",
		},
		{
			"winter_end_march_20",
			time.Date(2024, 3, 20, 12, 0, 0, 0, time.UTC),
			"spring",
			"March 20 should be Spring (Spring starts March 20)",
		},
		{
			"leap_year_february_29",
			time.Date(2024, 2, 29, 12, 0, 0, 0, time.UTC),
			"winter",
			"Leap year February 29 should be Winter",
		},
		{
			"year_boundary_december_31",
			time.Date(2024, 12, 31, 23, 59, 0, 0, time.UTC),
			"winter",
			"New Year's Eve should be Winter",
		},
		{
			"year_boundary_january_1",
			time.Date(2024, 1, 1, 0, 1, 0, 0, time.UTC),
			"winter",
			"New Year's Day should be Winter",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Logf("Testing season calculation: %s", tt.description)

			// Create minimal tracker for season testing
			ds := mocks.NewMockInterface(t)
			ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return([]datastore.NewSpeciesData{}, nil).Maybe()
			// BG-17: InitFromDatabase now loads notification history
			ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
				Return([]datastore.NotificationHistory{}, nil).Maybe()
			ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return([]datastore.NewSpeciesData{}, nil).Maybe()

			settings := &conf.SpeciesTrackingSettings{
				Enabled:              true,
				NewSpeciesWindowDays: 14,
				SyncIntervalMinutes:  60,
				SeasonalTracking: conf.SeasonalTrackingSettings{
					Enabled: true,
				},
			}

			tracker := NewTrackerFromSettings(ds, settings)
			require.NotNil(t, tracker)
			require.NoError(t, tracker.InitFromDatabase())

			// Test computeCurrentSeason function via getCurrentSeason which calls it
			actualSeason := tracker.getCurrentSeason(tt.currentTime)
			assert.Equal(t, tt.expectedSeason, actualSeason,
				"Season calculation incorrect for %v (expected %s, got %s)",
				tt.currentTime.Format(time.DateOnly), tt.expectedSeason, actualSeason)

			t.Logf("✓ Season correctly calculated: %s for %s", actualSeason, tt.currentTime.Format("2006-01-02 15:04"))

			// Test season consistency - same time should always return same season
			actualSeason2 := tracker.getCurrentSeason(tt.currentTime)
			assert.Equal(t, actualSeason, actualSeason2,
				"Season calculation should be deterministic")

			tracker.ClearCacheForTesting()
		})
	}
}
