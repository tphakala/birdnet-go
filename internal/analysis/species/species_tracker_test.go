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

// Test constants for time windows
const (
	newSpeciesWindow = 14 // Default window for considering species "new"
	syncIntervalMins = 60 // Default sync interval in minutes
)

func TestSpeciesTracker_PruneOldEntries(t *testing.T) {
	ds := mocks.NewMockInterface(t)
	historicalData := []datastore.NewSpeciesData{
		{
			ScientificName: "Very Old Species",
			FirstSeenDate:  time.Now().AddDate(-11, 0, 0).Format(time.DateOnly), // 11 years ago (should be pruned)
		},
		{
			ScientificName: "Old Species",
			FirstSeenDate:  time.Now().AddDate(0, 0, -30).Format(time.DateOnly), // 30 days ago (should NOT be pruned)
		},
		{
			ScientificName: "Recent Species",
			FirstSeenDate:  time.Now().AddDate(0, 0, -5).Format(time.DateOnly), // 5 days ago (should NOT be pruned)
		},
	}
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return(historicalData, nil).Maybe()
	// BG-17: InitFromDatabase now loads notification history
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	// BG-17: CleanupOldNotificationRecords deletes from database
	ds.On("DeleteExpiredNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return(int64(0), nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: newSpeciesWindow,
		SyncIntervalMinutes:  syncIntervalMins,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled: false,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled: false,
		},
	}
	tracker := NewTrackerFromSettings(ds, settings)
	err := tracker.InitFromDatabase()
	require.NoError(t, err)

	// Initial species count
	assert.Equal(t, 3, tracker.GetSpeciesCount(), "Expected 3 species initially")

	// Prune old entries (only entries older than 10 years should be pruned for lifetime tracking)
	pruned := tracker.PruneOldEntries()
	assert.Equal(t, 1, pruned, "Expected 1 species to be pruned (11 years old)")

	// Should have both recent and 30-day-old species left
	assert.Equal(t, 2, tracker.GetSpeciesCount(), "Expected 2 species after pruning")

	// Both remaining species should still be tracked
	status := tracker.GetSpeciesStatus("Recent Species", time.Now())
	assert.True(t, status.IsNew, "Recent species should still be marked as new after pruning")

	status30Days := tracker.GetSpeciesStatus("Old Species", time.Now())
	assert.False(t, status30Days.IsNew, "30-day-old species should not be new but should still be tracked")
}

// Benchmark tests
func BenchmarkSpeciesTracker_GetSpeciesStatus(b *testing.B) {
	ds := mocks.NewMockInterface(b)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()
	// BG-17: InitFromDatabase now loads notification history
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: newSpeciesWindow,
		SyncIntervalMinutes:  syncIntervalMins,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled: false,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled: false,
		},
	}
	tracker := NewTrackerFromSettings(ds, settings)
	if err := tracker.InitFromDatabase(); err != nil {
		b.Fatalf("Failed to initialize tracker from database: %v", err)
	}

	// Pre-populate with some species
	currentTime := time.Now()
	species := make([]string, 100)
	for i := range 100 {
		species[i] = fmt.Sprintf("Species%d", i)
		tracker.UpdateSpecies(species[i], currentTime.AddDate(0, 0, -i))
	}

	b.ResetTimer()
	b.ReportAllocs()

	// Go 1.24: Use b.Loop() instead of manual for i := 0; i < b.N; i++
	i := 0
	for b.Loop() {
		_ = tracker.GetSpeciesStatus(species[i%100], currentTime)
		i++
	}
}

func BenchmarkSpeciesTracker_ConcurrentOperations(b *testing.B) {
	ds := mocks.NewMockInterface(b)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()
	// BG-17: InitFromDatabase now loads notification history
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: newSpeciesWindow,
		SyncIntervalMinutes:  syncIntervalMins,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled: false,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled: false,
		},
	}
	tracker := NewTrackerFromSettings(ds, settings)
	if err := tracker.InitFromDatabase(); err != nil {
		b.Fatalf("Failed to initialize tracker from database: %v", err)
	}

	// Pre-populate with some species
	currentTime := time.Now()
	species := make([]string, 50)
	for i := range 50 {
		species[i] = fmt.Sprintf("Species%d", i)
		tracker.UpdateSpecies(species[i], currentTime)
	}

	// Pre-generate new species names before benchmark to avoid string formatting overhead
	newSpeciesNames := make([]string, b.N)
	for i := 0; i < b.N; i++ { //nolint:gocritic // setup loop for benchmark data, not benchmark iteration
		newSpeciesNames[i] = fmt.Sprintf("NewSpecies%d", i)
	}

	b.ResetTimer()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			if i%2 == 0 {
				_ = tracker.GetSpeciesStatus(species[i%50], currentTime)
			} else {
				tracker.UpdateSpecies(newSpeciesNames[i%len(newSpeciesNames)], currentTime)
			}
			i++
		}
	})
}

