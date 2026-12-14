package importsapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/api/v2/apicore"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/datastore/mocks"
	datastoreV2 "github.com/tphakala/birdnet-go/internal/datastore/v2"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/migration"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/repository"
	repomocks "github.com/tphakala/birdnet-go/internal/datastore/v2/repository/mocks"
	"github.com/tphakala/birdnet-go/internal/detection"
	"github.com/tphakala/birdnet-go/internal/logger"
)

// recordGate holds the worker inside a record: entered receives once the worker
// reaches the model lookup, and the lookup returns after release is closed.
type recordGate struct {
	entered chan struct{}
	release chan struct{}
}

// stopTestEnv is a migration worker wired to a file-backed v2 SQLite database
// and a mocked legacy repository, installed as the package-level worker.
type stopTestEnv struct {
	echo   *echo.Echo
	h      *Handler
	sm     *datastoreV2.StateManager
	worker *migration.Worker
	legacy *mocks.MockDetectionRepository

	// cancelWorker cancels the context passed to the worker by startWorker.
	cancelWorker context.CancelFunc
}

// newStopTestEnv builds the environment inside the current synctest bubble.
// A nil modelRepo uses the real repository.
func newStopTestEnv(t *testing.T, modelRepo repository.ModelRepository) *stopTestEnv {
	t.Helper()
	mgr, err := datastoreV2.NewSQLiteManager(datastoreV2.Config{ConfiguredPath: filepath.Join(t.TempDir(), "v2.db")})
	require.NoError(t, err)
	require.NoError(t, mgr.Initialize())
	t.Cleanup(func() { _ = mgr.Close() })

	db := mgr.DB()
	sm := datastoreV2.NewStateManager(db)
	if modelRepo == nil {
		modelRepo = repository.NewModelRepository(db, nil, false, false)
	}
	legacy := mocks.NewMockDetectionRepository(t)
	w, err := migration.NewWorker(&migration.WorkerConfig{
		Legacy:             legacy,
		V2Detection:        repository.NewDetectionRepository(db, nil, false, false),
		LabelRepo:          repository.NewLabelRepository(db, nil, false, false),
		ModelRepo:          modelRepo,
		SourceRepo:         repository.NewAudioSourceRepository(db, nil, false, false),
		StateManager:       sm,
		Logger:             logger.NewSlogLogger(io.Discard, logger.LogLevelError, time.UTC),
		SpeciesLabelTypeID: 1,
	})
	require.NoError(t, err)

	setMigrationState(t, sm, w)

	e := echo.New()
	return &stopTestEnv{
		echo:   e,
		h:      &Handler{Core: &apicore.Core{Echo: e, Group: e.Group("/api/v2")}},
		sm:     sm,
		worker: w,
		legacy: legacy,
	}
}

// startWorker starts the worker with a context cancelled at test cleanup.
func (env *stopTestEnv) startWorker(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	env.cancelWorker = cancel
	t.Cleanup(cancel)
	require.NoError(t, env.worker.Start(ctx))
}

// toCompleted moves the state machine to COMPLETED with a watermark.
func (env *stopTestEnv) toCompleted(t *testing.T, lastID uint) {
	t.Helper()
	require.NoError(t, env.sm.StartMigration(10))
	require.NoError(t, env.sm.TransitionToDualWrite())
	require.NoError(t, env.sm.TransitionToMigrating())
	require.NoError(t, env.sm.TransitionToValidating())
	require.NoError(t, env.sm.TransitionToCutover())
	require.NoError(t, env.sm.Complete())
	require.NoError(t, env.sm.IncrementProgress(lastID, int64(lastID)))
}

// call runs a handler against a fresh recorder.
func (env *stopTestEnv) call(handler func(echo.Context) error, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	_ = handler(env.echo.NewContext(httptest.NewRequest(http.MethodPost, path, http.NoBody), rec))
	return rec
}

func TestRollbackMigration_DoesNotDrainAfterReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := newStopTestEnv(t, nil)
		env.toCompleted(t, 5)
		env.startWorker(t)
		synctest.Wait() // worker parked in tail sync

		rec := env.call(env.h.RollbackMigration, "/rollback")
		synctest.Wait()

		assert.Equal(t, http.StatusOK, rec.Code)
		state, err := env.sm.GetState()
		require.NoError(t, err)
		assert.Equal(t, entities.MigrationStatusIdle, state.State)
		assert.Zero(t, state.LastMigratedID)
		assert.Zero(t, state.MigratedRecords)
		dirty, err := env.sm.GetDirtyIDCount()
		require.NoError(t, err)
		assert.Zero(t, dirty)
		assert.False(t, env.worker.IsRunning())
		env.legacy.AssertNotCalled(t, "Search", mock.Anything, mock.Anything)
	})
}

