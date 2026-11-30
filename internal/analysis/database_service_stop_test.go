package analysis

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	importsapi "github.com/tphakala/birdnet-go/internal/api/v2/imports"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	datastoreV2 "github.com/tphakala/birdnet-go/internal/datastore/v2"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/migration"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/repository"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/telemetry"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

const (
	// stopTestShutdownWait is how long a shutdown waits for the migration worker
	// before it ends the final drain (migrationWorkerShutdownWait in importsapi).
	stopTestShutdownWait = 2 * time.Second
	// pastShutdownWait ends after that wait and before the grace of an interrupted drain.
	pastShutdownWait = stopTestShutdownWait + 100*time.Millisecond
	// stopTestBudget is the context of a Stop call, the core shutdown tier.
	stopTestBudget = 3 * time.Second
	// stopTestTailSync outlasts the interval of the worker's tail sync.
	stopTestTailSync = 15 * time.Second
	// stopTestSettle outlasts every delay a test adds and the worker's backoffs.
	stopTestSettle = 30 * time.Second
)

// bindRecordingTransport captures Sentry events. Call it outside the synctest bubble.
func bindRecordingTransport(t *testing.T) *sentry.MockTransport {
	t.Helper()
	telemetry.EnableTestMode()
	t.Cleanup(telemetry.DisableTestMode)
	hub := sentry.CurrentHub()
	original := hub.Client()
	tr := &sentry.MockTransport{}
	client, err := sentry.NewClient(sentry.ClientOptions{Transport: tr})
	require.NoError(t, err)
	hub.BindClient(client)
	t.Cleanup(func() { hub.BindClient(original) })
	return tr
}

// slowLegacyStore delays the return of a legacy read that has already run. The
// keys of delays are the names of relatedSites and imageCacheRead.
type slowLegacyStore struct {
	datastore.Interface
	delays    map[string]time.Duration
	deadline  time.Time // when set, reads that start later are recorded
	lateReads []string
}

const imageCacheRead = "image cache"

// read is called for every legacy read the final drain makes and for the image
// cache read. It sleeps when site has a delay.
func (s *slowLegacyStore) read(site string) {
	if !s.deadline.IsZero() && time.Now().After(s.deadline) {
		s.lateReads = append(s.lateReads, site)
	}
	time.Sleep(s.delays[site])
}

func (s *slowLegacyStore) SearchNotesAdvanced(filters *datastore.AdvancedSearchFilters) ([]datastore.Note, int64, error) {
	defer s.read("detections")
	return s.Interface.SearchNotesAdvanced(filters)
}

func (s *slowLegacyStore) GetCommentsBatch(afterID uint, batchSize int) ([]datastore.NoteComment, error) {
	defer s.read(commentsSite.name)
	return s.Interface.GetCommentsBatch(afterID, batchSize)
}

func (s *slowLegacyStore) GetResultsBatch(afterNoteID, afterResultID uint, batchSize int) ([]datastore.Results, error) {
	defer s.read(predictionsSite.name)
	return s.Interface.GetResultsBatch(afterNoteID, afterResultID, batchSize)
}

func (s *slowLegacyStore) GetReviewsBatch(afterID uint, batchSize int) ([]datastore.NoteReview, error) {
	defer s.read(reviewsSite.name)
	return s.Interface.GetReviewsBatch(afterID, batchSize)
}

func (s *slowLegacyStore) GetLocksBatch(afterNoteID uint, batchSize int) ([]datastore.NoteLock, error) {
	defer s.read(locksSite.name)
	return s.Interface.GetLocksBatch(afterNoteID, batchSize)
}

func (s *slowLegacyStore) GetAllImageCaches(provider string) ([]datastore.ImageCache, error) {
	defer s.read(imageCacheRead)
	return s.Interface.GetAllImageCaches(provider)
}

// serviceStopEnv is a DatabaseService over file-backed legacy and v2 SQLite
// databases with a real migration worker, installed as the package-level worker.
type serviceStopEnv struct {
	svc    *DatabaseService
	store  *datastore.SQLiteStore
	legacy *slowLegacyStore
	worker *migration.Worker
	sm     *datastoreV2.StateManager
	logs   *bytes.Buffer // Warn and above of the worker and of the v2 manager
}

