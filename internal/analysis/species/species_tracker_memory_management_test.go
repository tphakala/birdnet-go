// new_species_tracker_memory_management_test.go
// Critical reliability tests for memory management and cache operations
// Targets cleanupExpiredCache and related functions to prevent OOM crashes
package species

import (
	"fmt"
	"strings"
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

// cacheTestCase defines a test case for cache cleanup scenarios
type cacheTestCase struct {
	name                 string
	initialCacheSize     int
	expiredEntries       int
	validEntries         int
	forceCleanup         bool
	expectedRemainingMin int
	expectedRemainingMax int
	description          string
}

// createMockTrackerForCache creates a mock tracker for cache testing
func createMockTrackerForCache(t *testing.T) *SpeciesTracker {
	t.Helper()
	ds := mocks.NewMockInterface(t)
	ds.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()
	ds.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	ds.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()

	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 14,
		SyncIntervalMinutes:  60,
	}
	return NewTrackerFromSettings(ds, settings)
}

// populateCacheEntries adds expired and valid entries to the tracker's cache
func populateCacheEntries(tracker *SpeciesTracker, expiredCount, validCount int, currentTime time.Time) {
	expiredTime := currentTime.Add(-2 * tracker.cacheTTL)
	validTime := currentTime.Add(-tracker.cacheTTL / 2)

	for i := range expiredCount {
		speciesName := fmt.Sprintf("Expired_Species_%04d", i)
		tracker.statusCache[speciesName] = cachedSpeciesStatus{
			status:    SpeciesStatus{FirstSeenTime: expiredTime, IsNew: false, DaysSinceFirst: 30, LastUpdatedTime: expiredTime},
			timestamp: expiredTime,
		}
	}

	for i := range validCount {
		speciesName := fmt.Sprintf("Valid_Species_%04d", i)
		tracker.statusCache[speciesName] = cachedSpeciesStatus{
			status:    SpeciesStatus{FirstSeenTime: validTime, IsNew: true, DaysSinceFirst: 5, LastUpdatedTime: validTime},
			timestamp: validTime,
		}
	}
}

// countValidCacheEntries counts entries with "Valid" prefix in cache
func countValidCacheEntries(cache map[string]cachedSpeciesStatus) int {
	count := 0
	for name := range cache {
		if strings.HasPrefix(name, "Valid") {
			count++
		}
	}
	return count
}

// runCacheCleanup executes cache cleanup and returns size before/after
func runCacheCleanup(tracker *SpeciesTracker, currentTime time.Time, force bool) (before, after int) {
	tracker.mu.Lock()
	before = len(tracker.statusCache)
	tracker.cleanupExpiredCacheWithForce(currentTime, force)
	after = len(tracker.statusCache)
	tracker.mu.Unlock()
	return
}

// verifyCacheValidEntries checks that valid entries were preserved when not over limit
func verifyCacheValidEntries(t *testing.T, tracker *SpeciesTracker, tt *cacheTestCase) {
	t.Helper()
	finalSize := len(tracker.statusCache)
	if !tt.forceCleanup || tt.validEntries == 0 || finalSize == 0 {
		return
	}
	validCount := countValidCacheEntries(tracker.statusCache)
	if tt.initialCacheSize <= 1000 {
		assert.Equal(t, tt.validEntries, validCount,
			"All valid entries should be preserved when not over limit")
	}
}