// newCancelEnv returns an environment in DUAL_WRITE whose worker is held
// inside the first record of a three-record batch.
func newCancelEnv(t *testing.T) (*stopTestEnv, *recordGate) {
	t.Helper()
	gate := &recordGate{entered: make(chan struct{}), release: make(chan struct{})}
	models := repomocks.NewMockModelRepository(t)
	models.EXPECT().GetOrCreate(mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(context.Context, string, string, string, entities.ModelType, *string) (*entities.AIModel, error) {
			gate.entered <- struct{}{}
			<-gate.release
			return nil, io.ErrUnexpectedEOF
		})
	env := newStopTestEnv(t, models)
	env.legacy.EXPECT().Search(mock.Anything, mock.Anything).
		Return([]*detection.Result{{ID: 1}, {ID: 2}, {ID: 3}}, int64(3), nil).Once()
	require.NoError(t, env.sm.StartMigration(3))
	require.NoError(t, env.sm.TransitionToDualWrite())
	env.startWorker(t)
	<-gate.entered
	return env, gate
}

func TestCancelMigration_WaitsForInFlightBatch(t *testing.T) {
	t.Run("waits for the worker before resetting state", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			env, gate := newCancelEnv(t)
			done := make(chan struct{})
			var rec *httptest.ResponseRecorder
			go func() {
				defer close(done)
				rec = env.call(env.h.CancelMigration, "/cancel")
			}()
			synctest.Wait()
			returnedEarly := false
			select {
			case <-done:
				returnedEarly = true
			default:
			}

			close(gate.release)
			synctest.Wait()
			<-done

			assert.False(t, returnedEarly, "cancel must wait while the worker is inside a record")
			assert.Equal(t, http.StatusOK, rec.Code)
			state, err := env.sm.GetState()
			require.NoError(t, err)
			assert.Equal(t, entities.MigrationStatusIdle, state.State)
			assert.Zero(t, state.LastMigratedID)
			dirty, err := env.sm.GetDirtyIDCount()
			require.NoError(t, err)
			assert.Zero(t, dirty)
			assert.False(t, env.worker.IsRunning())
		})
	})

	t.Run("times out without cancelling", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			env, gate := newCancelEnv(t)
			done := make(chan struct{})
			var rec *httptest.ResponseRecorder
			go func() {
				defer close(done)
				rec = env.call(env.h.CancelMigration, "/cancel")
			}()
			synctest.Wait()
			time.Sleep(migrationWorkerStopTimeout)
			<-done

			assert.Equal(t, http.StatusConflict, rec.Code)
			state, err := env.sm.GetState()
			require.NoError(t, err)
			assert.Equal(t, entities.MigrationStatusDualWrite, state.State)

			close(gate.release)
			synctest.Wait()
		})
	})
}

// completedEnvWithBlockedDrain returns an environment in COMPLETED whose worker
// is parked in tail sync and whose final drain blocks inside the legacy Search
// until release is closed.
func completedEnvWithBlockedDrain(t *testing.T) (env *stopTestEnv, release chan struct{}) {
	t.Helper()
	const watermark = 5
	release = make(chan struct{})
	env = newStopTestEnv(t, nil)
	env.legacy.EXPECT().
		Search(mock.Anything, mock.MatchedBy(func(f *datastore.DetectionFilters) bool { return f.MinID == watermark })).
		RunAndReturn(func(context.Context, *datastore.DetectionFilters) ([]*detection.Result, int64, error) {
			<-release
			return []*detection.Result{{ID: watermark + 1}}, 1, nil
		}).Once()
	env.toCompleted(t, watermark)
	env.startWorker(t)
	synctest.Wait() // worker parked in tail sync
	setMigrationWorkerCancel(t, env.cancelWorker)
	return env, release
}

