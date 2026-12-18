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

// TestWinterSeasonAdjustmentBug tests which months shift a season start back a
// year: a season that starts in October to December is still running in
// January to May, and a season that starts earlier in the year is not.
func TestWinterSeasonAdjustmentBug(t *testing.T) {
	t.Parallel()

	tracker := NewTrackerFromSettings(nil, &conf.SpeciesTrackingSettings{Enabled: true})
	require.NotNil(t, tracker)

	testCases := []struct {
		month        time.Month
		seasonMonth  time.Month
		shouldAdjust bool
		description  string
	}{
		{time.January, time.December, true, "January should adjust"},
		{time.February, time.December, true, "February should adjust"},
		{time.March, time.December, true, "March should adjust"},
		{time.April, time.December, true, "April should adjust"},
		{time.May, time.December, true, "May should adjust"},
		{time.June, time.December, false, "June should NOT adjust"},
		{time.July, time.December, false, "July should NOT adjust"},
		{time.August, time.December, false, "August should NOT adjust"},
		{time.September, time.December, false, "September should NOT adjust"},
		{time.October, time.December, false, "October should NOT adjust"},
		{time.November, time.December, false, "November should NOT adjust"},
		{time.December, time.December, false, "December should NOT adjust"},
		{time.January, time.September, false, "a September season should NOT adjust in January"},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			testTime := time.Date(2024, tc.month, 15, 10, 0, 0, 0, time.UTC)
			assert.Equal(t, tc.shouldAdjust, tracker.shouldAdjustYearForSeason(testTime, tc.seasonMonth, false), tc.description)
		})
	}
}

// TestCacheCleanup tests the cache cleanup mechanism
func TestCacheCleanup(t *testing.T) {
	t.Parallel()

	ds := mocks.NewMockInterface(t)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 14,
		SyncIntervalMinutes:  60,
	}

	tracker := NewTrackerFromSettings(ds, settings)
	err := tracker.InitFromDatabase()
	require.NoError(t, err)

	currentTime := time.Now()

	// Add many species to trigger cache growth
	for i := range 1100 {
		species := fmt.Sprintf("Species%d", i)
		tracker.UpdateSpecies(species, currentTime)
		tracker.GetSpeciesStatus(species, currentTime)
	}

	// Force cache cleanup by getting status with future time
	futureTime := currentTime.Add(10 * time.Minute)
	tracker.GetSpeciesStatus("TriggerCleanup", futureTime)

	// Check that cache was cleaned (should be under max size)
	tracker.mu.Lock()
	cacheSize := len(tracker.statusCache)
	tracker.mu.Unlock()

	assert.LessOrEqual(t, cacheSize, 1000, "Cache should be cleaned to max size")
}

// TestNotificationSuppressionWithNegativeValue tests negative suppression hours
func TestNotificationSuppressionWithNegativeValue(t *testing.T) {
	t.Parallel()

	ds := mocks.NewMockInterface(t)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.AnythingOfType("string"), mock.AnythingOfType("string"), mock.AnythingOfType("int"), mock.AnythingOfType("int")).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()
	ds.On("SaveNotificationHistory", mock.Anything, mock.AnythingOfType("*datastore.NotificationHistory")).
		Return(nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:                      true,
		NewSpeciesWindowDays:         14,
		SyncIntervalMinutes:          60,
		NotificationSuppressionHours: -1, // Negative value should use default
	}

	tracker := NewTrackerFromSettings(ds, settings)

	// Check that default was applied
	tracker.mu.Lock()
	suppressionWindow := tracker.notificationSuppressionWindow
	tracker.mu.Unlock()

	assert.Equal(t, 168*time.Hour, suppressionWindow, "Negative value should use default 168 hours")
}
