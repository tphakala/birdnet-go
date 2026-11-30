package migration

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	datastoreV2 "github.com/tphakala/birdnet-go/internal/datastore/v2"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/repository"
	"github.com/tphakala/birdnet-go/internal/detection"
	"github.com/tphakala/birdnet-go/internal/errors"
)

// catchUpMaxSearches is more than validationMaxRetries scans of the largest fake table
// need. A scan that does not end fails its test at this many searches instead of running
// until the test timeout.
const catchUpMaxSearches = 60_000

// catchUpLegacy serves the IDs 1..rows with the cursor, limit and total of the legacy
// search: the total counts every row after the cursor.
type catchUpLegacy struct {
	datastore.DetectionRepository
	t        *testing.T
	rows     uint
	searches int
	onSearch func(call int) // runs before the rows are read
}

func (l *catchUpLegacy) CountAll(context.Context) (int64, error) { return int64(l.rows), nil }

func (l *catchUpLegacy) Search(_ context.Context, f *datastore.DetectionFilters) ([]*detection.Result, int64, error) {
	l.searches++
	if !assert.LessOrEqual(l.t, l.searches, catchUpMaxSearches, "the scan does not end") {
		return nil, 0, errors.NewStd("search limit reached")
	}
	if l.onSearch != nil {
		l.onSearch(l.searches)
	}
	var out []*detection.Result
	for id := f.MinID + 1; id <= l.rows && len(out) < f.Limit; id++ {
		r := rateKeepResult()
		r.ID = id
		out = append(out, r)
	}
	return out, int64(l.rows) - int64(f.MinID), nil
}

// catchUpV2 keeps the v2 rows in memory.
type catchUpV2 struct {
	repository.DetectionRepository
	ids      map[uint]struct{}
	saved    []uint
	onFilter func()
	onSave   func()
}

// newCatchUpV2 holds the IDs 1..rows except the missing ones.
func newCatchUpV2(rows uint, missing ...uint) *catchUpV2 {
	v := &catchUpV2{ids: make(map[uint]struct{}, rows)}
	for id := uint(1); id <= rows; id++ {
		if !slices.Contains(missing, id) {
			v.ids[id] = struct{}{}
		}
	}
	return v
}

func (v *catchUpV2) CountAll(context.Context) (int64, error) { return int64(len(v.ids)), nil }

func (v *catchUpV2) FilterExistingIDs(_ context.Context, ids []uint) ([]uint, error) {
	if v.onFilter != nil {
		v.onFilter()
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id uint) bool {
		_, ok := v.ids[id]
		return !ok
	}), nil
}

func (v *catchUpV2) Get(context.Context, uint) (*entities.Detection, error) {
	return nil, repository.ErrDetectionNotFound
}

func (v *catchUpV2) SaveWithID(ctx context.Context, d *entities.Detection) error {
	if v.onSave != nil {
		v.onSave()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	v.ids[d.ID] = struct{}{}
	v.saved = append(v.saved, d.ID)
	return nil
}

// newCatchUpWorker returns a worker that reads one row per search. Call it inside the
// synctest bubble when the test uses one.
func newCatchUpWorker(t *testing.T, legacy *catchUpLegacy, v2 *catchUpV2) *Worker {
	t.Helper()
	sm, cleanup := setupWorkerTest(t)
	t.Cleanup(cleanup)
	w, _ := newRateKeepWorker(t)
	legacy.t = t
	w.stateManager = sm
	w.legacy = legacy
	w.v2Detection = v2
	w.batchSize = 1
	w.catchUpBatchSize = 1
	return w
}

// transitionToValidating puts a migration into VALIDATING.
func transitionToValidating(t *testing.T, sm *datastoreV2.StateManager) {
	t.Helper()
	require.NoError(t, sm.StartMigration(10))
	require.NoError(t, sm.TransitionToDualWrite())
	require.NoError(t, sm.TransitionToMigrating())
	require.NoError(t, sm.TransitionToValidating())
}

// TestWorker_RetryValidation_CatchesUpRowsAnywhereInLargeTable covers a migration whose
// validation failed: a retry must find the missing rows of a table that takes more than
// 10000 reads, the newest ones included, and complete.
func TestWorker_RetryValidation_CatchesUpRowsAnywhereInLargeTable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const rows = 10_050
		const watermark = uint(rows - 1)
		legacy := &catchUpLegacy{rows: rows}
		missing := []uint{1, rows / 2, rows - 1, rows, rows + 1}
		v2 := newCatchUpV2(rows, missing...)
		w := newCatchUpWorker(t, legacy, v2)
		transitionToValidating(t, w.stateManager)
		require.NoError(t, w.stateManager.IncrementProgress(watermark, rows))
		require.NoError(t, w.stateManager.Fail())
		legacy.rows++ // arrives between the failure and the retry

		require.NoError(t, w.stateManager.RetryValidation())
		w.handleValidatingState(t.Context())

		state, err := w.stateManager.GetState()
		require.NoError(t, err)
		assert.Equal(t, entities.MigrationStatusCompleted, state.State)
		assert.Equal(t, missing, v2.saved, "each missing row is saved once")
		assert.Equal(t, watermark, state.LastMigratedID, "the catch-up leaves the watermark alone")
	})
}

