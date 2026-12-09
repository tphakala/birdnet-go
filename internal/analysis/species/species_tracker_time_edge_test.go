// new_species_tracker_time_edge_test.go
// Time-based edge cases and boundary condition tests for species tracker
// Critical for data integrity across time boundaries and clock changes
package species

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/datastore/mocks"
)

// TestLeapYearHandling tests tracker behavior during leap year scenarios
// Critical for ensuring correct date calculations across leap year boundaries
func TestLeapYearHandling(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		year        int
		testMonth   time.Month
		testDay     int
		isLeapYear  bool
		description string
	}{
		{
			"leap_year_feb_28", 2024, time.February, 28, true,
			"Feb 28 in leap year (2024)",
		},
		{
			"leap_year_feb_29", 2024, time.February, 29, true,
			"Feb 29 in leap year (2024)",
		},
		{
			"non_leap_year_feb_28", 2023, time.February, 28, false,
			"Feb 28 in non-leap year (2023)",
		},
		{
			"century_non_leap", 1900, time.February, 28, false,
			"Century year that's not a leap year (1900)",
		},
		{
			"century_leap_year", 2000, time.February, 29, true,
			"Century year that is a leap year (2000)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Logf("Testing leap year scenario: %s", tt.description)

			// Skip invalid dates
			if !tt.isLeapYear && tt.testDay == 29 && tt.testMonth == time.February {
				t.Logf("Skipping Feb 29 test for non-leap year")
				return
			}

			// Create tracker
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
				YearlyTracking: conf.YearlyTrackingSettings{
					Enabled:    true,
					ResetMonth: 1,
					ResetDay:   1,
				},
				SeasonalTracking: conf.SeasonalTrackingSettings{
					Enabled: true,
				},
			}

			tracker := NewTrackerFromSettings(ds, settings)
			require.NotNil(t, tracker)
			require.NoError(t, tracker.InitFromDatabase())

			// Test detection on the specific date
			testTime := time.Date(tt.year, tt.testMonth, tt.testDay, 12, 0, 0, 0, time.UTC)
			species1 := fmt.Sprintf("Leap_Test_Species_%d_%d_%d", tt.year, tt.testMonth, tt.testDay)

			isNew1, days1 := tracker.CheckAndUpdateSpecies(species1, testTime)
			assert.True(t, isNew1, "Detection should be new")
			assert.Equal(t, 0, days1, "Initial detection should have 0 days")

			// Test the day after
			nextDay := testTime.AddDate(0, 0, 1)
			status1 := tracker.GetSpeciesStatus(species1, nextDay)
			assert.Equal(t, 1, status1.DaysSinceFirst, "Should be 1 day since first detection")

			// Test leap year boundary crossing for February dates
			if tt.testMonth == time.February {
				// Test detection 7 days later (into March for short February)
				weekLater := testTime.AddDate(0, 0, 7)
				species2 := "Leap_Boundary_Species"

				isNew2, days2 := tracker.CheckAndUpdateSpecies(species2, weekLater)
				assert.True(t, isNew2, "New species should be new")
				assert.Equal(t, 0, days2, "New species should have 0 days")

				// Check original species status after leap year boundary
				status1Later := tracker.GetSpeciesStatus(species1, weekLater)
				assert.Equal(t, 7, status1Later.DaysSinceFirst,
					"Should correctly calculate days across leap year boundary")
			}

			// Test year transition if we're testing December
			if tt.testMonth == time.December && tt.testDay >= 25 {
				nextYearTime := time.Date(tt.year+1, time.January, 2, 12, 0, 0, 0, time.UTC)
				status1NextYear := tracker.GetSpeciesStatus(species1, nextYearTime)

				expectedDays := int(nextYearTime.Sub(testTime).Hours() / 24)
				assert.Equal(t, expectedDays, status1NextYear.DaysSinceFirst,
					"Should correctly calculate days across year boundary")
			}

			t.Logf("Leap year test passed: %s", tt.name)
		})
	}
}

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
