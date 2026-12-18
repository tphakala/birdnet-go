package datastore

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/suncalc"
	"github.com/tphakala/birdnet-go/internal/wallclock"
)

// TestNew_SunCalcFollowsLocationChange pins that the legacy datastore's sun calculator follows a
// station location changed through the settings (a new published snapshot), and that the
// per-row sun-times lookup does not keep serving the previous location's times for a date it
// already resolved. It publishes global settings, so it must not run in parallel.
func TestNew_SunCalcFollowsLocationChange(t *testing.T) {
	prev := conf.GetSettings()
	t.Cleanup(func() { conf.StoreSettings(prev) })

	settings := &conf.Settings{}
	settings.Output.SQLite.Enabled = true
	settings.BirdNET.Latitude = 60.1699 // Helsinki
	settings.BirdNET.Longitude = 24.9384
	conf.StoreSettings(settings)

	store, ok := New(settings).(*SQLiteStore)
	require.True(t, ok, "SQLite settings must yield a SQLiteStore")
	require.NotNil(t, store.SunCalc)

	const dateStr = "2024-06-21"
	// getSunEventsForDate resolves a server-local date through sunEventAnchor, so the fixed
	// calculator below is asked for the same instant.
	anchor := sunEventAnchor(time.Date(2024, 6, 21, 0, 0, 0, 0, time.Local))
	helsinki, err := store.getSunEventsForDate(dateStr, time.Local)
	require.NoError(t, err)
	assert.Equal(t, "Europe/Helsinki", store.SunCalc.LocationName())

	moved := conf.CloneSettings(settings)
	moved.BirdNET.Latitude = -33.8688 // Sydney
	moved.BirdNET.Longitude = 151.2093
	conf.StoreSettings(moved)

	// Sun times first: the per-row lookup alone must notice the change (LocationName would swap
	// the calculator first and hide a lookup that skips it).
	sydney, err := store.getSunEventsForDate(dateStr, time.Local)
	require.NoError(t, err)
	assert.False(t, helsinki.Sunrise.Equal(sydney.Sunrise),
		"sun times for an already-resolved date must be recalculated for the new location")
	want, err := suncalc.NewSunCalc(moved.BirdNET.Latitude, moved.BirdNET.Longitude).GetSunEventTimes(anchor)
	require.NoError(t, err)
	assert.True(t, want.Sunrise.Equal(sydney.Sunrise), "sunrise must match a fixed Sydney calculator")
	assert.True(t, want.Sunset.Equal(sydney.Sunset), "sunset must match a fixed Sydney calculator")
	assert.Equal(t, "Australia/Sydney", store.SunCalc.LocationName(),
		"the datastore's sun calculator must follow the published station location")
}

// TestGetSunEventsForDate_ResolvesSkippedMidnightOntoItsOwnDate pins that the per-row label
// lookup resolves a calendar date the same way the SQL filter does in a zone whose DST
// transition falls at 00:00. time.ParseInLocation returns an instant on the *previous* date
// for a midnight the zone skips, which labelled every row on that date from the wrong day's
// sun events while buildTimeOfDayConditions, going through wallclock.DayBounds, used the
// right ones - the exact filter/label disagreement sunEventAnchor exists to prevent.
//
// The zone is passed in rather than installed as time.Local, which would race with any
// goroutine calling time.Now. It publishes global settings, so it must not run in parallel.
func TestGetSunEventsForDate_ResolvesSkippedMidnightOntoItsOwnDate(t *testing.T) {
	prevSettings := conf.GetSettings()
	t.Cleanup(func() { conf.StoreSettings(prevSettings) })

	santiago, err := time.LoadLocation("America/Santiago")
	require.NoError(t, err)

	// Chile springs forward at 00:00 on this date, so 2025-09-07T00:00 does not exist there.
	const dateStr = "2025-09-07"
	skipped, err := time.ParseInLocation(time.DateOnly, dateStr, santiago)
	require.NoError(t, err)
	require.NotEqual(t, dateStr, skipped.Format(time.DateOnly),
		"fixture must be a date whose local midnight the zone skips")

	settings := &conf.Settings{}
	settings.Output.SQLite.Enabled = true
	settings.BirdNET.Latitude = -33.4489 // Santiago
	settings.BirdNET.Longitude = -70.6693
	conf.StoreSettings(settings)

	store, ok := New(settings).(*SQLiteStore)
	require.True(t, ok, "SQLite settings must yield a SQLiteStore")
	require.NotNil(t, store.SunCalc)

	got, err := store.getSunEventsForDate(dateStr, santiago)
	require.NoError(t, err)

	fixed := suncalc.NewSunCalc(settings.BirdNET.Latitude, settings.BirdNET.Longitude)

	date, err := wallclock.ParseDate(dateStr)
	require.NoError(t, err)
	dayStart, _ := wallclock.DayBounds(date, santiago)
	want, err := fixed.GetSunEventTimes(sunEventAnchor(dayStart))
	require.NoError(t, err)
	assert.True(t, want.Sunrise.Equal(got.Sunrise),
		"sunrise must come from %s, the date asked about", dateStr)
	assert.True(t, want.Sunset.Equal(got.Sunset),
		"sunset must come from %s, the date asked about", dateStr)

	// The previous date's events are what the skipped-midnight parse used to return.
	previous, err := fixed.GetSunEventTimes(sunEventAnchor(skipped))
	require.NoError(t, err)
	assert.False(t, previous.Sunrise.Equal(got.Sunrise),
		"sunrise must not come from the date before the skipped midnight")
}
