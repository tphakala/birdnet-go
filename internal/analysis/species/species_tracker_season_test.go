package species

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/tphakala/birdnet-go/internal/conf"
)

// TestEquatorialSeasonTracking verifies that equatorial regions with wet/dry seasons work correctly
func TestEquatorialSeasonTracking(t *testing.T) {
	t.Parallel()

	// Create tracker with equatorial seasons
	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 7,
		SyncIntervalMinutes:  60,
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled:    true,
			WindowDays: 7,
			Seasons: map[string]conf.Season{
				"wet1": {StartMonth: 3, StartDay: 1},  // March-May wet season
				"dry1": {StartMonth: 6, StartDay: 1},  // June-August dry season
				"wet2": {StartMonth: 9, StartDay: 1},  // September-November wet season
				"dry2": {StartMonth: 12, StartDay: 1}, // December-February dry season
			},
		},
	}
	tracker := NewTrackerFromSettings(nil, settings)

	testCases := []struct {
		date           time.Time
		expectedSeason string
		description    string
	}{
		{
			date:           time.Date(2024, 3, 15, 10, 0, 0, 0, time.UTC),
			expectedSeason: "wet1",
			description:    "March should be in first wet season",
		},
		{
			date:           time.Date(2024, 6, 15, 10, 0, 0, 0, time.UTC),
			expectedSeason: "dry1",
			description:    "June should be in first dry season",
		},
		{
			date:           time.Date(2024, 9, 15, 10, 0, 0, 0, time.UTC),
			expectedSeason: "wet2",
			description:    "September should be in second wet season",
		},
		{
			date:           time.Date(2024, 12, 15, 10, 0, 0, 0, time.UTC),
			expectedSeason: "dry2",
			description:    "December should be in second dry season",
		},
		{
			date:           time.Date(2024, 1, 15, 10, 0, 0, 0, time.UTC),
			expectedSeason: "dry2",
			description:    "January should be in second dry season (continuing from December)",
		},
		{
			date:           time.Date(2024, 2, 28, 10, 0, 0, 0, time.UTC),
			expectedSeason: "dry2",
			description:    "February should be in second dry season",
		},
		{
			date:           time.Date(2024, 4, 1, 10, 0, 0, 0, time.UTC),
			expectedSeason: "wet1",
			description:    "April should be in first wet season",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			tracker.mu.Lock()
			season := tracker.computeCurrentSeason(tc.date)
			tracker.mu.Unlock()

			assert.Equal(t, tc.expectedSeason, season, tc.description)
		})
	}
}