func TestStopMigrationWorker_DrainsBeforeReturning(t *testing.T) {
	t.Run("returns after the final drain", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			env, release := completedEnvWithBlockedDrain(t)
			returned := make(chan error, 1)
			go func() { returned <- StopMigrationWorker(t.Context()) }()
			synctest.Wait()
			select {
			case err := <-returned:
				assert.Fail(t, "StopMigrationWorker returned while the final drain was still running", "error: %v", err)
			default:
			}

			close(release)
			synctest.Wait()

			require.NoError(t, <-returned)
			state, err := env.sm.GetState()
			require.NoError(t, err)
			assert.Equal(t, uint(6), state.LastMigratedID, "the drain must finish before shutdown returns")
			assert.False(t, env.worker.IsRunning())
		})
	})

	t.Run("bounded by the shutdown wait and the grace", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			env, release := completedEnvWithBlockedDrain(t)
			started := time.Now()
			err := StopMigrationWorker(t.Context())
			waited := time.Since(started)

			close(release)
			synctest.Wait()

			require.ErrorIs(t, err, migration.ErrWorkerStopTimeout)
			assert.Equal(t, migrationWorkerShutdownWait+migrationWorkerShutdownGrace, waited)
			assert.False(t, env.worker.IsRunning())
			env.assertProgress(t, 5, 5, 0)
		})
	})
}

// assertProgress checks the watermark, the migrated count and the dirty id count,
// and that no error was recorded.
func (env *stopTestEnv) assertProgress(t *testing.T, watermark uint, migrated, dirty int64) {
	t.Helper()
	state, err := env.sm.GetState()
	require.NoError(t, err)
	assert.Equal(t, watermark, state.LastMigratedID, "watermark")
	assert.Equal(t, migrated, state.MigratedRecords, "migrated records")
	assert.Empty(t, state.ErrorMessage)
	count, err := env.sm.GetDirtyIDCount()
	require.NoError(t, err)
	assert.Equal(t, dirty, count, "dirty ids")
}

// convertibleRow returns a legacy row that converts to a v2 detection.
func convertibleRow(id uint) *detection.Result {
	return &detection.Result{
		ID:        id,
		Timestamp: time.Unix(int64(id), 0),
		Species:   detection.Species{ScientificName: "Parus major"},
		Model:     detection.DefaultModelInfo(),
	}
}

// newSlowLookupEnv returns an environment whose legacy store holds rows 1 to
// lastRow. While slow holds a duration, the v2 model lookup of a row takes that
// long, or until its context ends.
func newSlowLookupEnv(t *testing.T, lastRow uint) (env *stopTestEnv, slow *atomic.Int64) {
	t.Helper()
	slow = &atomic.Int64{}
	models := repomocks.NewMockModelRepository(t)
	models.EXPECT().GetOrCreate(mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(ctx context.Context, _, _, _ string, _ entities.ModelType, _ *string) (*entities.AIModel, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(slow.Load())):
				return &entities.AIModel{ID: 1}, nil
			}
		}).Maybe()
	env = newStopTestEnv(t, models)
	// Runs after startWorker's cancel and before the database closes, so a failed
	// assertion reports instead of leaving the worker blocked in the bubble.
	t.Cleanup(func() {
		slow.Store(0)
		time.Sleep(2 * migrationWorkerStopTimeout)
		synctest.Wait()
	})
	env.legacy.EXPECT().Search(mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, f *datastore.DetectionFilters) ([]*detection.Result, int64, error) {
			rows := make([]*detection.Result, 0, lastRow)
			for id := f.MinID + 1; id <= lastRow; id++ {
				rows = append(rows, convertibleRow(id))
			}
			return rows, int64(len(rows)), nil
		}).Maybe()
	return env, slow
}

