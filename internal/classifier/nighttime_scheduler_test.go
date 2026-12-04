package classifier

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/conf/conftest"
	"github.com/tphakala/birdnet-go/internal/suncalc"
)

func TestIsNighttime(t *testing.T) {
	t.Parallel()

	// Helsinki: ~60.17N, 24.94E
	sc := suncalc.NewSunCalc(60.17, 24.94)

	// Use a date with well-defined civil dusk/dawn (equinox-ish)
	// March 20: civil dawn ~05:30, civil dusk ~19:00 (approximate)
	date := time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC)
	sunTimes, err := sc.GetSunEventTimes(date)
	require.NoError(t, err)

	tests := []struct {
		name    string
		timeStr string
		want    bool
	}{
		{
			name:    "midnight is nighttime",
			timeStr: "2026-03-20T00:00:00",
			want:    true,
		},
		{
			name:    "noon is daytime",
			timeStr: "2026-03-20T12:00:00",
			want:    false,
		},
		{
			name:    "just before civil dawn is nighttime",
			timeStr: sunTimes.CivilDawn.Add(-1 * time.Minute).Format("2006-01-02T15:04:05"),
			want:    true,
		},
		{
			name:    "just after civil dawn is daytime",
			timeStr: sunTimes.CivilDawn.Add(1 * time.Minute).Format("2006-01-02T15:04:05"),
			want:    false,
		},
		{
			name:    "just before civil dusk is daytime",
			timeStr: sunTimes.CivilDusk.Add(-1 * time.Minute).Format("2006-01-02T15:04:05"),
			want:    false,
		},
		{
			name:    "just after civil dusk is nighttime",
			timeStr: sunTimes.CivilDusk.Add(1 * time.Minute).Format("2006-01-02T15:04:05"),
			want:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ts, err := time.ParseInLocation("2006-01-02T15:04:05", tt.timeStr, sunTimes.CivilDawn.Location())
			require.NoError(t, err)
			got := isNighttime(sc, ts)
			assert.Equal(t, tt.want, got, "at %s (civilDawn=%s, civilDusk=%s)",
				tt.timeStr, sunTimes.CivilDawn.Format(time.TimeOnly), sunTimes.CivilDusk.Format(time.TimeOnly))
		})
	}
}

// setSchedulerTestLocation configures a location in the global settings, so refresh
// passes its location check and the branch under test is the only thing that can
// decide the state. The previous snapshot, nil or not, is restored in cleanup. Tests
// that call it must not run in parallel.
func setSchedulerTestLocation(t *testing.T) {
	t.Helper()
	prev := conf.GetSettings()
	settings := conftest.GetTestSettings()
	settings.BirdNET.LocationConfigured = true
	conftest.SetTestSettings(settings)
	t.Cleanup(func() { conftest.SetTestSettings(prev) })
}

func TestNighttimeScheduler_NilSunCalc(t *testing.T) {
	setSchedulerTestLocation(t)

	s := newNighttimeScheduler(nil)
	// The constructor starts active, so force the opposite state before refresh
	// to see refresh itself set it.
	s.active.Store(false)

	// Nil suncalc: fail open, bat should be active
	require.NotPanics(t, func() { s.refresh(true) })
	assert.True(t, s.isActive(), "refresh with no sun calculator must fail open")
}

func TestNighttimeScheduler_DisabledSetting(t *testing.T) {
	setSchedulerTestLocation(t)

	// Inside a synctest bubble time.Now is fixed at 2000-01-01 00:00 UTC, so the
	// calculator below is in daytime for the whole test: it is early afternoon in
	// Auckland then. Without the setting-off branch refresh would fall through to
	// the daytime result and deactivate the scheduler.
	synctest.Test(t, func(t *testing.T) {
		sc := suncalc.NewSunCalc(-36.85, 174.76) // Auckland
		require.False(t, isNighttime(sc, time.Now()), "fixture location must be in daytime")

		s := newNighttimeScheduler(sc)
		// The constructor starts active, so force the opposite state before
		// refresh to see refresh itself set it.
		s.active.Store(false)

		// When nighttimeOnly is false, model should always be active
		s.refresh(false)
		assert.True(t, s.isActive(), "refresh with the setting off must activate the scheduler")
	})
}
