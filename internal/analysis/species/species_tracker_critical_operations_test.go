// new_species_tracker_critical_operations_test.go
// Critical reliability tests for core species tracking operations
// Targets checkAndResetPeriods and batch status operations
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

// TestCheckAndResetPeriods_CriticalReliability tests period reset logic
// CRITICAL: Period management affects all tracking accuracy
func TestCheckAndResetPeriods_CriticalReliability(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		currentTime        time.Time
		initialYear        int
		initialSeason      string
		yearlyEnabled      bool
		seasonalEnabled    bool
		resetMonth         int
		resetDay           int
		expectYearReset    bool
		expectSeasonChange bool
		newSeason          string
		description        string
	}{
		{
			"year_reset_january_1",
			time.Date(2025, 1, 1, 0, 0, 1, 0, time.UTC),
			2024,
			"winter",
			true, true,
			1, 1, // Reset on January 1
			true, false, // Year should reset, season stays winter
			"winter",
			"Year should reset on January 1st at midnight",
		},
		{
			"year_no_reset_december_31",
			time.Date(2024, 12, 31, 23, 59, 59, 0, time.UTC),
			2024,
			"winter",
			true, true,
			1, 1,
			false, false, // Year should not reset yet
			"winter",
			"Year should not reset on December 31st",
		},
		{
			"season_transition_spring_to_summer",
			time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC),
			2024,
			"spring",
			true, true,
			1, 1,
			false, true, // No year reset, but season should change
			"summer",
			"Season should transition from spring to summer on June 21",
		},
		{
			"both_transitions",
			time.Date(2025, 3, 20, 0, 0, 0, 0, time.UTC), // New tracking year and spring equinox
			2024,
			"winter",
			true, true,
			1, 1,
			true, true, // Year resets and season changes in one call
			"spring",
			"Both year and season should transition",
		},
		{
			"custom_year_reset_date",
			time.Date(2024, 7, 1, 0, 0, 1, 0, time.UTC),
			2023,
			"summer",
			true, true,
			7, 1, // Reset on July 1
			true, false, // Year should reset based on custom date
			"summer",
			"Year should reset on custom date (July 1)",
		},
		{
			"yearly_disabled_seasonal_enabled",
			time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC),
			2024,
			"spring",
			false, true, // Yearly disabled
			1, 1,
			false, true, // No year reset (disabled), season should change
			"summer",
			"With yearly disabled, only season should change",
		},
		{
			"both_disabled",
			time.Date(2025, 1, 1, 0, 0, 1, 0, time.UTC),
			2024,
			"winter",
			false, false, // Both disabled
			1, 1,
			false, false, // Nothing should change
			"winter",
			"With both tracking disabled, nothing should reset",
		},
		{
			"first_time_initialization",
			time.Date(2024, 6, 15, 12, 0, 0, 0, time.UTC),
			0, // Never initialized (currentYear = 0)
			"",
			true, true,
			1, 1,
			true, true, // Should initialize both
			"spring", // June 15 is still spring (summer starts June 21)
			"First time initialization should set year and season",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Logf("Testing period reset scenario: %s", tt.description)

			// Create mock datastore
			ds := mocks.NewMockInterface(t)
			ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return([]datastore.NewSpeciesData{}, nil).Maybe()
			// BG-17: InitFromDatabase loads notification history (optional - only if suppression enabled)
			ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
				Return([]datastore.NotificationHistory{}, nil).Maybe()
			ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return([]datastore.NewSpeciesData{}, nil).Maybe()

			// Create tracker with specified settings
			settings := &conf.SpeciesTrackingSettings{
				Enabled:              true,
				NewSpeciesWindowDays: 14,
				SyncIntervalMinutes:  60,
				YearlyTracking: conf.YearlyTrackingSettings{
					Enabled:    tt.yearlyEnabled,
					ResetMonth: tt.resetMonth,
					ResetDay:   tt.resetDay,
				},
				SeasonalTracking: conf.SeasonalTrackingSettings{
					Enabled: tt.seasonalEnabled,
				},
			}

			tracker := NewTrackerFromSettings(ds, settings)
			require.NotNil(t, tracker)
			require.NoError(t, tracker.InitFromDatabase())

			// Set initial state
			tracker.currentYear = tt.initialYear
			tracker.currentSeason = tt.initialSeason

			// Add some test data that should be cleared on reset
			if tt.expectYearReset {
				tracker.speciesThisYear["Test_Species"] = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
			}

			// Seed the status cache so the year reset has something to clear
			tracker.statusCache["Cached_Species"] = cachedSpeciesStatus{timestamp: tt.currentTime}

			// Store initial state for comparison
			initialYearSpeciesCount := len(tracker.speciesThisYear)

			// Test checkAndResetPeriods
			tracker.checkAndResetPeriods(tt.currentTime)

			// Verify year reset
			if tt.expectYearReset && tt.yearlyEnabled {
				assert.Equal(t, tt.currentTime.Year(), tracker.currentYear,
					"Year should be updated to current year")
				assert.Empty(t, tracker.speciesThisYear,
					"Year species map should be cleared on reset")
				assert.Empty(t, tracker.statusCache,
					"Status cache should be cleared on year reset")
				t.Logf("✓ Year reset correctly to %d", tracker.currentYear)
			} else if tt.yearlyEnabled {
				assert.Equal(t, tt.initialYear, tracker.currentYear,
					"Year should not change when reset not needed")
				assert.Len(t, tracker.speciesThisYear, initialYearSpeciesCount,
					"Year species data should be preserved")
			}

			// Verify season change
			if tt.expectSeasonChange && tt.seasonalEnabled {
				assert.Equal(t, tt.newSeason, tracker.currentSeason,
					"Season should be updated to %s", tt.newSeason)
				assert.NotNil(t, tracker.speciesBySeason[tt.newSeason],
					"New season map should be initialized")
				t.Logf("✓ Season changed correctly to %s", tracker.currentSeason)
			} else if tt.seasonalEnabled && tt.initialSeason != "" {
				assert.Equal(t, tt.initialSeason, tracker.currentSeason,
					"Season should not change when transition not needed")
			}
		})
	}
}