// TestCleanupExpiredCache_CriticalReliability tests cache cleanup for memory management
// CRITICAL: Prevents OOM crashes by managing cache size
func TestCleanupExpiredCache_CriticalReliability(t *testing.T) {
	t.Parallel()

	tests := []cacheTestCase{
		{
			"all_expired_entries",
			100, 100, 0,
			true,
			0, 0,
			"All expired entries should be removed",
		},
		{
			"mixed_expired_and_valid",
			100, 60, 40,
			true,
			40, 40,
			"Only expired entries should be removed, valid ones kept",
		},
		{
			"no_expired_entries",
			50, 0, 50,
			true,
			50, 50,
			"No entries should be removed if none are expired",
		},
		{
			"over_limit_triggers_lru",
			1200, 100, 1100, // 1200 total, will trigger LRU
			true,
			800, 800, // Should reduce to target size (800)
			"Cache over limit should trigger LRU eviction to target size",
		},
		{
			"exactly_at_target_size",
			800, 50, 750,
			true,
			750, 750, // After removing expired, should be at 750
			"Cache exactly at target size should only remove expired",
		},
		{
			"empty_cache",
			0, 0, 0,
			true,
			0, 0,
			"Empty cache should handle cleanup gracefully",
		},
		{
			"massive_cache_reduction",
			5000, 1000, 4000, // 5000 total entries
			true,
			800, 800, // Should reduce to target size
			"Massive cache should be reduced to target size efficiently",
		},
		{
			"skip_cleanup_if_recent",
			100, 50, 50,
			false,    // Don't force - should skip if recent
			100, 100, // Nothing removed if cleanup was recent
			"Cleanup should be skipped if performed recently",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Logf("Testing cache cleanup scenario: %s", tt.description)

			tracker := createMockTrackerForCache(t)
			require.NotNil(t, tracker)
			require.NoError(t, tracker.InitFromDatabase())

			currentTime := time.Now()
			populateCacheEntries(tracker, tt.expiredEntries, tt.validEntries, currentTime)

			if !tt.forceCleanup {
				tracker.lastCacheCleanup = currentTime.Add(-5 * time.Second)
			}

			initialSize, finalSize := runCacheCleanup(tracker, currentTime, tt.forceCleanup)

			// Verify cache size is within expected range
			assert.GreaterOrEqual(t, finalSize, tt.expectedRemainingMin,
				"Cache size should be at least %d", tt.expectedRemainingMin)
			assert.LessOrEqual(t, finalSize, tt.expectedRemainingMax,
				"Cache size should be at most %d", tt.expectedRemainingMax)

			// Verify valid entries preserved when not over limit
			verifyCacheValidEntries(t, tracker, &tt)

			t.Logf("✓ Cache cleanup: %d -> %d entries (removed %d)",
				initialSize, finalSize, initialSize-finalSize)

			if tt.forceCleanup {
				assert.WithinDuration(t, currentTime, tracker.lastCacheCleanup, time.Second,
					"Cleanup timestamp should be updated")
			}
		})
	}

	// LRU eviction must drop the oldest entries. Every entry is younger than the
	// TTL, so only eviction can remove one; species_0 is the newest.
	t.Run("over_limit_evicts_oldest", func(t *testing.T) {
		tracker := NewTrackerFromSettings(nil, &conf.SpeciesTrackingSettings{Enabled: true})
		tracker.cacheTTL = time.Hour
		currentTime := time.Now()
		const total = 1500
		for i := range total {
			tracker.statusCache[fmt.Sprintf("species_%d", i)] = cachedSpeciesStatus{
				timestamp: currentTime.Add(-time.Duration(i) * time.Second),
			}
		}

		tracker.cleanupExpiredCacheWithForce(currentTime, true)

		var evictedNewest, keptOldest []string
		for i := range total {
			key := fmt.Sprintf("species_%d", i)
			_, kept := tracker.statusCache[key]
			switch {
			case i < targetCacheSize && !kept:
				evictedNewest = append(evictedNewest, key)
			case i >= targetCacheSize && kept:
				keptOldest = append(keptOldest, key)
			}
		}
		assert.Empty(t, evictedNewest, "newest entries should survive eviction")
		assert.Empty(t, keptOldest, "oldest entries should be evicted")
	})
}

