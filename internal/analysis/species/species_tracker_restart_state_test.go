// species_tracker_restart_state_test.go
//
// Test suite for validating species tracker behavior on restart and initialization.
// These tests specifically address BG-17: Species tracker losing state on restart,
// causing false "New Species" notifications after upgrade.
//
// Test Organization:
// 1. Initialization With Loaded History
// 2. InitFromDatabase Failure Scenarios
// 3. Defensive Code Validation
// 4. Recovery Scenarios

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
	"github.com/tphakala/birdnet-go/internal/errors"
)

// =============================================================================
// 1. Initialization With Loaded History
// =============================================================================

// TestCorrectBehaviorWithInitialization validates CORRECT behavior when InitFromDatabase succeeds
func TestCorrectBehaviorWithInitialization(t *testing.T) {
	t.Parallel()

	// Setup: Species detected 20 days ago (OUTSIDE the 14-day "new" window)
	ds := mocks.NewMockInterface(t)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{
			{ScientificName: "Branta canadensis", FirstSeenDate: "2024-10-01"}, // 20 days ago
		}, nil).Maybe()
	// BG-17: InitFromDatabase requires notification history
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 14,
		SyncIntervalMinutes:  60,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled:    false,
			WindowDays: 7,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled: false,
		},
	}

	tracker := NewTrackerFromSettings(ds, settings)

	// CORRECT: Call InitFromDatabase
	err := tracker.InitFromDatabase()
	require.NoError(t, err, "InitFromDatabase should succeed")

	// Verify tracker loaded data
	assert.Equal(t, 1, tracker.GetSpeciesCount(), "Tracker should have loaded 1 species from database")

	// Detect the species again (today - 20 days after first detection)
	detectionTime := time.Date(2024, 10, 21, 10, 0, 0, 0, time.UTC)
	isNew, days := tracker.CheckAndUpdateSpecies("Branta canadensis", detectionTime)

	// CORRECT: Should NOT be new (20 days old, OUTSIDE 14-day window)
	assert.False(t, isNew, "Known species outside new window should not be marked as new after successful init")
	assert.Equal(t, 20, days, "Should show 20 days since first seen")

	// Verify status
	status := tracker.GetSpeciesStatus("Branta canadensis", detectionTime)
	assert.False(t, status.IsNew, "Status should show IsNew=false for known species outside window")
	assert.Equal(t, 20, status.DaysSinceFirst, "Status should show correct days since first")
}

// =============================================================================
// 2. InitFromDatabase Failure Scenarios
// =============================================================================

// TestInitFromDatabase_GetNewSpeciesDetectionsError validates behavior when database query fails
func TestInitFromDatabase_GetNewSpeciesDetectionsError(t *testing.T) {
	t.Parallel()

	ds := mocks.NewMockInterface(t)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{}, errors.NewStd("database connection failed"))

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 14,
		SyncIntervalMinutes:  60,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled:    false,
			WindowDays: 7,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled: false,
		},
	}

	tracker := NewTrackerFromSettings(ds, settings)

	// Should return error
	err := tracker.InitFromDatabase()
	require.ErrorContains(t, err, "failed to load lifetime species data", "Error should be descriptive")
	require.ErrorContains(t, err, "database connection failed", "Error should wrap the query error")

	// Tracker should have empty map
	assert.Equal(t, 0, tracker.GetSpeciesCount(), "Tracker should have empty map after failed init")

	// Subsequent detection should treat as new (bug behavior)
	detectionTime := time.Now()
	isNew, _ := tracker.CheckAndUpdateSpecies("Test species", detectionTime)
	assert.True(t, isNew, "Empty tracker treats all species as new")

	// The status reports the current detection as first seen, not a historical date
	status := tracker.GetSpeciesStatus("Test species", detectionTime)
	assert.True(t, status.IsNew, "Status shows IsNew=true after a failed init")
	assert.Equal(t, detectionTime, status.FirstSeenTime, "FirstSeenTime set to current detection (not historical)")
}

// TestInitFromDatabase_EmptyDatabaseResults validates behavior when database returns empty results
func TestInitFromDatabase_EmptyDatabaseResults(t *testing.T) {
	t.Parallel()

	ds := mocks.NewMockInterface(t)
	// Database returns empty slice (no error, just no data)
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
			Enabled:    false,
			WindowDays: 7,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled: false,
		},
	}

	tracker := NewTrackerFromSettings(ds, settings)

	// Should succeed but with empty data
	err := tracker.InitFromDatabase()
	require.NoError(t, err, "InitFromDatabase should succeed even with empty results")

	// Tracker should have empty map
	assert.Equal(t, 0, tracker.GetSpeciesCount(), "Tracker should have empty map when DB returns no data")
}

// =============================================================================
// 3. Defensive Code Validation
// =============================================================================