// newServiceStopEnv builds the environment inside the current synctest bubble,
// with the migration in MIGRATING.
func newServiceStopEnv(t *testing.T) *serviceStopEnv {
	t.Helper()
	env := openServiceStopEnv(t, filepath.Join(t.TempDir(), "birdnet.db"))
	require.NoError(t, env.sm.StartMigration(0))
	require.NoError(t, env.sm.TransitionToDualWrite())
	require.NoError(t, env.sm.TransitionToMigrating())
	return env
}

// openServiceStopEnv builds the environment over the databases at path, which are
// created when they do not exist.
func openServiceStopEnv(t *testing.T, path string) *serviceStopEnv {
	t.Helper()
	settings := &conf.Settings{}
	settings.Output.SQLite.Enabled = true
	settings.Output.SQLite.Path = path

	// Built around an opened connection: SQLiteStore.Open starts monitoring
	// goroutines the bubble would wait for.
	db, err := gorm.Open(sqlite.Open(settings.Output.SQLite.Path+"?_journal_mode=WAL&_synchronous=NORMAL"),
		&gorm.Config{Logger: gormlogger.Discard})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	store := &datastore.SQLiteStore{Settings: settings}
	store.DB = db

	env := &serviceStopEnv{
		store:  store,
		legacy: &slowLegacyStore{Interface: store, delays: map[string]time.Duration{}},
		logs:   &bytes.Buffer{},
	}
	env.svc = &DatabaseService{settings: settings, dataStore: store}
	// Registered first, so a failed assertion ends the worker and closes every
	// database instead of hanging the bubble.
	t.Cleanup(func() {
		time.Sleep(stopTestSettle) // the worker's context is cancelled by start's cleanup
		synctest.Wait()
		_ = env.svc.Stop(t.Context())
		importsapi.SetMigrationDependencies(nil, nil)
		importsapi.SetMigrationWorkerCancel(nil)
	})

	require.NoError(t, db.AutoMigrate(&datastore.Note{}, &datastore.Results{}, &datastore.NoteReview{},
		&datastore.NoteComment{}, &datastore.NoteLock{}, &datastore.ImageCache{}, &datastore.DynamicThreshold{},
		&datastore.ThresholdEvent{}, &datastore.DailyEvents{}, &datastore.HourlyWeather{}, &datastore.NotificationHistory{}))

	log := logger.NewSlogLogger(env.logs, logger.LogLevelWarn, time.UTC)
	mgr, err := datastoreV2.NewSQLiteManager(datastoreV2.Config{ConfiguredPath: settings.Output.SQLite.Path, Logger: log})
	require.NoError(t, err)
	env.svc.v2Manager = mgr
	require.NoError(t, mgr.Initialize())
	v2 := mgr.DB()
	env.sm = datastoreV2.NewStateManager(v2)

	labels := repository.NewLabelRepository(v2, nil, false, false)
	detections := repository.NewDetectionRepository(v2, nil, false, false)
	related := migration.NewRelatedDataMigrator(&migration.RelatedDataMigratorConfig{
		LegacyStore: env.legacy, DetectionRepo: detections, LabelRepo: labels, StateManager: env.sm,
		Logger: log, DefaultModelID: 1, SpeciesLabelTypeID: 1,
		BatchSize: 1, PredictionsBatchSize: 1,
	})
	env.worker, err = migration.NewWorker(&migration.WorkerConfig{
		Legacy:          datastore.NewDetectionRepository(env.legacy, time.UTC),
		V2Detection:     detections,
		LabelRepo:       labels,
		ModelRepo:       repository.NewModelRepository(v2, nil, false, false),
		SourceRepo:      repository.NewAudioSourceRepository(v2, nil, false, false),
		StateManager:    env.sm,
		RelatedMigrator: related,
		AuxiliaryMigrator: migration.NewAuxiliaryMigrator(&migration.AuxiliaryMigratorConfig{
			LegacyStore: env.legacy, LabelRepo: labels,
			WeatherRepo:      repository.NewWeatherRepository(v2, nil, false, false),
			ImageCacheRepo:   repository.NewImageCacheRepository(v2, nil, labels, false, false),
			ThresholdRepo:    repository.NewDynamicThresholdRepository(v2, nil, false, false),
			NotificationRepo: repository.NewNotificationHistoryRepository(v2, nil, labels, false, false),
			Logger:           log, DefaultModelID: 1, SpeciesLabelTypeID: 1,
		}),
		Logger:             log,
		SpeciesLabelTypeID: 1,
		BatchSize:          1,
		Telemetry:          migration.NewMigrationTelemetry("sqlite"),
	})
	require.NoError(t, err)
	importsapi.SetMigrationDependencies(env.sm, env.worker)
	return env
}