// TestCacheLRUEviction_CriticalReliability tests LRU eviction under memory pressure
// CRITICAL: Ensures system doesn't run out of memory with many species
func TestCacheLRUEviction_CriticalReliability(t *testing.T) {
	t.Parallel()

	// Create tracker
	ds := mocks.NewMockInterface(t)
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
	}

	tracker := NewTrackerFromSettings(ds, settings)
	require.NotNil(t, tracker)
	require.NoError(t, tracker.InitFromDatabase())

	// Set a longer TTL so entries don't get expired during LRU test
	tracker.cacheTTL = 2 * time.Hour // Long enough so entries aren't expired

	currentTime := time.Now()

	// Fill cache beyond limit to trigger LRU
	const totalEntries = 1500
	const targetSize = 800 // From implementation

	// Add entries with different timestamps for LRU testing
	for i := range totalEntries {
		speciesName := fmt.Sprintf("LRU_Test_Species_%04d", i)
		// Older entries have earlier timestamps (but within TTL)
		entryTime := currentTime.Add(-time.Duration(totalEntries-i) * time.Second)

		tracker.statusCache[speciesName] = cachedSpeciesStatus{
			status: SpeciesStatus{
				FirstSeenTime:   entryTime,
				IsNew:           false,
				DaysSinceFirst:  i,
				LastUpdatedTime: entryTime,
			},
			timestamp: entryTime,
		}
	}

	t.Logf("Initial cache size: %d entries", len(tracker.statusCache))

	// Force cleanup to trigger LRU - need to hold lock since this is an internal function
	tracker.mu.Lock()
	tracker.cleanupExpiredCacheWithForce(currentTime, true)
	tracker.mu.Unlock()

	// Verify LRU worked correctly
	assert.LessOrEqual(t, len(tracker.statusCache), targetSize,
		"Cache should be reduced to target size")

	// Verify that newer entries were kept (higher indices)
	keptCount := 0
	removedCount := 0

	for i := range totalEntries {
		speciesName := fmt.Sprintf("LRU_Test_Species_%04d", i)
		if _, exists := tracker.statusCache[speciesName]; exists {
			keptCount++
			// Kept entries should generally be the newer ones (higher indices)
			if i < totalEntries-targetSize-100 { // Allow some margin for sorting
				t.Logf("Older entry kept: %s (index %d)", speciesName, i)
			}
		} else {
			removedCount++
		}
	}

	t.Logf("✓ LRU eviction: kept %d, removed %d entries", keptCount, removedCount)
	assert.Equal(t, targetSize, keptCount, "Should keep exactly target size entries")
	assert.Equal(t, totalEntries-targetSize, removedCount, "Should remove excess entries")
}

// TestBuildSpeciesStatusWithBuffer_CriticalReliability tests status building with buffer optimization
// CRITICAL: Core business logic that affects all status calculations
func TestBuildSpeciesStatusWithBuffer_CriticalReliability(t *testing.T) {
	t.Parallel()

	const (
		windowDays = 14
		neverSeen  = -1
	)

	tests := []struct {
		name string
		// lifetimeDaysAgo and periodDaysAgo are how many days before the
		// status read the species was first seen in its lifetime and in the
		// current year and season; neverSeen leaves that map empty.
		lifetimeDaysAgo     int
		periodDaysAgo       int
		expectedIsNew       bool
		expectedDaysSince   int
		expectedIsNewYear   bool
		expectedIsNewSeason bool
	}{
		{
			name:            "completely_new_species",
			lifetimeDaysAgo: neverSeen, periodDaysAgo: neverSeen,
			expectedIsNew: true, expectedDaysSince: 0, expectedIsNewYear: true, expectedIsNewSeason: true,
		},
		{
			name:            "edge_case_exactly_at_window",
			lifetimeDaysAgo: windowDays, periodDaysAgo: neverSeen,
			expectedIsNew: true, expectedDaysSince: windowDays, expectedIsNewYear: true, expectedIsNewSeason: true,
		},
		{
			name:            "edge_case_just_outside_window",
			lifetimeDaysAgo: windowDays + 1, periodDaysAgo: windowDays + 1,
			expectedIsNew: false, expectedDaysSince: windowDays + 1, expectedIsNewYear: false, expectedIsNewSeason: false,
		},
	}

	currentTime := time.Date(2024, 6, 15, 12, 0, 0, 0, time.UTC)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := &conf.SpeciesTrackingSettings{
				Enabled:              true,
				NewSpeciesWindowDays: windowDays,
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
			require.NotNil(t, tracker)

			const species = "Test_Species"
			currentSeason := tracker.getCurrentSeason(currentTime)
			if tt.lifetimeDaysAgo != neverSeen {
				tracker.speciesFirstSeen[species] = currentTime.AddDate(0, 0, -tt.lifetimeDaysAgo)
			}
			if tt.periodDaysAgo != neverSeen {
				periodFirst := currentTime.AddDate(0, 0, -tt.periodDaysAgo)
				tracker.speciesThisYear[species] = periodFirst
				if tracker.speciesBySeason[currentSeason] == nil {
					tracker.speciesBySeason[currentSeason] = make(map[string]time.Time)
				}
				tracker.speciesBySeason[currentSeason][species] = periodFirst
			}

			status := tracker.buildSpeciesStatusWithBuffer(species, currentTime, currentSeason)

			assert.Equal(t, tt.expectedIsNew, status.IsNew, "IsNew")
			assert.Equal(t, tt.expectedDaysSince, status.DaysSinceFirst, "DaysSinceFirst")
			assert.Equal(t, tt.expectedIsNewYear, status.IsNewThisYear, "IsNewThisYear")
			assert.Equal(t, tt.expectedIsNewSeason, status.IsNewThisSeason, "IsNewThisSeason")
			assert.Equal(t, currentTime, status.LastUpdatedTime, "LastUpdatedTime")
			assert.Equal(t, currentSeason, status.CurrentSeason, "CurrentSeason")
		})
	}
}

