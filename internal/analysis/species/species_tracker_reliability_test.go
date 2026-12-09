// new_species_tracker_reliability_test.go
// High-priority reliability tests for species tracker
// Focuses on critical scenarios that could cause system failures
package species

import (
	"fmt"
	"runtime"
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

// TestConcurrentAccessUnderLoad runs the read and update methods from many
// goroutines at once so the race detector sees any unguarded map access.
func TestConcurrentAccessUnderLoad(t *testing.T) {
	t.Parallel()

	const (
		numGoroutines       = 20
		opsPerWorker        = 50
		batchSize           = 3
		detectionSpreadDays = 30
	)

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
	species := []string{"Species_0", "Species_1", "Species_2", "Species_3", "Species_4"}
	now := time.Now()

	// Each worker rotates through these operations, so every one runs
	// concurrently with every other.
	ops := []func(k int, at time.Time){
		func(k int, at time.Time) { _, _ = tracker.CheckAndUpdateSpecies(species[k], at) },
		func(k int, at time.Time) { _ = tracker.GetSpeciesStatus(species[k], at) },
		func(k int, at time.Time) {
			_ = tracker.GetBatchSpeciesStatus(species[k:min(k+batchSize, len(species))], at)
		},
		func(k int, _ time.Time) { _ = tracker.IsNewSpecies(species[k]) },
	}

	var wg sync.WaitGroup
	for g := range numGoroutines {
		wg.Go(func() {
			for j := range opsPerWorker {
				detectionTime := now.AddDate(0, 0, -(j % detectionSpreadDays))
				ops[(g+j)%len(ops)]((g+j)%len(species), detectionTime)
			}
		})
	}
	wg.Wait()
}

// TestDatabaseFailureRecovery tests how the tracker handles database failures
// Critical for data integrity and system stability
//
//nolint:gocognit // Table-driven test for database failure recovery scenarios
func TestDatabaseFailureRecovery(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		failureType    string
		expectError    bool
		expectRecovery bool
		description    string
	}{
		{
			"complete_database_failure", "all_fail", true, false,
			"All database operations fail",
		},
		{
			"partial_load_failure", "lifetime_fail", true, false,
			"Lifetime data load fails, others succeed",
		},
		{
			"timeout_recovery", "timeout_then_success", true, true,
			"Database timeout followed by successful retry",
		},
		{
			"empty_result_handling", "empty_results", false, true,
			"Database returns empty results (not errors)",
		},
		{
			"corrupt_data_handling", "corrupt_data", false, true,
			"Database returns malformed data",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Logf("Testing database failure scenario: %s", tt.description)

			ds := mocks.NewMockInterface(t)

			// Configure mock behavior based on failure type
			switch tt.failureType {
			case "all_fail":
				ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return(nil, fmt.Errorf("database connection failed"))
				ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return(nil, fmt.Errorf("database connection failed")).Maybe() // Not called if GetNewSpeciesDetections fails first

			case "lifetime_fail":
				ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return(nil, fmt.Errorf("lifetime data load failed"))
				ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return([]datastore.NewSpeciesData{}, nil).Maybe()

			case "timeout_then_success":
				// First call fails, subsequent calls succeed
				ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return(nil, fmt.Errorf("timeout")).Once()
				ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return([]datastore.NewSpeciesData{
						{ScientificName: "Test_Species", FirstSeenDate: "2024-01-01"},
					}, nil).Maybe()
				// BG-17: InitFromDatabase requires notification history
				ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
					Return([]datastore.NotificationHistory{}, nil).Maybe()
				ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return([]datastore.NewSpeciesData{}, nil).Maybe()

			case "empty_results":
				ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return([]datastore.NewSpeciesData{}, nil).Maybe()
				// BG-17: InitFromDatabase now loads notification history
				ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
					Return([]datastore.NotificationHistory{}, nil).Maybe()
				ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return([]datastore.NewSpeciesData{}, nil).Maybe()

			case "corrupt_data":
				ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return([]datastore.NewSpeciesData{
						{ScientificName: "", FirstSeenDate: "invalid-date"},            // Invalid data
						{ScientificName: "Valid_Species", FirstSeenDate: "2024-01-01"}, // Valid data
					}, nil).Maybe()
				// BG-17: InitFromDatabase requires notification history
				ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
					Return([]datastore.NotificationHistory{}, nil).Maybe()
				ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return([]datastore.NewSpeciesData{}, nil).Maybe()
			}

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

			// Test initialization
			err := tracker.InitFromDatabase()
			if tt.expectError {
				require.Error(t, err, "Expected initialization error for failure type: %s", tt.failureType)
				t.Logf("Expected initialization error occurred: %v", err)
			} else {
				require.NoError(t, err, "Expected initialization success for failure type: %s", tt.failureType)
				t.Logf("Initialization handled gracefully")
			}

			// Test that tracker remains functional even after database errors
			if tt.expectRecovery || !tt.expectError {
				// Test basic operations still work
				testTime := time.Now()
				isNew, days := tracker.CheckAndUpdateSpecies("Recovery_Test_Species", testTime)

				// Should be able to track species even if database failed
				assert.True(t, isNew, "New species should be reported as new")
				assert.Equal(t, 0, days, "New species should have 0 days since first seen")

				// Test status retrieval
				status := tracker.GetSpeciesStatus("Recovery_Test_Species", testTime)
				assert.True(t, status.IsNew, "Status should show as new species")

				t.Logf("Tracker remained functional after database failure")
			}

			// If timeout recovery scenario, test that retry works
			if tt.failureType == "timeout_then_success" {
				// Second initialization should succeed
				err2 := tracker.InitFromDatabase()
				require.NoError(t, err2, "Retry after timeout should succeed")
				t.Logf("Recovery from timeout successful")
			}

			// Memory cleanup verification
			tracker.ClearCacheForTesting()
			runtime.GC()
		})
	}
}