// toCompleted moves the migration to COMPLETED with the related cursors recorded.
func (env *serviceStopEnv) toCompleted(t *testing.T) {
	t.Helper()
	_, err := env.sm.BeginRelatedSync()
	require.NoError(t, err)
	require.NoError(t, env.sm.TransitionToValidating())
	require.NoError(t, env.sm.TransitionToCutover())
	require.NoError(t, env.sm.Complete())
}

// seedNotes stores notes 1 to n in the legacy database.
func (env *serviceStopEnv) seedNotes(t *testing.T, n uint) {
	t.Helper()
	for id := uint(1); id <= n; id++ {
		env.seedNote(t, id)
	}
}

// seedNote stores one note in the legacy database.
func (env *serviceStopEnv) seedNote(t *testing.T, id uint) {
	t.Helper()
	require.NoError(t, env.store.DB.Create(&datastore.Note{
		ID: id, SourceNode: "n", Date: "2026-01-01", Time: "10:00:00",
		ScientificName: "Parus major", CommonName: "Great Tit", Confidence: 0.9,
	}).Error)
}

// seedDetections stores notes 1 to n in both databases and sets the watermark.
func (env *serviceStopEnv) seedDetections(t *testing.T, n uint) {
	t.Helper()
	env.seedNotes(t, n)
	v2 := env.svc.v2Manager.DB()
	require.NoError(t, v2.Where("id = ?", 1).FirstOrCreate(&entities.AIModel{
		ID: 1, Name: "m", Version: "1", ModelType: entities.ModelTypeBird,
	}).Error)
	label, err := repository.NewLabelRepository(v2, nil, false, false).GetOrCreate(t.Context(), "Parus major", 1, 1, nil)
	require.NoError(t, err)
	for id := uint(1); id <= n; id++ {
		require.NoError(t, v2.Create(&entities.Detection{ID: id, LabelID: label.ID, ModelID: 1, DetectedAt: 1, Confidence: 0.9}).Error)
	}
	require.NoError(t, env.sm.IncrementProgress(n, int64(n)))
}

// unmigrated reports what the boot check says about a stopped service's databases.
func (env *serviceStopEnv) unmigrated(t *testing.T) bool {
	t.Helper()
	pending, err := datastoreV2.HasUnmigratedLegacyRecords(env.store.Settings, GetLogger())
	require.NoError(t, err)
	return pending
}

// slowLookups makes every v2 read of table take delay.
func (env *serviceStopEnv) slowLookups(t *testing.T, table string, delay time.Duration) {
	t.Helper()
	require.NoError(t, env.svc.v2Manager.DB().Callback().Query().Before("gorm:query").Register("test:slow_lookup", func(db *gorm.DB) {
		if db.Statement.Table == table {
			time.Sleep(delay)
		}
	}))
}