func TestWorker_RunCatchUp_FollowsRowsAddedDuringScan(t *testing.T) {
	const rows = 5
	legacy := &catchUpLegacy{rows: rows}
	legacy.onSearch = func(call int) {
		if call == rows {
			legacy.rows += 3
		}
	}
	v2 := newCatchUpV2(rows)
	w := newCatchUpWorker(t, legacy, v2)

	caught, err := w.runCatchUp(t.Context())

	require.NoError(t, err)
	assert.Equal(t, int64(3), caught)
	assert.Equal(t, []uint{6, 7, 8}, v2.saved)
}

func TestWorker_RunCatchUp_EndsWhenTableGrowsFasterThanScan(t *testing.T) {
	const startRows, growth, readSize = 10, 5, 4 // more rows arrive than one read fetches
	legacy := &catchUpLegacy{rows: startRows}
	legacy.onSearch = func(int) { legacy.rows += growth }
	// v2 holds every ID the scan can reach, so nothing needs migrating.
	w := newCatchUpWorker(t, legacy, newCatchUpV2(catchUpMaxSearches))
	w.batchSize, w.catchUpBatchSize = 2, readSize

	_, err := w.runCatchUp(t.Context())

	require.NoError(t, err)
	assert.Equal(t, (startRows+growth)/readSize+1+catchUpMaxGrowthBatches, legacy.searches,
		"the size at the first read plus the growth allowance")
}

// TestWorker_RunCatchUp_CancelLeavesRowsForNextScan pins which rows a cancelled scan marks
// dirty: the missing ones in the rest of the current batchSize block, and no later ones.
func TestWorker_RunCatchUp_CancelLeavesRowsForNextScan(t *testing.T) {
	const rows, readSize = 12, 6

	tests := []struct {
		name      string
		batchSize int
		missing   []uint
		// hook installs cancel at the call during which the context is cancelled.
		hook      func(legacy *catchUpLegacy, v2 *catchUpV2, cancel func())
		wantSaved []uint
		wantDirty []uint
	}{
		{
			name:      "between reads",
			batchSize: readSize,
			hook:      func(legacy *catchUpLegacy, _ *catchUpV2, cancel func()) { legacy.onSearch = func(int) { cancel() } },
		},
		{
			name:      "before the first row of a read",
			batchSize: 2,
			missing:   []uint{1, 2, 3, 4, 5},
			hook:      func(_ *catchUpLegacy, v2 *catchUpV2, cancel func()) { v2.onFilter = cancel },
			wantDirty: []uint{1, 2},
		},
		{
			name:      "inside a read",
			batchSize: 2,
			missing:   []uint{1, 2, 3, 4, 5},
			hook: func(_ *catchUpLegacy, v2 *catchUpV2, cancel func()) {
				saves := 0
				v2.onSave = func() {
					saves++
					if saves == 3 {
						cancel()
					}
				}
			},
			wantSaved: []uint{1, 2},
			wantDirty: []uint{3, 4},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			legacy := &catchUpLegacy{rows: rows}
			v2 := newCatchUpV2(rows, tt.missing...)
			w := newCatchUpWorker(t, legacy, v2)
			w.batchSize, w.catchUpBatchSize = tt.batchSize, readSize
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			tt.hook(legacy, v2, cancel)

			_, err := w.runCatchUp(ctx)

			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, 1, legacy.searches, "no read starts after the cancellation")
			assert.Equal(t, tt.wantSaved, v2.saved)
			dirty, err := w.stateManager.GetDirtyIDsBatch(rows)
			require.NoError(t, err)
			assert.ElementsMatch(t, tt.wantDirty, dirty)

			_, err = w.runCatchUp(t.Context())

			require.NoError(t, err)
			assert.Len(t, v2.ids, rows, "the next scan migrates every row")
			left, err := w.stateManager.GetDirtyIDCount()
			require.NoError(t, err)
			assert.Zero(t, left)
		})
	}
}