// TestLoadLifetimeData_PreservesExistingDataOnEmptyResults validates defensive code
// that preserves data when DB returns empty
func TestLoadLifetimeData_PreservesExistingDataOnEmptyResults(t *testing.T) {
	t.Parallel()

	ds := mocks.NewMockInterface(t)

	// First call: Return species data
	firstCallData := []datastore.NewSpeciesData{
		{ScientificName: "Species1", FirstSeenDate: "2024-01-01"},
		{ScientificName: "Species2", FirstSeenDate: "2024-01-02"},
	}
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return(firstCallData, nil).Once()
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 14,
		SyncIntervalMinutes:  60,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled:    false,
			WindowDays: 7,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled: false,
		},
	}

	tracker := NewTrackerFromSettings(ds, settings)
	err := tracker.InitFromDatabase()
	require.NoError(t, err)
	assert.Equal(t, 2, tracker.GetSpeciesCount(), "Should have loaded 2 species")

	// Second call: Return empty (simulates DB issue)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()
	// BG-17: InitFromDatabase now loads notification history
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()

	// Try to sync - should preserve existing data
	err = tracker.InitFromDatabase()
	require.NoError(t, err, "InitFromDatabase should succeed")

	// Should STILL have 2 species (defensive code preserved data)
	assert.Equal(t, 2, tracker.GetSpeciesCount(),
		"Defensive code should preserve existing data when DB returns empty")
}

// TestLoadLifetimeData_ReplacesDataOnNewResults validates that legitimate new data replaces old data
func TestLoadLifetimeData_ReplacesDataOnNewResults(t *testing.T) {
	t.Parallel()

	ds := mocks.NewMockInterface(t)

	// First call: 2 species
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{
			{ScientificName: "Species1", FirstSeenDate: "2024-01-01"},
			{ScientificName: "Species2", FirstSeenDate: "2024-01-02"},
		}, nil).Once()
	// BG-17: InitFromDatabase loads notification history (only if NotificationSuppressionHours > 0)
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 14,
		SyncIntervalMinutes:  60,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled:    false,
			WindowDays: 7,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled: false,
		},
	}

	tracker := NewTrackerFromSettings(ds, settings)
	err := tracker.InitFromDatabase()
	require.NoError(t, err)
	assert.Equal(t, 2, tracker.GetSpeciesCount(), "Should have loaded 2 species")

	// Species3 is not in the database yet, so its status is new; the read
	// also caches that status. A fixed read time keeps the window check
	// independent of the host clock.
	now := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	assert.True(t, tracker.GetSpeciesStatus("Species3", now).IsNew, "Species3 should be new before it is loaded")

	// Second call: 3 species (new detection added)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{
			{ScientificName: "Species1", FirstSeenDate: "2024-01-01"},
			{ScientificName: "Species2", FirstSeenDate: "2024-01-02"},
			{ScientificName: "Species3", FirstSeenDate: "2024-01-03"},
		}, nil).Maybe()

	err = tracker.InitFromDatabase()
	require.NoError(t, err, "InitFromDatabase should succeed")

	// Should now have 3 species
	assert.Equal(t, 3, tracker.GetSpeciesCount(), "Should update to 3 species when DB returns new data")

	// The reload drops cached statuses, so the same read now sees the loaded history
	assert.False(t, tracker.GetSpeciesStatus("Species3", now).IsNew, "Species3 should not be new after the reload")
}

// =============================================================================
// 4. Recovery Scenarios
// =============================================================================

// TestRecovery_SyncAfterFailedInit validates that SyncIfNeeded can recover from failed initialization
func TestRecovery_SyncAfterFailedInit(t *testing.T) {
	t.Parallel()

	ds := mocks.NewMockInterface(t)

	// First call fails
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{}, errors.NewStd("connection failed")).Once()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 14,
		// A failed init never sets lastSyncTime, so the next sync is due at once.
		SyncIntervalMinutes: 60,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled:    false,
			WindowDays: 7,
		},
		SeasonalTracking: conf.SeasonalTrackingSettings{
			Enabled: false,
		},
	}

	tracker := NewTrackerFromSettings(ds, settings)

	err := tracker.InitFromDatabase()
	require.Error(t, err, "Initial init should fail")
	assert.Equal(t, 0, tracker.GetSpeciesCount(), "Tracker should be empty after failed init")

	// Subsequent calls succeed
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{
			{ScientificName: "Branta canadensis", FirstSeenDate: "2024-10-25"},
		}, nil).Maybe()
	// BG-17: InitFromDatabase requires notification history
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()

	// Trigger sync
	err = tracker.SyncIfNeeded()
	require.NoError(t, err, "Sync should succeed after initial failure")

	// Should now have data
	assert.Equal(t, 1, tracker.GetSpeciesCount(), "After sync, tracker should recover and load data")
}
