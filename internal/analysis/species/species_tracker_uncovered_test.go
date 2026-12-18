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

// Test constants
const testSeasonSpring = "Spring"

// TestSpeciesTracker_loadYearlyDataFromDatabase tests loadYearlyDataFromDatabase
func TestSpeciesTracker_loadYearlyDataFromDatabase(t *testing.T) {
	t.Parallel()

	t.Run("successful load", func(t *testing.T) {
		ds := mocks.NewMockInterface(t)

		// Mock data
		yearlyData := []datastore.NewSpeciesData{
			{
				ScientificName: "Robin",
				CommonName:     "American Robin",
				FirstSeenDate:  time.Now().AddDate(0, 0, -10).Format(time.DateOnly),
			},
			{
				ScientificName: "Sparrow",
				CommonName:     "House Sparrow",
				FirstSeenDate:  time.Now().AddDate(0, 0, -5).Format(time.DateOnly),
			},
			// A row whose date does not parse is skipped, not stored as a zero time.
			{ScientificName: "Bad_Date", FirstSeenDate: "2024-13-45"},
		}

		ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, 10000, 0).
			Return(yearlyData, nil).Maybe()

		settings := &conf.SpeciesTrackingSettings{
			Enabled: true,
			YearlyTracking: conf.YearlyTrackingSettings{
				Enabled:    true,
				ResetMonth: 1,
				ResetDay:   1,
			},
		}

		tracker := NewTrackerFromSettings(ds, settings)
		now := time.Now()
		err := tracker.loadYearlyDataFromDatabase(t.Context(), now)
		require.NoError(t, err)

		// Check data was loaded
		tracker.mu.RLock()
		assert.Len(t, tracker.speciesThisYear, 2)
		assert.Contains(t, tracker.speciesThisYear, "Robin")
		assert.Contains(t, tracker.speciesThisYear, "Sparrow")
		assert.NotContains(t, tracker.speciesThisYear, "Bad_Date")
		tracker.mu.RUnlock()
	})

	t.Run("empty database preserves existing", func(t *testing.T) {
		ds := mocks.NewMockInterface(t)
		ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, 10000, 0).
			Return([]datastore.NewSpeciesData{}, nil).Maybe()

		settings := &conf.SpeciesTrackingSettings{
			Enabled: true,
			YearlyTracking: conf.YearlyTrackingSettings{
				Enabled:    true,
				ResetMonth: 1,
				ResetDay:   1,
			},
		}

		tracker := NewTrackerFromSettings(ds, settings)

		// Pre-populate some data
		tracker.speciesThisYear["Existing"] = time.Now().AddDate(0, 0, -20)

		now := time.Now()
		err := tracker.loadYearlyDataFromDatabase(t.Context(), now)
		require.NoError(t, err)

		// Check existing data preserved
		tracker.mu.RLock()
		assert.Contains(t, tracker.speciesThisYear, "Existing")
		tracker.mu.RUnlock()
	})
}

// TestSpeciesTracker_loadSeasonalDataFromDatabase tests loadSeasonalDataFromDatabase
func TestSpeciesTracker_loadSeasonalDataFromDatabase(t *testing.T) {
	t.Parallel()

	t.Run("empty database preserves existing", func(t *testing.T) {
		ds := mocks.NewMockInterface(t)
		ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, 10000, 0).
			Return([]datastore.NewSpeciesData{}, nil).Maybe()

		settings := &conf.SpeciesTrackingSettings{
			Enabled: true,
			SeasonalTracking: conf.SeasonalTrackingSettings{
				Enabled: true,
			},
		}

		tracker := NewTrackerFromSettings(ds, settings)

		// Initialize season
		tracker.seasons = map[string]seasonDates{
			testSeasonSpring: {month: 3, day: 1},
		}
		tracker.currentSeason = testSeasonSpring

		// Pre-populate some data
		if tracker.speciesBySeason == nil {
			tracker.speciesBySeason = make(map[string]map[string]time.Time)
		}
		if tracker.speciesBySeason[testSeasonSpring] == nil {
			tracker.speciesBySeason[testSeasonSpring] = make(map[string]time.Time)
		}
		tracker.speciesBySeason[testSeasonSpring]["Existing"] = time.Now().AddDate(0, 0, -10)

		now := time.Now()
		err := tracker.loadSeasonalDataFromDatabase(t.Context(), now)
		require.NoError(t, err)

		// Check existing data preserved
		tracker.mu.RLock()
		defer tracker.mu.RUnlock()
		require.NotNil(t, tracker.speciesBySeason[testSeasonSpring])
		assert.Contains(t, tracker.speciesBySeason[testSeasonSpring], "Existing")
	})
}

// TestSpeciesTracker_getSeasonDateRange tests getSeasonDateRange
func TestSpeciesTracker_getSeasonDateRange(t *testing.T) {
	t.Parallel()

	t.Run("spring season", func(t *testing.T) {
		ds := mocks.NewMockInterface(t)
		settings := &conf.SpeciesTrackingSettings{
			SeasonalTracking: conf.SeasonalTrackingSettings{
				Enabled: true,
			},
		}

		tracker := NewTrackerFromSettings(ds, settings)
		tracker.seasons = map[string]seasonDates{
			testSeasonSpring: {month: 3, day: 1},
		}
		tracker.currentSeason = testSeasonSpring
		// A past tracker year must not shift the season range, which depends on now only
		tracker.SetCurrentYearForTesting(2020)

		now := time.Date(2024, 4, 15, 12, 0, 0, 0, time.UTC)
		start, end := tracker.getSeasonDateRange(testSeasonSpring, now)
		assert.Equal(t, "2024-03-01", start)
		assert.Equal(t, "2024-05-31", end)
	})

	t.Run("winter season crossing year", func(t *testing.T) {
		ds := mocks.NewMockInterface(t)
		settings := &conf.SpeciesTrackingSettings{
			SeasonalTracking: conf.SeasonalTrackingSettings{
				Enabled: true,
			},
		}

		tracker := NewTrackerFromSettings(ds, settings)
		tracker.seasons = map[string]seasonDates{
			"Winter": {month: 12, day: 1},
		}
		tracker.currentSeason = "Winter"

		// In December - winter extends to next year
		now := time.Date(2024, 12, 15, 0, 0, 0, 0, time.UTC)
		start, end := tracker.getSeasonDateRange("Winter", now)
		assert.Equal(t, "2024-12-01", start)
		assert.Equal(t, "2025-02-28", end)
	})

	t.Run("no current season", func(t *testing.T) {
		ds := mocks.NewMockInterface(t)
		settings := &conf.SpeciesTrackingSettings{
			SeasonalTracking: conf.SeasonalTrackingSettings{
				Enabled: true,
			},
		}

		tracker := NewTrackerFromSettings(ds, settings)
		tracker.currentSeason = ""

		now := time.Now()
		start, end := tracker.getSeasonDateRange("", now)
		assert.Empty(t, start)
		assert.Empty(t, end)
	})

	t.Run("invalid season format", func(t *testing.T) {
		ds := mocks.NewMockInterface(t)
		settings := &conf.SpeciesTrackingSettings{}

		tracker := NewTrackerFromSettings(ds, settings)
		tracker.seasons = map[string]seasonDates{
			"BadSeason": {month: 0, day: 0}, // Invalid
		}
		tracker.currentSeason = "BadSeason"

		now := time.Now()
		start, end := tracker.getSeasonDateRange("BadSeason", now)
		assert.Empty(t, start)
		assert.Empty(t, end)
	})
}
