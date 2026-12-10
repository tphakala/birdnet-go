package species

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/datastore/mocks"
)

// Test constants for time windows
const (
	newSpeciesWindow = 14 // Default window for considering species "new"
	syncIntervalMins = 60 // Default sync interval in minutes
)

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
