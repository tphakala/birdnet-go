// testing_test.go - Testing utilities for species tracking
//
// These methods live in a _test.go file because only package species's own
// tests use them. The cross-package year override helper lives in the
// speciestest subpackage instead, so the production build of this package does
// not import the testing package.

package species

import "time"

// SetCurrentYearForTesting sets the current year for in-package tests only.
//
// This method bypasses the normal year tracking logic and directly manipulates the internal
// currentYear field, which can lead to inconsistent tracking data if misused. Cross-package
// tests should use speciestest.SetCurrentYearForTesting, which wraps the guard-free
// SetCurrentYearOverride production method.
func (t *SpeciesTracker) SetCurrentYearForTesting(year int) {
	t.SetCurrentYearOverride(year)
}

// IsSeasonMapInitialized checks if the season map is properly initialized for the given season.
func (t *SpeciesTracker) IsSeasonMapInitialized(season string) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()

	if !t.seasonalEnabled {
		return false
	}

	return t.speciesBySeason != nil && t.speciesBySeason[season] != nil
}

// isWarming reports whether the background load started by
// InitFromDatabaseAsync is still in flight.
func (t *SpeciesTracker) isWarming() bool {
	return t.warming.Load()
}

// speciesCount returns the number of species in the lifetime map.
func (t *SpeciesTracker) speciesCount() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.speciesFirstSeen)
}

// cleanupOldNotificationRecords removes in-memory new-species and lifer
// notification records older than their suppression windows and returns how
// many it removed.
func (t *SpeciesTracker) cleanupOldNotificationRecords(currentTime time.Time) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cleanupOldNotificationRecordsLocked(t.notificationLastSent, currentTime, t.notificationSuppressionWindow) +
		t.cleanupOldNotificationRecordsLocked(t.liferNotificationLastSent, currentTime, liferNotificationSuppressionWindow)
}
