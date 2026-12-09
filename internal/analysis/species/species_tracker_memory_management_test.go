// new_species_tracker_memory_management_test.go
// Critical reliability tests for memory management and cache operations
// Targets cleanupExpiredCache and related functions to prevent OOM crashes
package species

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
)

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

// TestCleanupExpiredCache_CriticalReliability tests cache cleanup for memory management
// CRITICAL: Prevents OOM crashes by managing cache size
func TestCleanupExpiredCache_CriticalReliability(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		expiredEntries    int
		validEntries      int
		forceCleanup      bool
		expectedRemaining int
		// expectValidKept checks that every valid entry survives the cleanup.
		expectValidKept bool
	}{
		{name: "all_expired_entries", expiredEntries: 100, forceCleanup: true},
		{name: "mixed_expired_and_valid", expiredEntries: 60, validEntries: 40, forceCleanup: true, expectedRemaining: 40, expectValidKept: true},
		{name: "no_expired_entries", validEntries: 50, forceCleanup: true, expectedRemaining: 50, expectValidKept: true},
		// 1200 entries trigger LRU eviction down to the target size
		{name: "over_limit_triggers_lru", expiredEntries: 100, validEntries: 1100, forceCleanup: true, expectedRemaining: targetCacheSize},
		// One entry over the target is the smallest cache that is evicted
		{name: "one_over_target_evicts_one", validEntries: targetCacheSize + 1, forceCleanup: true, expectedRemaining: targetCacheSize},
		{name: "empty_cache", forceCleanup: true},
		// Without force, a cleanup that ran recently is skipped
		{name: "skip_cleanup_if_recent", expiredEntries: 50, validEntries: 50, expectedRemaining: 100},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tracker := NewTrackerFromSettings(nil, &conf.SpeciesTrackingSettings{
				Enabled:              true,
				NewSpeciesWindowDays: newSpeciesWindow,
				SyncIntervalMinutes:  syncIntervalMins,
			})
			require.NotNil(t, tracker)

			currentTime := time.Now()
			populateCacheEntries(tracker, tt.expiredEntries, tt.validEntries, currentTime)

			if tt.forceCleanup {
				// An old timestamp lets the check below see the cleanup update it.
				tracker.lastCacheCleanup = currentTime.Add(-time.Hour)
				tracker.cleanupExpiredCacheWithForce(currentTime, true)
			} else {
				// A recent cleanup makes the unforced path used in production skip.
				tracker.lastCacheCleanup = currentTime.Add(-5 * time.Second)
				tracker.cleanupExpiredCache(currentTime)
			}

			assert.Len(t, tracker.statusCache, tt.expectedRemaining)

			if tt.expectValidKept {
				for i := range tt.validEntries {
					assert.Contains(t, tracker.statusCache, fmt.Sprintf("Valid_Species_%04d", i))
				}
			}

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