// A drain interrupted between two rows records the rows it finished, and the next
// run continues after them.
func TestStopMigrationWorker_InterruptedDrainResumesOnNextRun(t *testing.T) {
	const (
		watermark = 5
		lastRow   = 8
		// The wait ends while the drain is in the second of its three rows.
		rowTime = migrationWorkerShutdownWait * 3 / 5
	)
	synctest.Test(t, func(t *testing.T) {
		env, slow := newSlowLookupEnv(t, lastRow)
		slow.Store(int64(rowTime))
		env.toCompleted(t, watermark)
		env.startWorker(t)
		synctest.Wait() // worker parked in tail sync
		setMigrationWorkerCancel(t, env.cancelWorker)

		started := time.Now()
		err := StopMigrationWorker(t.Context())
		waited := time.Since(started)
		time.Sleep(migrationWorkerStopTimeout)
		synctest.Wait()
		env.assertProgress(t, watermark+2, watermark+2, 1)
		dirty, dirtyErr := env.sm.GetDirtyIDs(0, 0)
		require.NoError(t, dirtyErr)
		assert.Equal(t, []uint{watermark + 2}, dirty, "the row the drain stopped at")
		require.NoError(t, err)
		assert.Equal(t, 2*rowTime, waited)

		slow.Store(0)
		env.startWorker(t)
		synctest.Wait()
		setMigrationWorkerCancel(t, env.cancelWorker)
		require.NoError(t, StopMigrationWorker(t.Context()))
		env.assertProgress(t, lastRow, lastRow, 1) // a complete drain marks nothing

		env.startWorker(t)
		time.Sleep(tailSyncWait)
		synctest.Wait()
		env.assertProgress(t, lastRow, lastRow, 0) // the periodic retry clears the mark
	})
}

// A periodic batch cut by a shutdown keeps marking its rows dirty: the dirty ids
// make the next boot run the migration again, which also catches up related rows.
func TestStopMigrationWorker_PeriodicBatchCutByShutdownMarksDirty(t *testing.T) {
	const (
		watermark = 5
		lastRow   = 8
	)
	synctest.Test(t, func(t *testing.T) {
		env, slow := newSlowLookupEnv(t, lastRow)
		slow.Store(int64(migrationWorkerStopTimeout))
		env.toCompleted(t, watermark)
		env.startWorker(t)
		time.Sleep(tailSyncWait) // the periodic batch is inside its first row
		synctest.Wait()
		setMigrationWorkerCancel(t, env.cancelWorker)

		require.NoError(t, StopMigrationWorker(t.Context()))

		env.assertProgress(t, lastRow, watermark, lastRow-watermark)
	})
}

func TestStopMigrationWorker_SpentContextKeepsGrace(t *testing.T) {
	const (
		watermark = 5
		spent     = migrationWorkerShutdownWait / 2
		rowTime   = spent + migrationWorkerShutdownGrace/2
	)
	synctest.Test(t, func(t *testing.T) {
		env, slow := newSlowLookupEnv(t, watermark+2)
		slow.Store(int64(rowTime))
		env.toCompleted(t, watermark)
		env.startWorker(t)
		synctest.Wait() // worker parked in tail sync
		setMigrationWorkerCancel(t, env.cancelWorker)

		ctx, cancel := context.WithTimeout(t.Context(), spent)
		defer cancel()
		started := time.Now()
		require.NoError(t, StopMigrationWorker(ctx), "the drain must get the grace although ctx has ended")
		assert.Equal(t, rowTime, time.Since(started))
		assert.False(t, env.worker.IsRunning())
		env.assertProgress(t, watermark+1, watermark+1, 1) // interrupted when ctx ended, in the first of its two rows
	})
}

// A worker that is not in its final drain gets no extra wait and is not interrupted,
// also when an earlier run of it has drained.
func TestStopMigrationWorker_NoGraceOutsideTheDrain(t *testing.T) {
	const watermark = 5
	synctest.Test(t, func(t *testing.T) {
		env := newStopTestEnv(t, nil)
		var block atomic.Bool
		release := make(chan struct{})
		env.legacy.EXPECT().Search(mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, f *datastore.DetectionFilters) ([]*detection.Result, int64, error) {
				if !block.Load() || f.MinID > watermark {
					return nil, 0, nil
				}
				<-release
				return []*detection.Result{convertibleRow(watermark + 1)}, 1, nil
			})
		env.toCompleted(t, watermark)
		env.startWorker(t)
		synctest.Wait()
		setMigrationWorkerCancel(t, env.cancelWorker)
		require.NoError(t, StopMigrationWorker(t.Context()))

		block.Store(true)
		env.startWorker(t)
		time.Sleep(tailSyncWait) // the periodic batch blocks in Search
		synctest.Wait()
		setMigrationWorkerCancel(t, env.cancelWorker)
		started := time.Now()
		err := StopMigrationWorker(t.Context())
		waited := time.Since(started)
		close(release)
		synctest.Wait()

		require.ErrorIs(t, err, migration.ErrWorkerStopTimeout)
		assert.Equal(t, migrationWorkerShutdownWait, waited)
		env.assertProgress(t, watermark+1, watermark, 1) // the cut periodic batch marks its row dirty
	})
}

