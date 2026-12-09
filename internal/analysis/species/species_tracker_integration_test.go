// new_species_tracker_integration_test.go
// Integration tests for complete species tracking workflow
package species

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/datastore/mocks"
)

// TestFullWorkflow_YearlyTracking tests yearly tracking workflow
// CRITICAL: Tests yearly resets and transitions
func TestFullWorkflow_YearlyTracking(t *testing.T) {
	t.Parallel()

	// Create mock datastore
	ds := mocks.NewMockInterface(t)

	// Setup mock responses for yearly data
	yearlyData := []datastore.NewSpeciesData{
		{
			ScientificName: "Species_2024",
			FirstSeenDate:  "2024-03-15",
		},
	}

	// Set up mocks carefully to match actual implementation behavior
	// For lifetime tracking (GetNewSpeciesDetections), return empty to simulate
	// that this species has never been seen before in lifetime tracking
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return([]datastore.NewSpeciesData{}, nil).Maybe()
	// BG-17: InitFromDatabase requires notification history
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()

	// For yearly tracking, return the species data for 2024
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, "2024-01-01", "2024-12-31", mock.Anything, mock.Anything).Return(yearlyData, nil).Once()

	// Default handler for other period queries
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return([]datastore.NewSpeciesData{}, nil).Maybe()

	// Verify all mock expectations are met
	t.Cleanup(func() { ds.AssertExpectations(t) })

	// Configure for yearly tracking
	settings := &conf.SpeciesTrackingSettings{
		Enabled: true,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled:    true,
			ResetMonth: 1,
			ResetDay:   1,
		},
		NewSpeciesWindowDays: 7,
	}

	tracker := NewTrackerFromSettings(ds, settings)
	require.NotNil(t, tracker)

	// Set current year for testing
	tracker.SetCurrentYearForTesting(2024)

	// Load the 2024 yearly data at a fixed instant (InitFromDatabase reads the real clock)
	tracker.mu.Lock()
	err := tracker.loadYearlyDataFromDatabase(t.Context(), time.Date(2024, 6, 15, 0, 0, 0, 0, time.UTC))
	tracker.mu.Unlock()
	require.NoError(t, err)

	// Check species from current year
	// Species_2024 was loaded into yearly tracking (seen on 2024-03-15)
	// but NOT into lifetime tracking (it's considered a completely new species lifetime-wise)
	// When checking on 2024-06-15 (3 months later), with a 7-day window:
	// - Lifetime: IsNew = true (never seen before in lifetime)
	// - Yearly: IsNewThisYear = false (seen earlier this year, beyond 7-day window)
	status := tracker.GetSpeciesStatus("Species_2024", time.Date(2024, 6, 15, 0, 0, 0, 0, time.UTC))
	// The main IsNew flag represents lifetime tracking, so it should be true
	assert.True(t, status.IsNew, "Species never seen in lifetime should be new")
	assert.False(t, status.IsNewThisYear, "Species from earlier in year should not be new this year")

	// Add a new species in 2024
	isNew, _ := tracker.CheckAndUpdateSpecies("New_2024", time.Date(2024, 8, 1, 0, 0, 0, 0, time.UTC))
	assert.True(t, isNew, "New species in 2024 should be new")

	// Simulate year transition to 2025 through the live path: the first detection
	// dated in 2025 must reset the yearly set.
	const newYearSpecies = "New_2025"
	tracker.UpdateSpecies(newYearSpecies, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))

	// Assert the reset before any further tracker call: GetSpeciesStatus would reset on its own.
	tracker.mu.RLock()
	gotYear := tracker.currentYear
	gotSet := slices.Collect(maps.Keys(tracker.speciesThisYear))
	tracker.mu.RUnlock()
	assert.Equal(t, 2025, gotYear, "Detection dated in 2025 should advance the tracking year")
	assert.ElementsMatch(t, []string{newYearSpecies}, gotSet, "Previous year's species should be cleared by the reset")

	// Previous year's species should now be new this year
	status = tracker.GetSpeciesStatus("Species_2024", time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC))
	assert.True(t, status.IsNewThisYear, "Previous year's species should be new this year after the reset")
	assert.Nil(t, status.FirstThisYear, "Previous year's species should have no first-this-year date after the reset")

	t.Log("✓ Yearly tracking workflow completed successfully")
}