// slowWrites makes every v2 insert into table and delete from it outlast the
// shutdown wait, inside its transaction.
func (env *serviceStopEnv) slowWrites(t *testing.T, table string) {
	t.Helper()
	slow := func(db *gorm.DB) {
		if db.Statement.Table == table {
			time.Sleep(pastShutdownWait)
		}
	}
	callbacks := env.svc.v2Manager.DB().Callback()
	require.NoError(t, callbacks.Create().Before("gorm:create").Register("test:slow_insert", slow))
	require.NoError(t, callbacks.Delete().Before("gorm:delete").Register("test:slow_delete", slow))
}

// start runs the worker until it is parked or inside a delayed read.
func (env *serviceStopEnv) start(t *testing.T) context.CancelFunc {
	t.Helper()
	runCtx, cancelRun := context.WithCancel(t.Context())
	env.legacy.deadline = time.Now().Add(stopTestShutdownWait)
	t.Cleanup(cancelRun)
	importsapi.SetMigrationWorkerCancel(cancelRun)
	require.NoError(t, env.worker.Start(runCtx))
	synctest.Wait()
	return cancelRun
}

// stopService stops the database service within the core shutdown budget.
func (env *serviceStopEnv) stopService(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), stopTestBudget)
	defer cancel()
	require.NoError(t, env.svc.Stop(ctx))
}

// reopenedV2 is what the v2 file of a stopped service holds.
type reopenedV2 struct {
	state   *entities.MigrationState
	cursors entities.RelatedSyncCursors
	rows    int64 // rows of the table asked for
	dirty   int64
	// correctReviews counts the reviews with the verdict relatedSites writes.
	correctReviews int64
}

// reopened reads the v2 file of a stopped service and counts the rows of table.
func (env *serviceStopEnv) reopened(t *testing.T, table string) reopenedV2 {
	t.Helper()
	mgr, err := datastoreV2.NewSQLiteManager(datastoreV2.Config{ConfiguredPath: env.store.Settings.Output.SQLite.Path})
	require.NoError(t, err)
	defer func() { _ = mgr.Close() }()
	var got reopenedV2
	sm := datastoreV2.NewStateManager(mgr.DB())
	got.state, err = sm.GetState()
	require.NoError(t, err)
	got.cursors, _ = got.state.RelatedSyncCursors()
	got.dirty, err = sm.GetDirtyIDCount()
	require.NoError(t, err)
	require.NoError(t, mgr.DB().Table(table).Count(&got.rows).Error)
	require.NoError(t, mgr.DB().Model(&entities.DetectionReview{}).
		Where("verified = ?", entities.VerificationCorrect).Count(&got.correctReviews).Error)
	return got
}

// relatedSite is one related data pass of the final drain: the v2 table it writes
// and the legacy row it copies.
type relatedSite struct {
	name  string
	table string
	row   func(noteID, id uint) any
}

var (
	commentsSite = relatedSite{"comments", "detection_comments", func(noteID, id uint) any {
		return &datastore.NoteComment{ID: id, NoteID: noteID, Entry: "x"}
	}}
	predictionsSite = relatedSite{"predictions", "detection_predictions", func(noteID, id uint) any {
		return &datastore.Results{ID: id, NoteID: noteID, Species: "Turdus merula", Confidence: 0.6}
	}}
	locksSite = relatedSite{"locks", "detection_locks", func(noteID, id uint) any {
		return &datastore.NoteLock{ID: id, NoteID: noteID, LockedAt: time.Unix(1, 0)}
	}}
	reviewsSite = relatedSite{"reviews", "detection_reviews", func(noteID, id uint) any {
		return &datastore.NoteReview{ID: id, NoteID: noteID, Verified: string(entities.VerificationCorrect)}
	}}
	relatedSites = []relatedSite{commentsSite, predictionsSite, locksSite, reviewsSite}
)