// Multi-period tracking tests

func TestMultiPeriodTracking_SeasonalTracking(t *testing.T) {
	t.Parallel()

	ds := mocks.NewMockInterface(t)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()
	// BG-17: InitFromDatabase requires notification history
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 14,
		SyncIntervalMinutes:  60,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled: false,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled:    true,
			WindowDays: 21,
			Seasons: map[string]conf.Season{
				"spring": {StartMonth: 3, StartDay: 20},
				"summer": {StartMonth: 6, StartDay: 21},
				"fall":   {StartMonth: 9, StartDay: 22},
				"winter": {StartMonth: 12, StartDay: 21},
			},
		},
	}

	tracker := NewTrackerFromSettings(ds, settings)
	err := tracker.InitFromDatabase()
	require.NoError(t, err, "Expected tracker initialization to succeed")

	// Test during spring season (April)
	springTime := time.Date(2024, 4, 15, 12, 0, 0, 0, time.UTC)
	speciesName := "Turdus migratorius"

	// First detection in spring - should be marked as new
	isNew := tracker.UpdateSpecies(speciesName, springTime)
	assert.True(t, isNew, "Expected first detection to be marked as new species")

	status := tracker.GetSpeciesStatus(speciesName, springTime)

	// Verify seasonal tracking behavior
	assert.True(t, status.IsNewThisSeason, "Expected species to be marked as new this season")
	assert.Equal(t, 0, status.DaysThisSeason, "Expected DaysThisSeason to be 0 for first seasonal detection")
	assert.Equal(t, "spring", status.CurrentSeason, "Expected current season to be 'spring'")
}

func TestSeasonDetection(t *testing.T) {
	t.Parallel()
	ds := mocks.NewMockInterface(t)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 14,
		SyncIntervalMinutes:  60,
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled:    true,
			WindowDays: 21,
			Seasons: map[string]conf.Season{
				"spring": {StartMonth: 3, StartDay: 20},
				"summer": {StartMonth: 6, StartDay: 21},
				"fall":   {StartMonth: 9, StartDay: 22},
				"winter": {StartMonth: 12, StartDay: 21},
			},
		},
	}

	tracker := NewTrackerFromSettings(ds, settings)

	testCases := []struct {
		name           string
		date           time.Time
		expectedSeason string
	}{
		{"winter_january", time.Date(2024, 1, 15, 12, 0, 0, 0, time.UTC), "winter"},
		{"spring_march", time.Date(2024, 3, 25, 12, 0, 0, 0, time.UTC), "spring"},
		{"summer_june", time.Date(2024, 6, 25, 12, 0, 0, 0, time.UTC), "summer"},
		{"fall_september", time.Date(2024, 9, 25, 12, 0, 0, 0, time.UTC), "fall"},
		{"winter_december", time.Date(2024, 12, 25, 12, 0, 0, 0, time.UTC), "winter"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Remove t.Parallel() since getCurrentSeason is not thread-safe for internal methods
			// It modifies cache fields without holding the mutex
			tracker.mu.Lock()
			season := tracker.getCurrentSeason(tc.date)
			tracker.mu.Unlock()
			assert.Equal(t, tc.expectedSeason, season,
				"Expected season '%s' for date %s, got '%s'",
				tc.expectedSeason, tc.date.Format(time.DateOnly), season)
		})
	}
}

