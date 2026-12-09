// new_species_tracker_database_reliability_test.go
// Critical reliability tests for database loading and synchronization functions
// Targets highest-impact functions with insufficient test coverage for maximum reliability improvement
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

// TestLoadLifetimeDataFromDatabase_CriticalReliability tests the core data loading function
// CRITICAL: This function loads all historical data - corruption here affects entire system
func TestLoadLifetimeDataFromDatabase_CriticalReliability(t *testing.T) {
	t.Parallel()

	// Use recent dates to avoid pruning issues
	recentDate := time.Now().AddDate(0, 0, -5).Format(time.DateOnly)       // 5 days ago
	olderRecentDate := time.Now().AddDate(0, 0, -10).Format(time.DateOnly) // 10 days ago
	newerRecentDate := time.Now().AddDate(0, 0, -2).Format(time.DateOnly)  // 2 days ago

	tests := []struct {
		name          string
		mockData      []datastore.NewSpeciesData
		expectedCount int
		// expectedFirstSeen maps a species to the date its first seen time must have.
		expectedFirstSeen map[string]string
	}{
		{
			name: "malformed_date_data_recovery",
			mockData: []datastore.NewSpeciesData{
				{ScientificName: "Valid_Species", FirstSeenDate: recentDate},
				{ScientificName: "Invalid_Date_Species", FirstSeenDate: "invalid-date"},
				{ScientificName: "Empty_Date_Species", FirstSeenDate: ""},
				{ScientificName: "Another_Valid_Species", FirstSeenDate: newerRecentDate},
			},
			expectedCount: 2, // Should load valid entries and skip invalid ones
		},
		{
			name: "duplicate_species_handling",
			// The earlier date arrives second for one species and first for
			// the other, so neither first nor last write wins can pass.
			mockData: []datastore.NewSpeciesData{
				{ScientificName: "Duplicate_Species", FirstSeenDate: recentDate},
				{ScientificName: "Duplicate_Species", FirstSeenDate: olderRecentDate},
				{ScientificName: "Reversed_Duplicate_Species", FirstSeenDate: olderRecentDate},
				{ScientificName: "Reversed_Duplicate_Species", FirstSeenDate: recentDate},
				{ScientificName: "Unique_Species", FirstSeenDate: newerRecentDate},
			},
			expectedCount: 3,
			expectedFirstSeen: map[string]string{
				"Duplicate_Species":          olderRecentDate,
				"Reversed_Duplicate_Species": olderRecentDate,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds := mocks.NewMockInterface(t)
			ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return(tt.mockData, nil).Once()

			settings := &conf.SpeciesTrackingSettings{
				Enabled:              true,
				NewSpeciesWindowDays: 14,
				SyncIntervalMinutes:  60,
			}

			tracker := NewTrackerFromSettings(ds, settings)
			require.NotNil(t, tracker)

			now := time.Now()
			require.NoError(t, tracker.loadLifetimeDataFromDatabase(t.Context(), now))

			assert.Equal(t, tt.expectedCount, tracker.GetSpeciesCount())
			for species, date := range tt.expectedFirstSeen {
				assert.Equal(t, date, tracker.GetSpeciesStatus(species, now).FirstSeenTime.Format(time.DateOnly),
					"first seen of %s", species)
			}
		})
	}
}

// TestSyncIfNeeded_CriticalReliability tests database synchronization reliability
// CRITICAL: Keeps tracker and database consistent - failures cause data loss
func TestSyncIfNeeded_CriticalReliability(t *testing.T) {
	t.Parallel()

	const initialSpecies = "Initial_Species"

	tests := []struct {
		name          string
		sinceLastSync time.Duration
		syncError     error
		expectSync    bool
		expectedCount int
	}{
		{
			name:          "sync_not_needed_recent",
			sinceLastSync: 30 * time.Minute,
			expectSync:    false,
			expectedCount: 1,
		},
		{
			name:          "sync_needed_interval_exceeded",
			sinceLastSync: 90 * time.Minute,
			expectSync:    true,
			expectedCount: 2,
		},
		{
			// SyncIfNeeded keeps the loaded data and returns nil when the
			// sync fails while the tracker already holds species.
			name:          "sync_failure_database_down",
			sinceLastSync: 120 * time.Minute,
			syncError:     fmt.Errorf("database connection failed"),
			expectSync:    true,
			expectedCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds := mocks.NewMockInterface(t)

			recentDate := time.Now().AddDate(0, 0, -5).Format(time.DateOnly)
			newerRecentDate := time.Now().AddDate(0, 0, -2).Format(time.DateOnly)
			initialData := []datastore.NewSpeciesData{
				{ScientificName: initialSpecies, FirstSeenDate: recentDate},
			}

			// First call for InitFromDatabase
			ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return(initialData, nil).Once()

			// Second call for the sync, when one is due
			if tt.expectSync {
				var syncData []datastore.NewSpeciesData
				if tt.syncError == nil {
					syncData = []datastore.NewSpeciesData{
						{ScientificName: initialSpecies, FirstSeenDate: recentDate},
						{ScientificName: "Synced_New_Species", FirstSeenDate: newerRecentDate},
					}
				}
				ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return(syncData, tt.syncError).Once()
			}

			settings := &conf.SpeciesTrackingSettings{
				Enabled:              true,
				NewSpeciesWindowDays: 14,
				SyncIntervalMinutes:  60,
			}

			tracker := NewTrackerFromSettings(ds, settings)
			require.NotNil(t, tracker)
			require.NoError(t, tracker.InitFromDatabase())

			// Simulate passage of time by moving the last sync time back
			tracker.lastSyncTime = time.Now().Add(-tt.sinceLastSync)

			require.NoError(t, tracker.SyncIfNeeded())

			assert.Equal(t, tt.expectedCount, tracker.GetSpeciesCount())
			assert.Contains(t, tracker.speciesFirstSeen, initialSpecies,
				"loaded species must survive the sync attempt")
		})
	}
}