func TestWorker_HandleValidatingState_FailsWhenRowsCannotBeMigrated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const rows, missing = 3, uint(2)
		w := newCatchUpWorker(t, &catchUpLegacy{rows: rows}, newCatchUpV2(rows, missing))
		w.modelRepo = &failingModelRepo{}
		transitionToValidating(t, w.stateManager)

		w.handleValidatingState(t.Context())

		state, err := w.stateManager.GetState()
		require.NoError(t, err)
		assert.Equal(t, entities.MigrationStatusFailed, state.State)
		dirty, err := w.stateManager.GetDirtyIDsBatch(rows)
		require.NoError(t, err)
		assert.Equal(t, []uint{missing}, dirty)
	})
}

// limitSpy records the limit of every search.
type limitSpy struct {
	datastore.DetectionRepository
	limits []int
}

func (s *limitSpy) Search(ctx context.Context, f *datastore.DetectionFilters) ([]*detection.Result, int64, error) {
	s.limits = append(s.limits, f.Limit)
	return s.DetectionRepository.Search(ctx, f)
}

// TestNewWorker_CatchUpScansInLargeBatches runs the scan of a worker from NewWorker against
// SQLite on both sides, so a full read's ID list reaches the real queries.
func TestNewWorker_CatchUpScansInLargeBatches(t *testing.T) {
	const rows = catchUpScanBatchSize + 1
	detectedAt := time.Date(2026, time.January, 1, 10, 0, 0, 0, time.UTC)

	settings := &conf.Settings{}
	settings.Output.SQLite.Enabled = true
	settings.Output.SQLite.Path = filepath.Join(t.TempDir(), "legacy.db")
	store := datastore.New(settings)
	require.NoError(t, store.Open())
	t.Cleanup(func() { assert.NoError(t, store.Close()) })
	sqliteStore, ok := store.(*datastore.SQLiteStore)
	require.True(t, ok)
	require.NoError(t, sqliteStore.DB.Exec(`WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < ?)
INSERT INTO notes (id, date, time, scientific_name) SELECT x, ?, ?, ? FROM c`,
		rows, detectedAt.Format(time.DateOnly), detectedAt.Format(time.TimeOnly), rateKeepSpecies).Error)

	// Only the first and the last row are missing from v2 (it already holds rateKeepID).
	base, v2DB := newRateKeepWorker(t)
	require.NoError(t, v2DB.Exec(`WITH RECURSIVE c(x) AS (SELECT 2 UNION ALL SELECT x+1 FROM c WHERE x < ?)
INSERT OR IGNORE INTO detections (id, model_id, label_id, detected_at, confidence) SELECT x, 1, 1, ?, 0.9 FROM c`, rows-1, detectedAt.Unix()).Error)
	sm, cleanup := setupWorkerTest(t)
	t.Cleanup(cleanup)
	spy := &limitSpy{DetectionRepository: datastore.NewDetectionRepository(store, time.UTC)}
	w, err := NewWorker(&WorkerConfig{
		Legacy:             spy,
		V2Detection:        base.v2Detection,
		LabelRepo:          base.labelRepo,
		ModelRepo:          base.modelRepo,
		SourceRepo:         base.sourceRepo,
		StateManager:       sm,
		Logger:             testLogger(),
		BatchSize:          DefaultBatchSize,
		SpeciesLabelTypeID: base.speciesLabelTypeID,
	})
	require.NoError(t, err)

	caught, err := w.runCatchUp(t.Context())

	require.NoError(t, err)
	assert.Equal(t, int64(2), caught)
	assert.Equal(t, []int{catchUpScanBatchSize, catchUpScanBatchSize}, spy.limits)
	v2Count, err := base.v2Detection.CountAll(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int64(rows), v2Count)
}