// TestGetBatchSpeciesStatus_CriticalReliability tests batch operations for correctness
// CRITICAL: Batch operations are used for UI updates and must return a status for every requested species
func TestGetBatchSpeciesStatus_CriticalReliability(t *testing.T) {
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

	// Setup test data
	currentTime := time.Date(2024, 6, 15, 12, 0, 0, 0, time.UTC)

	// Add various species with different statuses
	tracker.UpdateSpecies("Recent_Species", currentTime.AddDate(0, 0, -5)) // 5 days ago (new)
	tracker.UpdateSpecies("Older_Species", currentTime.AddDate(0, 0, -20)) // 20 days ago (not new)

	tests := []struct {
		name        string
		speciesList []string
	}{
		{name: "empty_batch", speciesList: []string{}},
		{name: "mixed_existing_and_new", speciesList: []string{"Recent_Species", "Never_Seen_Species", "Older_Species"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			results := tracker.GetBatchSpeciesStatus(tt.speciesList, currentTime)

			assert.Len(t, results, len(tt.speciesList), "Result count mismatch")

			// Verify each requested species is in results
			for _, species := range tt.speciesList {
				status, exists := results[species]
				assert.True(t, exists, "Species %s should be in results", species)
				assert.NotEmpty(t, status.CurrentSeason, "Species %s should carry the current season", species)

				// Verify status consistency
				switch species {
				case "Recent_Species":
					assert.True(t, status.IsNew, "Recent species should be marked as new")
					assert.Equal(t, 5, status.DaysSinceFirst, "Recent species should have 5 days")
				case "Older_Species":
					assert.False(t, status.IsNew, "Older species should not be marked as new")
					assert.Equal(t, 20, status.DaysSinceFirst, "Older species should have 20 days")
				}
			}
		})
	}
}