// A shutdown wait that ends during a legacy read of the drain: the rows it returns
// are left alone and the worker is gone before the databases close.
func TestDatabaseService_Stop_InterruptsDrainBeforeClosing(t *testing.T) {
	for _, site := range relatedSites {
		t.Run(site.name, func(t *testing.T) {
			tr := bindRecordingTransport(t)
			synctest.Test(t, func(t *testing.T) {
				env := newServiceStopEnv(t)
				env.seedDetections(t, 1)
				env.toCompleted(t)
				require.NoError(t, env.store.DB.Create(site.row(1, 1)).Error)
				env.legacy.delays[site.name] = pastShutdownWait
				env.start(t)

				env.stopService(t)

				assert.False(t, env.worker.IsRunning(), "the worker must have returned before the databases close")
				assert.Nil(t, env.store.DB, "the legacy store closes once the worker has returned")
				time.Sleep(stopTestSettle)
				synctest.Wait()
				assert.Empty(t, tr.Events())
				assert.Empty(t, env.logs.String())
				got := env.reopened(t, site.table)
				assert.Zero(t, got.rows, "the rows of the read are left alone")
				assert.Nil(t, got.state.RelatedReconciledAt, "the pass was not complete")
			})
		})
	}
}

// A shutdown wait that ends during a v2 write of the drain: the write commits and is
// recorded, and neither the next row nor a legacy read is started.
func TestDatabaseService_Stop_InFlightWriteCommits(t *testing.T) {
	const notes = 2
	inserts := func(site relatedSite) func(*testing.T, *serviceStopEnv) {
		return func(t *testing.T, env *serviceStopEnv) {
			t.Helper()
			env.seedDetections(t, notes)
			for id := uint(1); id <= notes; id++ {
				require.NoError(t, env.store.DB.Create(site.row(id, id)).Error)
			}
		}
	}

	tests := []struct {
		name     string
		table    string
		setup    func(*testing.T, *serviceStopEnv)
		wantRows int64
		check    func(*testing.T, reopenedV2)
	}{
		{
			name:  "detection",
			table: "detections",
			setup: func(t *testing.T, env *serviceStopEnv) {
				t.Helper()
				env.seedNotes(t, notes)
			},
			wantRows: 1,
			check: func(t *testing.T, got reopenedV2) {
				t.Helper()
				assert.Equal(t, uint(1), got.state.LastMigratedID)
				assert.Equal(t, int64(1), got.dirty, "the drain stopped at this row")
			},
		},
		{
			name: "comments", table: commentsSite.table, setup: inserts(commentsSite), wantRows: 1,
			check: func(t *testing.T, got reopenedV2) {
				t.Helper()
				assert.Equal(t, uint(1), got.cursors.CommentID)
			},
		},
		{name: "predictions", table: predictionsSite.table, setup: inserts(predictionsSite), wantRows: 1},
		{
			name: "locks in one write", table: locksSite.table, setup: inserts(locksSite), wantRows: notes,
			check: func(t *testing.T, got reopenedV2) {
				t.Helper()
				assert.Nil(t, got.state.RelatedReconciledAt, "the reviews pass was not reached")
			},
		},
		{
			name:  "removed locks",
			table: locksSite.table,
			setup: func(t *testing.T, env *serviceStopEnv) {
				t.Helper()
				env.seedDetections(t, notes)
				for id := uint(1); id <= notes; id++ {
					require.NoError(t, env.svc.v2Manager.DB().Create(&entities.DetectionLock{DetectionID: id, LockedAt: time.Unix(1, 0)}).Error)
				}
			},
			wantRows: 1,
		},
		{
			name: "reviews in one write", table: reviewsSite.table, setup: inserts(reviewsSite), wantRows: notes,
			check: func(t *testing.T, got reopenedV2) {
				t.Helper()
				assert.NotNil(t, got.state.RelatedReconciledAt, "the pass was complete")
			},
		},
		{
			name:  "changed reviews",
			table: reviewsSite.table,
			setup: func(t *testing.T, env *serviceStopEnv) {
				t.Helper()
				inserts(reviewsSite)(t, env)
				for id := uint(1); id <= notes; id++ {
					require.NoError(t, env.svc.v2Manager.DB().Create(&entities.DetectionReview{
						DetectionID: id, Verified: entities.VerificationFalsePositive,
					}).Error)
				}
			},
			wantRows: notes,
			check: func(t *testing.T, got reopenedV2) {
				t.Helper()
				assert.Equal(t, int64(1), got.correctReviews)
				assert.Nil(t, got.state.RelatedReconciledAt, "the pass was not complete")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				env := newServiceStopEnv(t)
				tt.setup(t, env)
				env.toCompleted(t)
				env.slowWrites(t, tt.table)
				env.start(t)

				env.stopService(t)

				assert.False(t, env.worker.IsRunning())
				time.Sleep(stopTestSettle)
				synctest.Wait()
				assert.Empty(t, env.legacy.lateReads, "no legacy read starts after the interrupt")
				got := env.reopened(t, tt.table)
				assert.Equal(t, tt.wantRows, got.rows)
				if tt.check != nil {
					tt.check(t, got)
				}
			})
		})
	}
}