// A failed batch waits before the next attempt, and a stop ends that wait.
func TestStopMigrationWorker_EndsBatchErrorBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := newStopTestEnv(t, nil)
		var attempts atomic.Int64
		env.legacy.EXPECT().Search(mock.Anything, mock.Anything).
			RunAndReturn(func(context.Context, *datastore.DetectionFilters) ([]*detection.Result, int64, error) {
				attempts.Add(1)
				return nil, 0, io.ErrUnexpectedEOF
			})
		require.NoError(t, env.sm.StartMigration(1))
		require.NoError(t, env.sm.TransitionToDualWrite())
		env.startWorker(t)
		synctest.Wait()
		assert.Equal(t, int64(1), attempts.Load())
		time.Sleep(migration.DefaultErrorBackoff)
		synctest.Wait()
		assert.Equal(t, int64(2), attempts.Load())
		assert.True(t, env.worker.IsRunning())

		setMigrationWorkerCancel(t, env.cancelWorker)
		started := time.Now()
		require.NoError(t, StopMigrationWorker(t.Context()))
		assert.Zero(t, time.Since(started))
		assert.Equal(t, int64(2), attempts.Load())
	})
}

func TestStopMigrationWorker_MidMigrationStopDoesNotBackOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env, slow := newSlowLookupEnv(t, 1)
		slow.Store(int64(migrationWorkerStopTimeout))
		require.NoError(t, env.sm.StartMigration(1))
		require.NoError(t, env.sm.TransitionToDualWrite())
		env.startWorker(t)
		synctest.Wait() // worker inside the only row of its batch
		setMigrationWorkerCancel(t, env.cancelWorker)

		started := time.Now()
		require.NoError(t, StopMigrationWorker(t.Context()))
		assert.Zero(t, time.Since(started))
		env.assertProgress(t, 0, 0, 1)
	})
}

func TestCancelMigration_CompletedKeepsTailSync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const watermark = 5
		env := newStopTestEnv(t, nil)
		env.toCompleted(t, watermark)
		env.startWorker(t)
		synctest.Wait() // worker parked in tail sync

		rec := env.call(env.h.CancelMigration, "/cancel")
		synctest.Wait()

		assert.Equal(t, http.StatusConflict, rec.Code, "a completed migration cannot be cancelled")
		state, err := env.sm.GetState()
		require.NoError(t, err)
		assert.Equal(t, entities.MigrationStatusCompleted, state.State)
		assert.True(t, env.worker.IsRunning(), "a rejected cancel must leave tail sync running")

		// Stopping a worker in the COMPLETED state runs one final drain from the
		// watermark. Expect it here: left to the test cleanup, it races the
		// database close and fails the test when it wins.
		env.legacy.EXPECT().
			Search(mock.Anything, mock.MatchedBy(func(f *datastore.DetectionFilters) bool { return f.MinID == watermark })).
			Return(nil, int64(0), nil).Once()
		env.cancelWorker()
		synctest.Wait()
		assert.False(t, env.worker.IsRunning(), "the worker must exit after its final drain")
	})
}

// tailSyncWait exceeds the worker tail sync interval (10s, migration/worker.go:73).
const tailSyncWait = 15 * time.Second

func TestRollbackMigration_TimeoutKeepsState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const watermark = 5
		release := make(chan struct{})
		env := newStopTestEnv(t, nil)
		env.legacy.EXPECT().Search(mock.Anything, mock.Anything).
			RunAndReturn(func(context.Context, *datastore.DetectionFilters) ([]*detection.Result, int64, error) {
				<-release
				return nil, 0, nil
			}).Once()
		env.toCompleted(t, watermark)
		env.startWorker(t)
		time.Sleep(tailSyncWait) // the periodic batch blocks in Search
		synctest.Wait()

		done := make(chan struct{})
		var rec *httptest.ResponseRecorder
		go func() {
			defer close(done)
			rec = env.call(env.h.RollbackMigration, "/rollback")
		}()
		synctest.Wait()
		time.Sleep(migrationWorkerStopTimeout)
		<-done

		assert.Equal(t, http.StatusConflict, rec.Code)
		state, err := env.sm.GetState()
		require.NoError(t, err)
		assert.Equal(t, entities.MigrationStatusCompleted, state.State, "rollback must not reset the state while the worker is still running")

		close(release)
		synctest.Wait()
	})
}