func TestMultiPeriodTracking_SeasonTransition(t *testing.T) {
	t.Parallel()

	ds := mocks.NewMockInterface(t)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()
	// BG-17: InitFromDatabase requires notification history
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	// Mock should return empty data so the test scenario works as expected
	// The test wants to simulate first detection in spring, then check status in summer
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 30,
		SyncIntervalMinutes:  60,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled:    true,
			ResetMonth: 1,
			ResetDay:   1,
			WindowDays: 30,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled:    true,
			WindowDays: 21,
			Seasons: map[string]conf.Season{
				"spring": {StartMonth: 3, StartDay: 20},
				"summer": {StartMonth: 6, StartDay: 21},
				"fall":   {StartMonth: 9, StartDay: 22},
				"winter": {StartMonth: 12, StartDay: 21},
			},
		},
	}

	tracker := NewTrackerFromSettings(ds, settings)
	tracker.SetCurrentYearForTesting(2024) // Set to 2024 for test dates
	err := tracker.initFromDatabaseContext(t.Context(), time.Date(2024, 4, 15, 12, 0, 0, 0, time.UTC))
	require.NoError(t, err)

	speciesName := "Hirundo rustica" // Barn Swallow

	// First seen in spring
	springTime := time.Date(2024, 4, 15, 12, 0, 0, 0, time.UTC)
	tracker.UpdateSpecies(speciesName, springTime)

	// Check in summer (after season transition)
	summerTime := time.Date(2024, 7, 15, 12, 0, 0, 0, time.UTC)
	status := tracker.GetSpeciesStatus(speciesName, summerTime)

	// Should be new this season (first time in summer)
	assert.True(t, status.IsNewThisSeason, "Expected species to be new this season after season transition")
	assert.Equal(t, "summer", status.CurrentSeason, "Expected current season to be 'summer'")

	// Should not be new this year (91 days > 30 day window)
	assert.False(t, status.IsNewThisYear, "Expected species to not be new this year (91 days > 30 day window)")
	assert.Equal(t, 91, status.DaysThisYear, "Expected DaysThisYear to be 91 (days since April 15)")

	// Now detect it in summer
	tracker.UpdateSpecies(speciesName, summerTime)

	// Check status later in summer
	laterSummerTime := time.Date(2024, 8, 1, 12, 0, 0, 0, time.UTC)
	status = tracker.GetSpeciesStatus(speciesName, laterSummerTime)

	// Should now have records for both seasons
	assert.Equal(t, 17, status.DaysThisSeason, "Expected DaysThisSeason to be 17 (days since July 15)")
}

func TestMultiPeriodTracking_YearReset(t *testing.T) {
	t.Parallel()
	ds := mocks.NewMockInterface(t)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()
	// BG-17: InitFromDatabase requires notification history
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 365, // Long window so it doesn't interfere
		SyncIntervalMinutes:  60,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled:    true,
			ResetMonth: 1,
			ResetDay:   1,
			WindowDays: 30,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled: false,
		},
	}

	// Create tracker and set to 2023 to simulate starting in previous year
	tracker := NewTrackerFromSettings(ds, settings)
	tracker.SetCurrentYearForTesting(2023) // Use test helper method
	err := tracker.initFromDatabaseContext(t.Context(), time.Date(2023, 6, 15, 12, 0, 0, 0, time.UTC))
	require.NoError(t, err)

	speciesName := "Poecile palustris"

	// First detection in 2023
	year2023Time := time.Date(2023, 6, 15, 12, 0, 0, 0, time.UTC)
	tracker.UpdateSpecies(speciesName, year2023Time)

	// Verify state after 2023 detection
	status := tracker.GetSpeciesStatus(speciesName, year2023Time)
	assert.True(t, status.IsNewThisYear, "Expected species to be new in 2023 when first detected")
	assert.Equal(t, 0, status.DaysThisYear, "Expected DaysThisYear to be 0 in 2023")

	// Check in 2024 (after year transition) - this should trigger yearly reset
	year2024Time := time.Date(2024, 6, 15, 12, 0, 0, 0, time.UTC)
	status = tracker.GetSpeciesStatus(speciesName, year2024Time)

	// After year reset, species should be "new this year" because it wasn't detected in 2024 yet
	assert.True(t, status.IsNewThisYear, "Expected species to be new this year after yearly reset. DaysThisYear=%d", status.DaysThisYear)
	assert.Equal(t, 0, status.DaysThisYear, "Expected DaysThisYear to be 0 after yearly reset")

	// Now detect it in 2024
	tracker.UpdateSpecies(speciesName, year2024Time)

	// Check status after detection in 2024
	status = tracker.GetSpeciesStatus(speciesName, year2024Time)

	// Should still be new this year (first detection in 2024)
	assert.True(t, status.IsNewThisYear, "Expected species to be new this year after first detection in 2024")
	assert.Equal(t, 0, status.DaysThisYear, "Expected DaysThisYear to be 0 (just detected)")

	// Should not be new lifetime (seen in 2023)
	assert.False(t, status.IsNew, "Expected species to not be new (lifetime) - seen in previous year")

	// Days since first should be 365 (roughly)
	expectedDays := 365
	assert.InDelta(t, expectedDays, status.DaysSinceFirst, 1, "Expected DaysSinceFirst to be around %d", expectedDays)

	// Test that species becomes "not new this year" after the yearly window expires
	laterTime := year2024Time.AddDate(0, 0, 35) // 35 days later (beyond 30-day window)
	status = tracker.GetSpeciesStatus(speciesName, laterTime)

	assert.False(t, status.IsNewThisYear, "Expected species to not be new this year after yearly window expires")
	assert.Equal(t, 35, status.DaysThisYear, "Expected DaysThisYear to be 35")
}
