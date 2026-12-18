package species

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPruneYearlyTimezoneWestOfUTC verifies that species first detected on the
// year start date are NOT pruned when the system runs in a timezone west of UTC.
//
// Bug: loadYearlyDataFromDatabase parses dates with time.Parse (UTC midnight),
// but pruneYearlyEntriesLocked computes the cutoff with now.Location() (local
// midnight). For timezones west of UTC, local midnight is a later instant than
// UTC midnight of the same date, so "Jan 1 00:00 UTC".Before("Jan 1 00:00 EST")
// is true and the entry is incorrectly pruned.
func TestPruneYearlyTimezoneWestOfUTC(t *testing.T) {
	t.Parallel()

	tests := []struct {
		zone       string
		resetMonth time.Month
		resetDay   int
		now        string
	}{
		{zone: "America/New_York", resetMonth: time.January, resetDay: 1, now: "2026-05-06"},
		{zone: "Pacific/Honolulu", resetMonth: time.January, resetDay: 1, now: "2026-05-06"},
		{zone: "America/Los_Angeles", resetMonth: time.July, resetDay: 1, now: "2026-08-15"},
	}

	for _, tt := range tests {
		t.Run(tt.zone, func(t *testing.T) {
			t.Parallel()

			loc, err := time.LoadLocation(tt.zone)
			require.NoError(t, err)

			tracker := &SpeciesTracker{
				yearlyEnabled:   true,
				resetMonth:      int(tt.resetMonth),
				resetDay:        tt.resetDay,
				speciesThisYear: make(map[string]time.Time),
			}

			// First seen on the 2026 tracking year start, as a DB-loaded date (UTC midnight)
			tracker.speciesThisYear["Cyanocitta cristata"] = time.Date(2026, tt.resetMonth, tt.resetDay, 0, 0, 0, 0, time.UTC)

			nowDate, err := time.Parse(time.DateOnly, tt.now)
			require.NoError(t, err)
			now := time.Date(nowDate.Year(), nowDate.Month(), nowDate.Day(), 10, 0, 0, 0, loc)

			assert.Equal(t, 0, tracker.pruneYearlyEntriesLocked(now),
				"a species first seen on the year start date must not be pruned")
			assert.Contains(t, tracker.speciesThisYear, "Cyanocitta cristata")
		})
	}
}

// TestIsSeasonOldTimezoneWestOfUTC verifies that isSeasonOld uses date-only
// comparison. A species detected ON the cutoff date must keep the season
// alive, even when the UTC-midnight timestamp is before the cutoff instant
// in local time.
func TestIsSeasonOldTimezoneWestOfUTC(t *testing.T) {
	t.Parallel()

	eastern, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)

	// Species detected on May 7, 2025 (loaded from DB as UTC midnight)
	may7UTC, _ := time.Parse(time.DateOnly, "2025-05-07")
	seasonMap := map[string]time.Time{
		"Setophaga petechia": may7UTC, // Yellow Warbler
	}

	// now = May 7, 2026 10:00 Eastern; cutoff = May 7, 2025 10:00 Eastern
	// In UTC: cutoff = May 7, 2025 14:00 UTC
	// Bug: May 7 00:00 UTC.After(May 7 14:00 UTC) = false, so the season
	// is incorrectly considered old despite having the same calendar date.
	now := time.Date(2026, 5, 7, 10, 0, 0, 0, eastern)
	cutoff := now.AddDate(-1, 0, 0)

	result := isSeasonOld(seasonMap, cutoff)
	assert.False(t, result,
		"season with entries on the cutoff calendar date should not be considered old")
}

// TestPruneLifetimeTimezoneWestOfUTC verifies the lifetime pruning also uses
// date-safe comparison. The lifetime cutoff is 10 years ago, so this is less
// likely to trigger in practice, but the same pattern should be consistent.
func TestPruneLifetimeTimezoneWestOfUTC(t *testing.T) {
	t.Parallel()

	eastern, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)

	tracker := &SpeciesTracker{
		speciesFirstSeen: make(map[string]time.Time),
	}

	// Species first seen exactly 10 years ago (the cutoff boundary)
	// Loaded from DB as UTC midnight
	boundaryDate, _ := time.Parse(time.DateOnly, "2016-05-06")
	tracker.speciesFirstSeen["Melospiza melodia"] = boundaryDate // Song Sparrow

	// Species from 10 years + 1 day ago (should be pruned)
	oldDate, _ := time.Parse(time.DateOnly, "2016-05-05")
	tracker.speciesFirstSeen["Agelaius phoeniceus"] = oldDate // Red-winged Blackbird

	now := time.Date(2026, 5, 6, 10, 0, 0, 0, eastern)
	pruned := tracker.pruneLifetimeEntriesLocked(now)

	assert.Equal(t, 1, pruned, "only the entry older than 10 years should be pruned")
	assert.Contains(t, tracker.speciesFirstSeen, "Melospiza melodia",
		"Song Sparrow (exactly at cutoff) must not be pruned")
	assert.NotContains(t, tracker.speciesFirstSeen, "Agelaius phoeniceus",
		"Red-winged Blackbird (older than cutoff) should be pruned")
}
