package species

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
)

// TestSouthernHemisphereSeasonBug_Issue1524 reproduces the bug reported in issue #1524
// where users in the Southern hemisphere see Northern hemisphere seasons (e.g., "fall")
// when they should see Southern hemisphere seasons (e.g., "spring").
//
// ROOT CAUSE IDENTIFIED:
// GetSeasonalTrackingWithHemisphere only populates seasons if len(Seasons) == 0.
// If a user already has Northern hemisphere seasons saved in their config (from before
// the fix, or from initializeDefaultSeasons fallback), they won't be updated.
//
// This test reproduces the exact bug scenario:
// 1. User has pre-existing Northern hemisphere seasons in config
// 2. User is in Southern hemisphere
// 3. GetSeasonalTrackingWithHemisphere is called but doesn't update seasons
// 4. User sees incorrect seasons
func TestSouthernHemisphereSeasonBug_Issue1524(t *testing.T) {
	t.Parallel()

	// Southern hemisphere latitude (e.g., Sydney, Australia)
	southernLatitude := -33.8688

	// THE BUG: User has Northern hemisphere seasons pre-saved in their config
	// This happens when:
	// - User upgraded from before the hemisphere fix
	// - Config was initialized with Northern defaults before latitude was set
	// - User imported someone else's config
	northernHemisphereSeasons := map[string]conf.Season{
		"spring": {StartMonth: 3, StartDay: 20},  // March 20 (Northern)
		"summer": {StartMonth: 6, StartDay: 21},  // June 21 (Northern)
		"fall":   {StartMonth: 9, StartDay: 22},  // September 22 (Northern)
		"winter": {StartMonth: 12, StartDay: 21}, // December 21 (Northern)
	}

	testCases := []struct {
		name           string
		date           time.Time
		expectedSeason string
		description    string
	}{
		{
			name:           "December25_ShouldBeSummer_NotWinter",
			date:           time.Date(2025, 12, 25, 12, 0, 0, 0, time.UTC),
			expectedSeason: "summer", // Expected for Southern hemisphere
			description:    "December 25 in Southern hemisphere should be summer, not winter",
		},
		{
			name:           "January_ShouldBeSummer_NotWinter",
			date:           time.Date(2025, 1, 15, 12, 0, 0, 0, time.UTC),
			expectedSeason: "summer",
			description:    "January in Southern hemisphere should be summer, not winter",
		},
		{
			name:           "April_ShouldBeFall_NotSpring",
			date:           time.Date(2025, 4, 15, 12, 0, 0, 0, time.UTC),
			expectedSeason: "fall",
			description:    "April in Southern hemisphere should be fall, not spring",
		},
		{
			name:           "July_ShouldBeWinter_NotSummer",
			date:           time.Date(2025, 7, 15, 12, 0, 0, 0, time.UTC),
			expectedSeason: "winter",
			description:    "July in Southern hemisphere should be winter, not summer",
		},
		{
			name:           "October_ShouldBeSpring_NotFall",
			date:           time.Date(2025, 10, 15, 12, 0, 0, 0, time.UTC),
			expectedSeason: "spring",
			description:    "October in Southern hemisphere should be spring, not fall",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Step 1: Create settings with EXISTING Northern hemisphere seasons
			// This simulates a user who has an old config with Northern seasons
			settings := &conf.SpeciesTrackingSettings{
				Enabled:              true,
				NewSpeciesWindowDays: 14,
				SyncIntervalMinutes:  60,
				SeasonalTracking: conf.SeasonalTrackingSettings{
					Enabled:    true,
					WindowDays: 21,
					Seasons:    northernHemisphereSeasons, // PRE-EXISTING Northern seasons!
				},
			}

			// Step 2: Call GetSeasonalTrackingWithHemisphere with Southern latitude
			// BUG: This should update seasons for Southern hemisphere, but it doesn't
			// because len(settings.Seasons) > 0
			hemisphereAwareSettings := *settings
			if hemisphereAwareSettings.SeasonalTracking.Enabled {
				hemisphereAwareSettings.SeasonalTracking = conf.GetSeasonalTrackingWithHemisphere(
					hemisphereAwareSettings.SeasonalTracking,
					southernLatitude,
				)
			}

			// Step 3: Create tracker from hemisphere-aware settings
			tracker := NewTrackerFromSettings(nil, &hemisphereAwareSettings)
			require.NotNil(t, tracker)

			// Step 4: Verify that seasons were correctly updated for Southern hemisphere
			// BUG: The seasons are NOT updated because GetSeasonalTrackingWithHemisphere
			// only sets seasons when len(Seasons) == 0
			//
			// Expected Southern hemisphere seasons:
			// - Spring: September 22
			// - Summer: December 21
			// - Fall: March 20
			// - Winter: June 21

			// Step 5: Check the actual season detection
			actualSeason := tracker.getCurrentSeason(tc.date)
			assert.Equal(t, tc.expectedSeason, actualSeason,
				"BUG #1524: %s - got %s instead of %s",
				tc.description, actualSeason, tc.expectedSeason)
		})
	}
}