// TestConcurrentCacheOperations_CriticalReliability tests thread safety of cache operations
// CRITICAL: Prevents race conditions and data corruption
//
//nolint:gocognit // Concurrency test with multiple goroutines requires complex coordination
func TestConcurrentCacheOperations_CriticalReliability(t *testing.T) {
	t.Parallel()

	// Create tracker
	ds := mocks.NewMockInterface(t)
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
	}

	tracker := NewTrackerFromSettings(ds, settings)
	require.NotNil(t, tracker)
	require.NoError(t, tracker.InitFromDatabase())

	currentTime := time.Now()
	const numGoroutines = 100
	const opsPerGoroutine = 50

	var wg sync.WaitGroup
	errors := make(chan error, numGoroutines*opsPerGoroutine)

	// Run concurrent operations that stress the cache
	for i := range numGoroutines {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			for op := range opsPerGoroutine {
				// Mix of operations
				switch op % 4 {
				case 0: // Add to cache
					speciesName := fmt.Sprintf("Concurrent_Species_%d_%d", id, op)
					tracker.UpdateSpecies(speciesName, currentTime)

				case 1: // Read from cache
					speciesName := fmt.Sprintf("Concurrent_Species_%d_%d", id, op-1)
					status := tracker.GetSpeciesStatus(speciesName, currentTime)
					if status.DaysSinceFirst < 0 {
						errors <- fmt.Errorf("negative days for species %s", speciesName)
					}

				case 2: // Force cleanup - need to hold lock since this is an internal function
					tracker.mu.Lock()
					tracker.cleanupExpiredCacheWithForce(currentTime, true)
					tracker.mu.Unlock()

				case 3: // Batch operation
					species := []string{
						fmt.Sprintf("Batch_Species_%d_A", id),
						fmt.Sprintf("Batch_Species_%d_B", id),
					}
					results := tracker.GetBatchSpeciesStatus(species, currentTime)
					if len(results) != len(species) {
						errors <- fmt.Errorf("batch operation returned wrong count")
					}
				}
			}
		}(i)
	}

	wg.Wait()
	close(errors)

	// Check for any errors
	errorCount := 0
	for err := range errors {
		require.NoError(t, err, "Concurrent operation error")
		errorCount++
	}

	assert.Equal(t, 0, errorCount, "No errors should occur during concurrent operations")
	t.Logf("✓ %d concurrent operations completed successfully", numGoroutines*opsPerGoroutine)

	// Verify cache is still functional
	testSpecies := "Post_Concurrent_Test"
	isNew := tracker.UpdateSpecies(testSpecies, currentTime)
	assert.True(t, isNew, "Tracker should remain functional after concurrent operations")
}
