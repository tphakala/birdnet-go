package processor

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/datastore"
	v2 "github.com/tphakala/birdnet-go/internal/datastore/v2"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/repository"
	"github.com/tphakala/birdnet-go/internal/datastore/v2only"
	"github.com/tphakala/birdnet-go/internal/logger/logtest"
)

const (
	resetTestSpecies      = "blue jay"
	resetTestValidHours   = 24
	resetTestBaseValue    = 0.75
	resetTestLearnedValue = 0.7
	resetTestEventLimit   = 10
	resetTestWarnMarker   = "level=WARN"
	// resetTestRelearnTicks is the number of persistence ticks run after the drain.
	resetTestRelearnTicks   = 2
	resetTestPreviousLevel  = 0
	resetTestLearnedLevel   = 1
	resetTestExpectedEvents = 1
)

// newV2ThresholdTestStore opens a v2-only SQLite datastore with a dynamic
// threshold repository, the store a v2 installation runs the processor against.
func newV2ThresholdTestStore(t *testing.T) *v2only.Datastore {
	t.Helper()
	manager, err := v2.NewSQLiteManager(v2.Config{
		DirectPath: filepath.Join(t.TempDir(), "birdnet.db"),
	})
	require.NoError(t, err)
	require.NoError(t, manager.Initialize())

	db := manager.DB()
	ds, err := v2only.New(&v2only.Config{
		Manager:   manager,
		Detection: repository.NewDetectionRepository(db, nil, false, false),
		Label:     repository.NewLabelRepository(db, nil, false, false),
		Model:     repository.NewModelRepository(db, nil, false, false),
		Source:    repository.NewAudioSourceRepository(db, nil, false, false),
		Threshold: repository.NewDynamicThresholdRepository(db, nil, false, false),
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ds.Close()) })
	return ds
}

// newResetTestEntry returns the threshold a reset test learns for resetTestSpecies.
func newResetTestEntry(now time.Time) *DynamicThreshold {
	return &DynamicThreshold{
		Level:         resetTestLearnedLevel,
		BaseThreshold: resetTestBaseValue,
		Timer:         now.Add(resetTestValidHours * time.Hour),
		ValidHours:    resetTestValidHours,
		FirstCreated:  now,
		LastTriggered: now,
	}
}

// relearnAndRequireSurvivesTicks re-learns resetTestSpecies (in memory and as a
// stored event) and requires its row and its event to survive resetTestRelearnTicks
// persistence cycles.
func relearnAndRequireSurvivesTicks(t *testing.T, p *Processor, ds *v2only.Datastore, now time.Time) {
	t.Helper()
	p.thresholdsMutex.Lock()
	p.DynamicThresholds[resetTestSpecies] = newResetTestEntry(now)
	p.thresholdsMutex.Unlock()
	require.NoError(t, ds.SaveThresholdEvent(&datastore.ThresholdEvent{
		SpeciesName:   resetTestSpecies,
		PreviousLevel: resetTestPreviousLevel,
		NewLevel:      resetTestLearnedLevel,
		PreviousValue: resetTestBaseValue,
		NewValue:      resetTestLearnedValue,
		ChangeReason:  changeReasonHighConfidence,
		CreatedAt:     now,
	}))

	for tick := 1; tick <= resetTestRelearnTicks; tick++ {
		require.NoError(t, p.persistDynamicThresholds(t.Context()))
		_, err := ds.GetDynamicThreshold(resetTestSpecies)
		require.NoError(t, err, "tick %d: re-learned row must exist", tick)
		events, err := ds.GetThresholdEvents(resetTestSpecies, resetTestEventLimit)
		require.NoError(t, err)
		assert.Len(t, events, resetTestExpectedEvents, "tick %d: re-learned events must survive", tick)
	}
}

// TestResetDynamicThreshold_V2Store_SuccessfulResetQueuesNothingAndRelearnPersists
// checks that on the v2 store a successful reset leaves pendingResets empty, the
// following cycle logs no warning, and that a species re-learned afterwards keeps
// its row and events. Not parallel: it replaces the global logger.
func TestResetDynamicThreshold_V2Store_SuccessfulResetQueuesNothingAndRelearnPersists(t *testing.T) {
	cases := []struct {
		name            string
		persistedBefore bool
	}{
		{name: "persisted before reset", persistedBefore: true},
		{name: "never persisted", persistedBefore: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ds := newV2ThresholdTestStore(t)
			p := createTestProcessor()
			p.Ds = ds

			now := time.Now()

			if tc.persistedBefore {
				p.DynamicThresholds[resetTestSpecies] = newResetTestEntry(now)
				require.NoError(t, p.persistDynamicThresholds(t.Context()))
				_, err := ds.GetDynamicThreshold(resetTestSpecies)
				require.NoError(t, err, "row must exist before the reset")
			}

			logBuf := logtest.CaptureBuffer(t)
			require.NoError(t, p.ResetDynamicThreshold(resetTestSpecies))
			require.NoError(t, p.persistDynamicThresholds(t.Context()))

			p.thresholdsMutex.RLock()
			pending := len(p.pendingResets)
			p.thresholdsMutex.RUnlock()
			assert.Zero(t, pending, "a successful reset must not queue a retry")

			_, err := ds.GetDynamicThreshold(resetTestSpecies)
			require.ErrorIs(t, err, repository.ErrDynamicThresholdNotFound, "reset must have removed the row")
			assert.NotContains(t, logBuf.String(), resetTestWarnMarker, "reset and drain must not warn")

			// Re-learn after the drain: the row and its events must persist.
			relearnAndRequireSurvivesTicks(t, p, ds, now)
			assert.NotContains(t, logBuf.String(), resetTestWarnMarker, "re-learn ticks must not warn")
		})
	}
}

// TestResetDynamicThreshold_V2Store_RelearnBeforeNextCycleKeepsRowAndEvents checks
// that a species reset and re-learned before the next persistence cycle keeps its
// row and its new events on every following cycle, for a single reset and for
// reset-all (two code paths).
func TestResetDynamicThreshold_V2Store_RelearnBeforeNextCycleKeepsRowAndEvents(t *testing.T) {
	cases := []struct {
		name  string
		reset func(t *testing.T, p *Processor)
	}{
		{
			name: "single reset",
			reset: func(t *testing.T, p *Processor) {
				t.Helper()
				require.NoError(t, p.ResetDynamicThreshold(resetTestSpecies))
			},
		},
		{
			name: "reset all",
			reset: func(t *testing.T, p *Processor) {
				t.Helper()
				_, err := p.ResetAllDynamicThresholds()
				require.NoError(t, err)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ds := newV2ThresholdTestStore(t)
			p := createTestProcessor()
			p.Ds = ds

			now := time.Now()

			p.DynamicThresholds[resetTestSpecies] = newResetTestEntry(now)
			require.NoError(t, p.persistDynamicThresholds(t.Context()))

			tc.reset(t, p)

			// Re-learn before the next cycle runs.
			relearnAndRequireSurvivesTicks(t, p, ds, now)
		})
	}
}
