// new_species_tracker_init_test.go
// Critical tests for initialization and atomic operations
package species

import (
	"fmt"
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

// TestInitFromDatabase_CriticalReliability tests complete initialization flow
// CRITICAL: This is the entry point for all tracking - failures here break everything
func TestInitFromDatabase_CriticalReliability(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		setupMock func(*mocks.MockInterface)
		settings  *conf.SpeciesTrackingSettings
		// errContains is text the returned error must contain; empty means
		// the initialization must succeed.
		errContains string
	}{
		{
			"successful_full_initialization",
			func(ds *mocks.MockInterface) {
				// Lifetime data
				ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return([]datastore.NewSpeciesData{
						{ScientificName: "Lifetime_Species_1", FirstSeenDate: "2024-01-01"},
						{ScientificName: "Lifetime_Species_2", FirstSeenDate: "2024-02-01"},
					}, nil).Maybe()
				// BG-17: InitFromDatabase requires notification history
				ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
					Return([]datastore.NotificationHistory{}, nil).Maybe()
				// Yearly data
				ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return([]datastore.NewSpeciesData{
						{ScientificName: "Yearly_Species_1", FirstSeenDate: "2024-03-01"},
					}, nil).Once()
				// Seasonal data (4 seasons)
				for i := range 4 {
					ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
						Return([]datastore.NewSpeciesData{
							{ScientificName: fmt.Sprintf("Seasonal_Species_%d", i), FirstSeenDate: "2024-04-01"},
						}, nil).Once()
				}
				// Season carry-over lookback
				ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return([]datastore.NewSpeciesData{}, nil).Once()
			},
			&conf.SpeciesTrackingSettings{
				Enabled:              true,
				NewSpeciesWindowDays: 14,
				YearlyTracking: conf.YearlyTrackingSettings{
					Enabled:    true,
					WindowDays: 7,
					ResetMonth: 1,
					ResetDay:   1,
				},
				SeasonalTracking: conf.SeasonalTrackingSettings{
					Enabled:    true,
					WindowDays: 7,
				},
			},
			"",
		},
		{
			"nil_datastore",
			nil,
			&conf.SpeciesTrackingSettings{
				Enabled: true,
			},
			"datastore is nil",
		},
		{
			"yearly_data_load_failure",
			func(ds *mocks.MockInterface) {
				// Lifetime succeeds
				ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return([]datastore.NewSpeciesData{}, nil).Maybe()
				// BG-17: InitFromDatabase now loads notification history
				ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
					Return([]datastore.NotificationHistory{}, nil).Maybe()
				// Yearly fails
				ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return(nil, fmt.Errorf("query timeout"))
			},
			&conf.SpeciesTrackingSettings{
				Enabled: true,
				YearlyTracking: conf.YearlyTrackingSettings{
					Enabled: true,
				},
			},
			"query timeout",
		},
		{
			"seasonal_data_load_failure",
			func(ds *mocks.MockInterface) {
				// Lifetime succeeds
				ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return([]datastore.NewSpeciesData{}, nil).Maybe()
				// BG-17: InitFromDatabase now loads notification history
				ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
					Return([]datastore.NotificationHistory{}, nil).Maybe()
				// First season fails
				ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return(nil, fmt.Errorf("seasonal query failed")).Once()
			},
			&conf.SpeciesTrackingSettings{
				Enabled: true,
				SeasonalTracking: conf.SeasonalTrackingSettings{
					Enabled: true,
				},
			},
			"seasonal query failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var tracker *SpeciesTracker
			if tt.setupMock != nil {
				ds := mocks.NewMockInterface(t)
				tt.setupMock(ds)
				tracker = NewTrackerFromSettings(ds, tt.settings)
			} else {
				// Test with nil datastore
				tracker = NewTrackerFromSettings(nil, tt.settings)
			}
			require.NotNil(t, tracker)

			// Test InitFromDatabase
			err := tracker.InitFromDatabase()

			if tt.errContains != "" {
				require.ErrorContains(t, err, tt.errContains)
			} else {
				require.NoError(t, err, "Initialization should succeed")

				// Verify sync time was set
				assert.False(t, tracker.lastSyncTime.IsZero(), "Sync time should be set")
			}
		})
	}
}

// TestCheckAndUpdateSpecies_ConcurrentKeepsEarliestFirstSeen runs concurrent
// updates of one species with different detection times and checks that the
// earliest one wins, whatever order the goroutines run in.
func TestCheckAndUpdateSpecies_ConcurrentKeepsEarliestFirstSeen(t *testing.T) {
	t.Parallel()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 14,
	}

	tracker := NewTrackerFromSettings(nil, settings)
	require.NotNil(t, tracker)

	const (
		goroutines = 100
		spreadDays = 20
		species    = "Concurrent_Test_Species"
	)

	now := time.Now()

	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Go(func() {
			// Each goroutine uses a detection time 0 to 19 days ago.
			tracker.CheckAndUpdateSpecies(species, now.AddDate(0, 0, -(i%spreadDays)))
		})
	}
	wg.Wait()

	assert.Equal(t, now.AddDate(0, 0, -(spreadDays-1)), tracker.GetSpeciesStatus(species, now).FirstSeenTime,
		"first seen must be the earliest detection")
}

// TestIsNewSpecies_CriticalReliability tests the simple new species check
// CRITICAL: Many components rely on this simple check being accurate
func TestIsNewSpecies_CriticalReliability(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		setupTracker  func(*SpeciesTracker)
		speciesName   string
		expectedIsNew bool
		description   string
	}{
		{
			"never_seen_species",
			nil,
			"Unknown_Species",
			true,
			"Never seen species should be new",
		},
		{
			"recent_species",
			func(tracker *SpeciesTracker) {
				tracker.speciesFirstSeen["Recent_Species"] = time.Now().AddDate(0, 0, -5)
			},
			"Recent_Species",
			true,
			"Species within window should be new",
		},
		{
			"old_species",
			func(tracker *SpeciesTracker) {
				tracker.speciesFirstSeen["Old_Species"] = time.Now().AddDate(0, 0, -20)
			},
			"Old_Species",
			false,
			"Species outside window should not be new",
		},
		{
			"exactly_at_boundary",
			func(tracker *SpeciesTracker) {
				tracker.speciesFirstSeen["Boundary_Species"] = time.Now().AddDate(0, 0, -14)
			},
			"Boundary_Species",
			true,
			"Species exactly at boundary should be new",
		},
		{
			"just_past_boundary",
			func(tracker *SpeciesTracker) {
				tracker.speciesFirstSeen["Past_Boundary"] = time.Now().AddDate(0, 0, -15)
			},
			"Past_Boundary",
			false,
			"Species just past boundary should not be new",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Logf("Testing: %s", tt.description)

			// Create tracker
			settings := &conf.SpeciesTrackingSettings{
				Enabled:              true,
				NewSpeciesWindowDays: 14,
			}

			tracker := NewTrackerFromSettings(nil, settings)
			require.NotNil(t, tracker)

			// Setup initial state
			if tt.setupTracker != nil {
				tt.setupTracker(tracker)
			}

			// Test IsNewSpecies
			isNew := tracker.IsNewSpecies(tt.speciesName)

			assert.Equal(t, tt.expectedIsNew, isNew,
				"IsNew mismatch for %s", tt.speciesName)

			t.Logf("✓ IsNewSpecies correctly returned: %v", isNew)
		})
	}
}