// TestInitFromDatabase_SeasonalHistoryReachesStatus checks that seasonal history
// loaded from the database shows up in GetSpeciesStatus.
func TestInitFromDatabase_SeasonalHistoryReachesStatus(t *testing.T) {
	t.Parallel()

	// Create mock datastore
	ds := mocks.NewMockInterface(t)

	// Setup mock for seasonal data
	springData := []datastore.NewSpeciesData{
		{
			ScientificName: "Spring_Bird",
			FirstSeenDate:  "2024-04-15",
		},
	}

	// Mock will return seasonal data
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(springData, nil).Maybe()
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return([]datastore.NewSpeciesData{}, nil).Maybe()

	// Verify all mock expectations are met
	t.Cleanup(func() { ds.AssertExpectations(t) })

	// Configure for seasonal tracking
	settings := &conf.SpeciesTrackingSettings{
		Enabled: true,
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled:    true,
			WindowDays: 7, // Set seasonal window days explicitly
		},
		NewSpeciesWindowDays: 7,
	}

	tracker := NewTrackerFromSettings(ds, settings)
	require.NotNil(t, tracker)

	err := tracker.InitFromDatabase()
	require.NoError(t, err)

	// Check spring bird in spring
	// Spring_Bird was loaded into seasonal tracking with FirstSeenDate of 2024-04-15
	// but NOT into lifetime tracking (empty from GetNewSpeciesDetections)
	// Checking on 2024-04-20 (5 days later) with 7-day window:
	status := tracker.GetSpeciesStatus("Spring_Bird", time.Date(2024, 4, 20, 0, 0, 0, 0, time.UTC))
	// The main IsNew flag represents lifetime tracking - should be true (never seen in lifetime)
	assert.True(t, status.IsNew, "Spring bird never seen in lifetime should be new")
	// Check seasonal status - should be true since within 7-day window
	assert.True(t, status.IsNewThisSeason, "Spring bird within window should be new this season")
	assert.Equal(t, 5, status.DaysThisSeason, "Should be 5 days since first seen this season")
}

// TestFullWorkflow_CombinedTracking tests all tracking modes together
// CRITICAL: Tests interaction between yearly and seasonal tracking
func TestFullWorkflow_CombinedTracking(t *testing.T) {
	t.Parallel()

	// Create mock datastore
	ds := mocks.NewMockInterface(t)

	// Setup default mock responses
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return([]datastore.NewSpeciesData{}, nil).Maybe()
	// BG-17: InitFromDatabase requires notification history
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return([]datastore.NewSpeciesData{}, nil).Maybe()

	// Verify all mock expectations are met
	t.Cleanup(func() { ds.AssertExpectations(t) })

	// Enable all tracking modes
	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 7,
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

	// Initialize tracker
	err := tracker.InitFromDatabase()
	require.NoError(t, err)

	currentTime := time.Now()

	// Test new species detection across all modes
	isNew, days := tracker.CheckAndUpdateSpecies("Brand_New_Bird", currentTime)
	assert.True(t, isNew, "Brand new bird should be new")
	assert.Equal(t, 0, days)

	// Verify it's tracked in all modes
	currentSeason := tracker.computeCurrentSeason(currentTime)
	tracker.mu.RLock()
	_, existsLifetime := tracker.speciesFirstSeen["Brand_New_Bird"]
	_, existsYearly := tracker.speciesThisYear["Brand_New_Bird"]
	seasonMap, seasonExists := tracker.speciesBySeason[currentSeason]
	var existsSeasonal bool
	if seasonExists && seasonMap != nil {
		_, existsSeasonal = seasonMap["Brand_New_Bird"]
	}
	tracker.mu.RUnlock()

	assert.True(t, existsLifetime, "Should be tracked in lifetime")
	assert.True(t, existsYearly, "Should be tracked in yearly")
	assert.True(t, existsSeasonal, "Should be tracked in seasonal")

	// Test concurrent operations across all modes
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			// Mix different operations
			switch id % 3 {
			case 0:
				// New detection
				species := fmt.Sprintf("Multi_Species_%d", id)
				tracker.CheckAndUpdateSpecies(species, currentTime)
			case 1:
				// Status check
				tracker.GetSpeciesStatus("Brand_New_Bird", currentTime)
			case 2:
				// Update existing
				tracker.UpdateSpecies("Brand_New_Bird", currentTime)
			}
		}(i)
	}
	wg.Wait()
}

