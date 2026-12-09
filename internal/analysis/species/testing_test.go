// testing_test.go - Testing utilities for species tracking
//
// ⚠️  THIS FILE CONTAINS TEST-ONLY METHODS ⚠️
//
// All methods in this file are strictly for testing purposes and include runtime
// guards that will panic if called outside of test execution. These methods
// bypass normal validation and can corrupt internal state if misused.
//
// These methods live in a _test.go file because they are only used by package
// species's own tests. The cross-package year override helper lives in the
// speciestest subpackage instead, so the production build of this package does
// not import the testing package.

package species

import (
	"testing"
)

// panicIfNotTesting panics if called outside of test execution.
// This is a runtime guard to prevent accidental production usage of test-only methods.
func panicIfNotTesting() {
	if !testing.Testing() {
		panic("species: test-only method called outside of test execution")
	}
}

// SetCurrentYearForTesting sets the current year for in-package tests only.
// Panics if called outside of test execution.
//
// This method bypasses the normal year tracking logic and directly manipulates the internal
// currentYear field, which can lead to inconsistent tracking data if misused. Cross-package
// tests should use speciestest.SetCurrentYearForTesting, which wraps the guard-free
// SetCurrentYearOverride production method.
func (t *SpeciesTracker) SetCurrentYearForTesting(year int) {
	panicIfNotTesting()
	t.SetCurrentYearOverride(year)
}

// IsSeasonMapInitialized checks if the season map is properly initialized for the given season.
// Panics if called outside of test execution.
func (t *SpeciesTracker) IsSeasonMapInitialized(season string) bool {
	panicIfNotTesting()
	t.mu.RLock()
	defer t.mu.RUnlock()

	if !t.seasonalEnabled {
		return false
	}

	return t.speciesBySeason != nil && t.speciesBySeason[season] != nil
}

// ClearCacheForTesting clears the entire status cache for testing purposes.
// Panics if called outside of test execution.
func (t *SpeciesTracker) ClearCacheForTesting() {
	panicIfNotTesting()
	t.mu.Lock()
	defer t.mu.Unlock()

	t.statusCache = make(map[string]cachedSpeciesStatus)
}