// A shutdown wait that ends in the last pending detection completes the copy of the
// detections, but not of the related data. The next boot must not switch to v2
// until a run of the worker has copied that too.
func TestDatabaseService_Stop_InterruptInLastDetectionKeepsRelatedReachable(t *testing.T) {
	const lateNote = 2
	for _, writing := range []bool{false, true} {
		name := "in a lookup"
		if writing {
			name = "in the insert"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				env := newServiceStopEnv(t)
				env.seedDetections(t, lateNote-1)
				env.toCompleted(t)
				env.seedNote(t, lateNote)
				require.NoError(t, env.store.DB.Create(commentsSite.row(lateNote, 1)).Error)
				if writing {
					env.slowWrites(t, "detections")
				} else {
					env.slowLookups(t, "detections", pastShutdownWait)
				}
				env.start(t)

				env.stopService(t)

				require.False(t, env.worker.IsRunning())
				got := env.reopened(t, commentsSite.table)
				assert.Equal(t, uint(lateNote), got.state.LastMigratedID)
				require.Zero(t, got.rows, "the related data was not reached")
				assert.True(t, env.unmigrated(t), "the next boot must stay on the legacy schema")

				// The next boot: its worker copies the comment and clears the marker.
				next := openServiceStopEnv(t, env.store.Settings.Output.SQLite.Path)
				next.start(t)
				time.Sleep(stopTestTailSync)
				synctest.Wait()
				next.stopService(t)

				got = next.reopened(t, commentsSite.table)
				assert.Equal(t, int64(1), got.rows)
				assert.Zero(t, got.dirty)
				assert.Empty(t, got.state.ErrorMessage)
				assert.False(t, next.unmigrated(t), "the boot after that can switch to v2")
			})
		})
	}
}

// A stop during the backoff after a failed state read ends the backoff, whichever
// way the stop arrives.
func TestDatabaseService_Stop_EndsStateReadBackoff(t *testing.T) {
	tests := []struct {
		name string
		stop func(t *testing.T, env *serviceStopEnv, cancelRun context.CancelFunc)
	}{
		{"stop requested", func(t *testing.T, env *serviceStopEnv, _ context.CancelFunc) {
			t.Helper()
			require.NoError(t, env.worker.Stop(t.Context()))
		}},
		{"run context cancelled", func(_ *testing.T, _ *serviceStopEnv, cancelRun context.CancelFunc) {
			cancelRun()
			synctest.Wait()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				env := newServiceStopEnv(t)
				migrator := env.svc.v2Manager.DB().Migrator()
				require.NoError(t, migrator.RenameTable("migration_states", "migration_states_hidden"))
				cancelRun := env.start(t)
				require.True(t, env.worker.IsRunning(), "the worker must be in its backoff")

				started := time.Now()
				tt.stop(t, env, cancelRun)

				assert.Zero(t, time.Since(started))
				assert.False(t, env.worker.IsRunning())
			})
		})
	}
}