// TestFullWorkflow_NotificationSystem tests notification deduplication
// CRITICAL: Tests notification record management
func TestFullWorkflow_NotificationSystem(t *testing.T) {
	t.Parallel()

	ds := mocks.NewMockInterface(t)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return([]datastore.NewSpeciesData{}, nil).Maybe()
	// BG-17: InitFromDatabase requires notification history
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return([]datastore.NewSpeciesData{}, nil).Maybe()
	// BG-17: RecordNotificationSent saves to database
	ds.On("SaveNotificationHistory", mock.Anything, mock.AnythingOfType("*datastore.NotificationHistory")).Return(nil).Maybe()
	// BG-17: CleanupOldNotificationRecords deletes from database
	ds.On("DeleteExpiredNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).Return(int64(0), nil).Maybe()

	// Verify all mock expectations are met
	t.Cleanup(func() { ds.AssertExpectations(t) })

	settings := &conf.SpeciesTrackingSettings{
		Enabled:                      true,
		NewSpeciesWindowDays:         7,
		NotificationSuppressionHours: 168, // 7 days - required for notification system to work
	}

	tracker := NewTrackerFromSettings(ds, settings)
	require.NotNil(t, tracker)

	currentTime := time.Now()

	// First detection should be new
	isNew, _ := tracker.CheckAndUpdateSpecies("Notifiable_Species", currentTime)
	assert.True(t, isNew, "First detection should be new")

	// Record that notification was sent
	tracker.RecordNotificationSent("Notifiable_Species", currentTime)

	// Check notification record exists
	tracker.mu.RLock()
	lastSent, exists := tracker.notificationLastSent["Notifiable_Species"]
	tracker.mu.RUnlock()

	assert.True(t, exists, "Notification record should exist")
	assert.Equal(t, currentTime.Unix(), lastSent.Unix(), "Notification time should match")

	// Test cleanup of old notification records
	tracker.mu.Lock()
	// Add old notification records
	tracker.notificationLastSent["Old_Species_1"] = currentTime.Add(-30 * 24 * time.Hour)
	tracker.notificationLastSent["Old_Species_2"] = currentTime.Add(-15 * 24 * time.Hour)
	tracker.notificationLastSent["Recent_Species"] = currentTime.Add(-1 * time.Hour)

	tracker.cleanupOldNotificationRecordsLocked(currentTime)
	tracker.mu.Unlock()

	// Check cleanup results
	tracker.mu.RLock()
	_, exists1 := tracker.notificationLastSent["Old_Species_1"]
	_, exists2 := tracker.notificationLastSent["Old_Species_2"]
	_, exists3 := tracker.notificationLastSent["Recent_Species"]
	tracker.mu.RUnlock()

	assert.False(t, exists1, "Very old notification record should be removed")
	assert.False(t, exists2, "Old notification record should be removed")
	assert.True(t, exists3, "Recent notification record should be kept")

	t.Log("✓ Notification system workflow completed successfully")
}