// TestNorthernHemisphereSeasonDetection_Baseline verifies Northern hemisphere still works correctly
// This is a baseline test to ensure we don't break existing functionality when fixing #1524
func TestNorthernHemisphereSeasonDetection_Baseline(t *testing.T) {
	t.Parallel()

	// Northern hemisphere latitude (e.g., Helsinki, Finland)
	northernLatitude := 60.1699

	testCases := []struct {
		name           string
		date           time.Time
		expectedSeason string
	}{
		{
			name:           "December_ShouldBeWinter",
			date:           time.Date(2025, 12, 25, 12, 0, 0, 0, time.UTC),
			expectedSeason: "winter",
		},
		{
			name:           "January_ShouldBeWinter",
			date:           time.Date(2025, 1, 15, 12, 0, 0, 0, time.UTC),
			expectedSeason: "winter",
		},
		{
			name:           "April_ShouldBeSpring",
			date:           time.Date(2025, 4, 15, 12, 0, 0, 0, time.UTC),
			expectedSeason: "spring",
		},
		{
			name:           "July_ShouldBeSummer",
			date:           time.Date(2025, 7, 15, 12, 0, 0, 0, time.UTC),
			expectedSeason: "summer",
		},
		{
			name:           "October_ShouldBeFall",
			date:           time.Date(2025, 10, 15, 12, 0, 0, 0, time.UTC),
			expectedSeason: "fall",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			settings := &conf.SpeciesTrackingSettings{
				Enabled:              true,
				NewSpeciesWindowDays: 14,
				SyncIntervalMinutes:  60,
				SeasonalTracking: conf.SeasonalTrackingSettings{
					Enabled:    true,
					WindowDays: 21,
					Seasons:    nil, // NO custom seasons
				},
			}

			// Apply hemisphere detection
			hemisphereAwareSettings := *settings
			if hemisphereAwareSettings.SeasonalTracking.Enabled {
				hemisphereAwareSettings.SeasonalTracking = conf.GetSeasonalTrackingWithHemisphere(
					hemisphereAwareSettings.SeasonalTracking,
					northernLatitude,
				)
			}

			tracker := NewTrackerFromSettings(nil, &hemisphereAwareSettings)
			require.NotNil(t, tracker)

			actualSeason := tracker.getCurrentSeason(tc.date)
			assert.Equal(t, tc.expectedSeason, actualSeason,
				"Northern hemisphere: %s should be %s, got %s",
				tc.date.Format("January"), tc.expectedSeason, actualSeason)
		})
	}
}

// TestEquatorialSeasonDetection_Baseline verifies Equatorial region still works correctly
func TestEquatorialSeasonDetection_Baseline(t *testing.T) {
	t.Parallel()

	// Equatorial latitude (e.g., Singapore)
	equatorialLatitude := 1.3521

	testCases := []struct {
		name           string
		date           time.Time
		expectedSeason string
	}{
		{
			name:           "March_ShouldBeWet1",
			date:           time.Date(2025, 3, 15, 12, 0, 0, 0, time.UTC),
			expectedSeason: "wet1",
		},
		{
			name:           "June_ShouldBeDry1",
			date:           time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC),
			expectedSeason: "dry1",
		},
		{
			name:           "September_ShouldBeWet2",
			date:           time.Date(2025, 9, 15, 12, 0, 0, 0, time.UTC),
			expectedSeason: "wet2",
		},
		{
			name:           "December_ShouldBeDry2",
			date:           time.Date(2025, 12, 15, 12, 0, 0, 0, time.UTC),
			expectedSeason: "dry2",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			settings := &conf.SpeciesTrackingSettings{
				Enabled:              true,
				NewSpeciesWindowDays: 14,
				SyncIntervalMinutes:  60,
				SeasonalTracking: conf.SeasonalTrackingSettings{
					Enabled:    true,
					WindowDays: 21,
					Seasons:    nil, // NO custom seasons
				},
			}

			// Apply hemisphere detection
			hemisphereAwareSettings := *settings
			if hemisphereAwareSettings.SeasonalTracking.Enabled {
				hemisphereAwareSettings.SeasonalTracking = conf.GetSeasonalTrackingWithHemisphere(
					hemisphereAwareSettings.SeasonalTracking,
					equatorialLatitude,
				)
			}

			tracker := NewTrackerFromSettings(nil, &hemisphereAwareSettings)
			require.NotNil(t, tracker)

			actualSeason := tracker.getCurrentSeason(tc.date)
			assert.Equal(t, tc.expectedSeason, actualSeason,
				"Equatorial: %s should be %s, got %s",
				tc.date.Format("January"), tc.expectedSeason, actualSeason)
		})
	}
}