func TestDatabaseService_Stop_WorkerOutlivesWait(t *testing.T) {
	const slowRead = 4 * time.Second

	tests := []struct {
		name  string
		setup func(*testing.T, *serviceStopEnv)
		check func(*testing.T, *sentry.MockTransport, *serviceStopEnv)
	}{
		{
			name: "inside the final drain",
			setup: func(t *testing.T, env *serviceStopEnv) {
				t.Helper()
				env.legacy.delays[locksSite.name] = slowRead
				env.seedDetections(t, 1)
				require.NoError(t, env.store.DB.Create(&datastore.NoteLock{ID: 1, NoteID: 1, LockedAt: time.Unix(1, 0)}).Error)
				env.toCompleted(t)
			},
			check: func(t *testing.T, tr *sentry.MockTransport, env *serviceStopEnv) {
				t.Helper()
				assert.Empty(t, tr.Events(), "an interrupted drain sends nothing")
				got := env.reopened(t, locksSite.table)
				assert.Equal(t, entities.MigrationStatusCompleted, got.state.State)
				assert.Empty(t, got.state.ErrorMessage)
				assert.Zero(t, got.rows)
				assert.Zero(t, got.dirty)
				assert.Zero(t, got.cursors)
				assert.Equal(t, uint(1), got.state.LastMigratedID)
			},
		},
		{
			name: "inside a detection",
			setup: func(t *testing.T, env *serviceStopEnv) {
				t.Helper()
				env.seedNotes(t, 1)
				env.toCompleted(t)
				env.slowLookups(t, "detections", slowRead)
			},
			check: func(t *testing.T, tr *sentry.MockTransport, env *serviceStopEnv) {
				t.Helper()
				assert.Empty(t, tr.Events())
				assert.NotContains(t, env.logs.String(), "related data tail sync failed", "the related phase must not be entered")
				got := env.reopened(t, "detections")
				assert.Zero(t, got.rows)
				assert.Zero(t, got.dirty)
				assert.Zero(t, got.state.LastMigratedID)
			},
		},
		{
			name: "inside the watermark write",
			setup: func(t *testing.T, env *serviceStopEnv) {
				t.Helper()
				env.seedNotes(t, 1)
				env.toCompleted(t)
				env.slowLookups(t, "detections", pastShutdownWait)
				// Before the transaction, so the delay holds no connection.
				require.NoError(t, env.svc.v2Manager.DB().Callback().Update().Before("gorm:begin_transaction").Register("test:slow_watermark", func(db *gorm.DB) {
					if db.Statement.Table == "migration_states" && time.Now().After(env.legacy.deadline) {
						time.Sleep(slowRead)
					}
				}))
			},
			check: func(t *testing.T, tr *sentry.MockTransport, env *serviceStopEnv) {
				t.Helper()
				assert.Empty(t, tr.Events())
				got := env.reopened(t, "detections")
				assert.Equal(t, int64(1), got.rows)
				assert.Zero(t, got.state.LastMigratedID, "the watermark did not move")
				assert.Equal(t, int64(1), got.dirty, "the row is marked before the watermark moves")
			},
		},
		{
			name: "inside the auxiliary copy",
			setup: func(_ *testing.T, env *serviceStopEnv) {
				env.legacy.delays[imageCacheRead] = slowRead
			},
			check: func(t *testing.T, tr *sentry.MockTransport, env *serviceStopEnv) {
				t.Helper()
				for _, event := range tr.Events() {
					assert.NotEqual(t, sentry.LevelFatal, event.Level, event.Message)
				}
				assert.Equal(t, entities.MigrationStatusMigrating, env.reopened(t, "image_caches").state.State)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := bindRecordingTransport(t)
			synctest.Test(t, func(t *testing.T) {
				env := newServiceStopEnv(t)
				tt.setup(t, env)
				env.start(t)

				started := time.Now()
				env.stopService(t)

				assert.LessOrEqual(t, time.Since(started), stopTestBudget)
				assert.True(t, env.worker.IsRunning(), "the slow read must outlive Stop")
				assert.NotNil(t, env.store.DB, "the legacy store stays open under a live worker")

				time.Sleep(stopTestSettle)
				synctest.Wait()
				assert.False(t, env.worker.IsRunning())
				tt.check(t, tr, env)

				env.stopService(t)
				assert.Nil(t, env.store.DB, "a second Stop closes the store once the worker has exited")
			})
		})
	}
}
