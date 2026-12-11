package v2only

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	speciestracker "github.com/tphakala/birdnet-go/internal/analysis/species"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	v2 "github.com/tphakala/birdnet-go/internal/datastore/v2"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/repository"
	"github.com/tphakala/birdnet-go/internal/detection"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/speciesindex"
	"gorm.io/gorm"
)

// buildTestConfig constructs the shared repositories and Config for in-memory test datastores.
func buildTestConfig(t *testing.T, labels []string) (cfg *Config, cleanup func()) {
	t.Helper()

	// Create temp directory for test (auto-cleaned by testing framework)
	tempDir := t.TempDir()

	// Create a test logger
	testLogger := logger.NewConsoleLogger("v2only_test", logger.LogLevelDebug)

	// Create SQLite manager
	manager, err := v2.NewSQLiteManager(v2.Config{
		ConfiguredPath: filepath.Join(tempDir, "birdnet.db"),
		Debug:          false,
		Logger:         testLogger,
	})
	require.NoError(t, err)

	err = manager.Initialize()
	require.NoError(t, err)

	// useV2Prefix=false, isMySQL=false for the SQLite test path.
	cfg = buildConfigForManager(t, manager, testLogger, false, labels)

	// tempDir is auto-cleaned by t.TempDir(); no additional cleanup needed
	return cfg, func() {}
}

// buildConfigForManager wires the repositories, seeds the required lookup-table
// entries, and assembles a *Config for an already-initialized v2 manager. The
// isMySQL flag is threaded into every repository constructor so the same wiring
// drives both the SQLite (in-memory) and MySQL (testcontainer) test paths.
func buildConfigForManager(t *testing.T, manager v2.Manager, testLogger logger.Logger, isMySQL bool, labels []string) *Config {
	t.Helper()

	db := manager.DB()

	// A prefixed manager (a MySQL install migrated from legacy) needs prefixed
	// repositories, or they would address tables that do not exist.
	useV2Prefix := manager.TablePrefix() != ""

	// Create lookup table entries for tests
	// The LabelType and TaxonomicClass tables should be created by Initialize()
	labelTypeRepo := repository.NewLabelTypeRepository(db, nil, useV2Prefix)
	taxClassRepo := repository.NewTaxonomicClassRepository(db, nil, useV2Prefix)
	modelRepo := repository.NewModelRepository(db, nil, useV2Prefix, isMySQL)

	ctx := t.Context()

	// Create required label types
	speciesLabelType, err := labelTypeRepo.GetOrCreate(ctx, "species")
	require.NoError(t, err, "Failed to create species label type")

	// Create required taxonomic classes
	avesClass, err := taxClassRepo.GetOrCreate(ctx, "Aves")
	require.NoError(t, err, "Failed to create Aves taxonomic class")

	// Get the default model (seeded by Initialize)
	defaultModel, err := modelRepo.GetByNameVersionVariant(ctx, "BirdNET", "2.4", "default")
	require.NoError(t, err, "Failed to get default model")

	avesClassID := avesClass.ID

	// Create repositories. useV2Prefix follows the manager's table prefix;
	// isMySQL selects the dialect-specific SQL the repositories generate.
	detectionRepo := repository.NewDetectionRepository(db, nil, useV2Prefix, isMySQL)
	labelRepo := repository.NewLabelRepository(db, nil, useV2Prefix, isMySQL)
	sourceRepo := repository.NewAudioSourceRepository(db, nil, useV2Prefix, isMySQL)
	weatherRepo := repository.NewWeatherRepository(db, nil, useV2Prefix, isMySQL)
	imageCacheRepo := repository.NewImageCacheRepository(db, nil, labelRepo, useV2Prefix, isMySQL)
	thresholdRepo := repository.NewDynamicThresholdRepository(db, nil, useV2Prefix, isMySQL)
	notificationRepo := repository.NewNotificationHistoryRepository(db, nil, labelRepo, useV2Prefix, isMySQL)

	return &Config{
		Manager:            manager,
		Detection:          detectionRepo,
		Label:              labelRepo,
		Model:              modelRepo,
		Source:             sourceRepo,
		Weather:            weatherRepo,
		ImageCache:         imageCacheRepo,
		Threshold:          thresholdRepo,
		Notification:       notificationRepo,
		Logger:             testLogger,
		Timezone:           time.UTC,
		DefaultModelID:     defaultModel.ID,
		SpeciesLabelTypeID: speciesLabelType.ID,
		AvesClassID:        &avesClassID,
		Labels:             labels,
	}
}

// setupTestDatastore creates a V2OnlyDatastore with an in-memory SQLite database for testing.
func setupTestDatastore(t *testing.T) (ds *Datastore, cleanup func()) {
	t.Helper()
	cfg, cfgCleanup := buildTestConfig(t, nil)
	ds, err := New(cfg)
	require.NoError(t, err)
	return ds, func() { assert.NoError(t, ds.Close()); cfgCleanup() } // nolint:testifylint // assert not require: cfgCleanup must still run if Close errors; require would Goexit and skip it
}

// setupTestDatastoreWithLabels creates a V2OnlyDatastore with species label mappings for testing.
// Labels provide the species map (common name → scientific name) and
// common name map (scientific name → common name) used by dynamic threshold methods.
func setupTestDatastoreWithLabels(t *testing.T, labels []string) (ds *Datastore, cleanup func()) {
	t.Helper()
	cfg, cfgCleanup := buildTestConfig(t, labels)
	ds, err := New(cfg)
	require.NoError(t, err)
	return ds, func() { assert.NoError(t, ds.Close()); cfgCleanup() } // nolint:testifylint // assert not require: cfgCleanup must still run if Close errors; require would Goexit and skip it
}

// seedDetection creates (or reuses) a label for sciName and inserts one detection
// at the given instant. The label scientific_name is stored verbatim so callers
// can exercise both bare names and legacy "Scientific_Common" concatenated labels.
// Shared by the SQLite and MySQL (integration) datastore tests.
func seedDetection(t *testing.T, ds *Datastore, sciName string, at time.Time) *entities.Detection {
	t.Helper()
	ctx := t.Context()
	label, err := ds.label.GetOrCreate(ctx, sciName, ds.defaultModelID, ds.speciesLabelTypeID, ds.avesClassID)
	require.NoError(t, err, "failed to create label %q", sciName)
	det := &entities.Detection{
		ModelID:    ds.defaultModelID,
		LabelID:    label.ID,
		DetectedAt: at.Unix(),
		Confidence: 0.9,
	}
	require.NoError(t, ds.detection.Save(ctx, det), "failed to save detection for %q", sciName)
	return det
}

// TestV2OnlyDatastore_GetSpeciesLastDetectionDateBefore exercises the LIKE ... ESCAPE
// query on SQLite. It is portable regression coverage for the escaping logic: the
// MySQL-specific syntax failure is reproduced in the //go:build integration test,
// while these cases pin the matching semantics (exact match, the latest date before
// the cutoff, the legacy concatenated-label prefix match, and that %/_ in the queried
// name are treated as literals rather than LIKE wildcards).
func TestV2OnlyDatastore_GetSpeciesLastDetectionDateBefore(t *testing.T) {
	t.Parallel()

	ds, cleanup := setupTestDatastore(t)
	defer cleanup()
	ds.timezone = time.UTC
	ctx := t.Context()

	const cutoff = "2024-06-15"
	day := func(d int) time.Time { return time.Date(2024, 6, d, 12, 0, 0, 0, time.UTC) }

	t.Run("returns the latest detection date before the cutoff", func(t *testing.T) {
		seedDetection(t, ds, "Turdus merula", day(10))
		seedDetection(t, ds, "Turdus merula", day(13))
		seedDetection(t, ds, "Turdus merula", day(20)) // on/after cutoff: excluded

		got, err := ds.GetSpeciesLastDetectionDateBefore(ctx, "Turdus merula", cutoff)
		require.NoError(t, err)
		assert.Equal(t, "2024-06-13", got)
	})

	t.Run("returns empty when the only detection is on or after the cutoff", func(t *testing.T) {
		seedDetection(t, ds, "Erithacus rubecula", day(20))

		got, err := ds.GetSpeciesLastDetectionDateBefore(ctx, "Erithacus rubecula", cutoff)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("matches a legacy concatenated label via the LIKE prefix", func(t *testing.T) {
		seedDetection(t, ds, "Strix aluco_lehtopöllö", day(11))

		got, err := ds.GetSpeciesLastDetectionDateBefore(ctx, "Strix aluco", cutoff)
		require.NoError(t, err)
		assert.Equal(t, "2024-06-11", got)
	})

	t.Run("treats percent in the queried name as a literal, not a wildcard", func(t *testing.T) {
		seedDetection(t, ds, "Ab%cd_Name", day(11))
		seedDetection(t, ds, "AbZZcd_Name", day(13)) // decoy: matched only if % is a wildcard

		got, err := ds.GetSpeciesLastDetectionDateBefore(ctx, "Ab%cd", cutoff)
		require.NoError(t, err)
		assert.Equal(t, "2024-06-11", got)
	})

	t.Run("treats underscore in the queried name as a literal, not a wildcard", func(t *testing.T) {
		seedDetection(t, ds, "Ax_cy_Name", day(11))
		seedDetection(t, ds, "AxXcy_Name", day(13)) // decoy: matched only if _ is a wildcard

		got, err := ds.GetSpeciesLastDetectionDateBefore(ctx, "Ax_cy", cutoff)
		require.NoError(t, err)
		assert.Equal(t, "2024-06-11", got)
	})

	t.Run("excludes a detection at exactly the cutoff instant", func(t *testing.T) {
		// before.Unix() is midnight at the start of the cutoff date in ds.timezone,
		// and the filter is a strict less-than, so a detection at exactly that
		// instant must be excluded.
		seedDetection(t, ds, "Cyanistes caeruleus", time.Date(2024, 6, 15, 0, 0, 0, 0, time.UTC))

		got, err := ds.GetSpeciesLastDetectionDateBefore(ctx, "Cyanistes caeruleus", cutoff)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("excludes detections reviewed as false positive", func(t *testing.T) {
		det := seedDetection(t, ds, "Fringilla coelebs", day(10))
		require.NoError(t, ds.manager.DB().Create(&entities.DetectionReview{
			DetectionID: det.ID,
			Verified:    entities.VerificationFalsePositive,
		}).Error)

		got, err := ds.GetSpeciesLastDetectionDateBefore(ctx, "Fringilla coelebs", cutoff)
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("sound class name does not prefix-match a longer class", func(t *testing.T) {
		seedDetection(t, ds, "Car", day(9))
		seedDetection(t, ds, "Car_passing_by", day(12))

		got, err := ds.GetSpeciesLastDetectionDateBefore(ctx, "Car", cutoff)
		require.NoError(t, err)
		assert.Equal(t, "2024-06-09", got)

		got, err = ds.GetSpeciesLastDetectionDateBefore(ctx, "Car_passing_by", cutoff)
		require.NoError(t, err)
		assert.Equal(t, "2024-06-12", got)
	})

	t.Run("single-token class without a longer sibling keeps the legacy prefix match", func(t *testing.T) {
		seedDetection(t, ds, "Dog_Dog", day(8))

		got, err := ds.GetSpeciesLastDetectionDateBefore(ctx, "Dog", cutoff)
		require.NoError(t, err)
		assert.Equal(t, "2024-06-08", got)
	})

	t.Run("returns empty for an unknown species", func(t *testing.T) {
		got, err := ds.GetSpeciesLastDetectionDateBefore(ctx, "Nonexistent species", cutoff)
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

// TestV2OnlyDatastore_GetSpeciesFirstAndLastDetectionTimeBefore pins the
// first/last previous-detection query used by the MQTT payload: the strict
// before bound (the current detection is excluded), the legacy
// concatenated-label match, false-positive exclusion, and the nil semantics
// for a species with no prior detections.
func TestV2OnlyDatastore_GetSpeciesFirstAndLastDetectionTimeBefore(t *testing.T) {
	t.Parallel()

	ds, cleanup := setupTestDatastore(t)
	defer cleanup()
	ds.timezone = time.UTC
	ctx := t.Context()

	before := time.Date(2024, 6, 15, 12, 0, 0, 0, time.UTC)
	day := func(d int, h int) time.Time { return time.Date(2024, 6, d, h, 30, 0, 0, time.UTC) }

	t.Run("returns earliest and most-recent prior detections", func(t *testing.T) {
		seedDetection(t, ds, "Turdus merula", day(10, 8))
		seedDetection(t, ds, "Turdus merula", day(13, 18))
		seedDetection(t, ds, "Turdus merula", day(20, 9)) // on/after before: excluded

		first, last, err := ds.GetSpeciesFirstAndLastDetectionTimeBefore(ctx, "Turdus merula", before)
		require.NoError(t, err)
		require.NotNil(t, first)
		require.NotNil(t, last)
		assert.Equal(t, day(10, 8), *first)
		assert.Equal(t, day(13, 18), *last)
	})

	t.Run("first and last are equal with a single prior detection", func(t *testing.T) {
		seedDetection(t, ds, "Erithacus rubecula", day(11, 6))

		first, last, err := ds.GetSpeciesFirstAndLastDetectionTimeBefore(ctx, "Erithacus rubecula", before)
		require.NoError(t, err)
		require.NotNil(t, first)
		require.NotNil(t, last)
		assert.Equal(t, *first, *last)
		assert.Equal(t, day(11, 6), *first)
	})

	t.Run("returns nils when the only detection is on or after the bound", func(t *testing.T) {
		seedDetection(t, ds, "Strix aluco", day(20, 9))

		first, last, err := ds.GetSpeciesFirstAndLastDetectionTimeBefore(ctx, "Strix aluco", before)
		require.NoError(t, err)
		assert.Nil(t, first)
		assert.Nil(t, last)
	})

	t.Run("excludes a detection at exactly the bound instant", func(t *testing.T) {
		seedDetection(t, ds, "Cyanistes caeruleus", before)

		first, last, err := ds.GetSpeciesFirstAndLastDetectionTimeBefore(ctx, "Cyanistes caeruleus", before)
		require.NoError(t, err)
		assert.Nil(t, first)
		assert.Nil(t, last)
	})

	t.Run("matches a legacy concatenated label via the LIKE prefix", func(t *testing.T) {
		seedDetection(t, ds, "Passer domesticus_tikataikka", day(11, 7))

		first, last, err := ds.GetSpeciesFirstAndLastDetectionTimeBefore(ctx, "Passer domesticus", before)
		require.NoError(t, err)
		require.NotNil(t, first)
		require.NotNil(t, last)
		assert.Equal(t, day(11, 7), *first)
		assert.Equal(t, day(11, 7), *last)
	})

	t.Run("excludes detections reviewed as false positive", func(t *testing.T) {
		det := seedDetection(t, ds, "Fringilla coelebs", day(10, 8))
		require.NoError(t, ds.manager.DB().Create(&entities.DetectionReview{
			DetectionID: det.ID,
			Verified:    entities.VerificationFalsePositive,
		}).Error)

		first, last, err := ds.GetSpeciesFirstAndLastDetectionTimeBefore(ctx, "Fringilla coelebs", before)
		require.NoError(t, err)
		assert.Nil(t, first)
		assert.Nil(t, last)
	})

	t.Run("each bound skips false positives but keeps reviewed-correct detections", func(t *testing.T) {
		// Both ends of the range are false positives, so each bound must skip
		// its own end. The newest genuine detection carries a "correct" review,
		// which must not be excluded along with the false positives.
		review := func(ts time.Time, status entities.VerificationStatus) {
			t.Helper()
			det := seedDetection(t, ds, "Sylvia atricapilla", ts)
			require.NoError(t, ds.manager.DB().Create(&entities.DetectionReview{
				DetectionID: det.ID,
				Verified:    status,
			}).Error)
		}
		review(day(9, 8), entities.VerificationFalsePositive)
		seedDetection(t, ds, "Sylvia atricapilla", day(10, 8))
		seedDetection(t, ds, "Sylvia atricapilla", day(12, 8))
		review(day(13, 8), entities.VerificationCorrect)
		review(day(14, 8), entities.VerificationFalsePositive)

		first, last, err := ds.GetSpeciesFirstAndLastDetectionTimeBefore(ctx, "Sylvia atricapilla", before)
		require.NoError(t, err)
		require.NotNil(t, first)
		require.NotNil(t, last)
		assert.Equal(t, day(10, 8), *first)
		assert.Equal(t, day(13, 8), *last)
	})

	t.Run("sound class name does not prefix-match a longer class", func(t *testing.T) {
		seedDetection(t, ds, "Car", day(9, 7))
		seedDetection(t, ds, "Car_passing_by", day(12, 7))

		first, last, err := ds.GetSpeciesFirstAndLastDetectionTimeBefore(ctx, "Car", before)
		require.NoError(t, err)
		require.NotNil(t, first)
		require.NotNil(t, last)
		assert.Equal(t, day(9, 7), *first)
		assert.Equal(t, day(9, 7), *last)

		first, last, err = ds.GetSpeciesFirstAndLastDetectionTimeBefore(ctx, "Car_passing_by", before)
		require.NoError(t, err)
		require.NotNil(t, first)
		require.NotNil(t, last)
		assert.Equal(t, day(12, 7), *first)
		assert.Equal(t, day(12, 7), *last)
	})

	t.Run("single-token class without a longer sibling keeps the legacy prefix match", func(t *testing.T) {
		seedDetection(t, ds, "Dog_Dog", day(8, 7))

		first, last, err := ds.GetSpeciesFirstAndLastDetectionTimeBefore(ctx, "Dog", before)
		require.NoError(t, err)
		require.NotNil(t, first)
		require.NotNil(t, last)
		assert.Equal(t, day(8, 7), *first)
	})

	t.Run("returns nils for an unknown species", func(t *testing.T) {
		first, last, err := ds.GetSpeciesFirstAndLastDetectionTimeBefore(ctx, "Nonexistent species", before)
		require.NoError(t, err)
		assert.Nil(t, first)
		assert.Nil(t, last)
	})
}

type nilInjectingLabelRepository struct {
	repository.LabelRepository
}

func (r nilInjectingLabelRepository) GetByIDs(ctx context.Context, ids []uint) (map[uint]*entities.Label, error) {
	labels, err := r.LabelRepository.GetByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	labels[0] = nil
	return labels, nil
}

func TestV2OnlyDatastore_Open(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Open should be a no-op
	err := ds.Open()
	assert.NoError(t, err)
}

func TestV2OnlyDatastore_Close(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Close should not error
	err := ds.Close()
	assert.NoError(t, err)
}

func TestV2OnlyDatastore_SaveAndGet(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Save a note
	note := &datastore.Note{
		Date:           "2024-01-15",
		Time:           "12:30:00",
		ScientificName: "Passer domesticus",
		CommonName:     "House Sparrow",
		Confidence:     0.85,
		Latitude:       51.5074,
		Longitude:      -0.1278,
		ClipName:       "/clips/test.wav",
	}

	results := []datastore.Results{
		{Species: "Passer domesticus", Confidence: 0.85},
		{Species: "Passer montanus", Confidence: 0.10},
	}

	err := ds.Save(note, results)
	require.NoError(t, err)

	// Get the note back
	// Note: After save, we need to get all notes to find the ID
	notes, err := ds.GetAllNotes()
	require.NoError(t, err)
	require.Len(t, notes, 1)

	// Verify the note data
	assert.Equal(t, "2024-01-15", notes[0].Date)
	assert.Equal(t, "12:30:00", notes[0].Time)
	assert.Equal(t, "Passer domesticus", notes[0].ScientificName)
	assert.InDelta(t, 0.85, notes[0].Confidence, 0.001)
}

// TestSaveDetection_RollbackBeforeCommitIsRetrySafe pins that a transaction whose
// context ends after the inserts but before COMMIT is marked retry safe:
// database/sql refuses to send COMMIT and rolls the transaction back, so nothing
// was stored and a repeat cannot create a second row.
func TestSaveDetection_RollbackBeforeCommitIsRetrySafe(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	detectionsTable := ds.detectionsTableName()
	// Cancel once the detection insert has run inside the transaction; the
	// reference data creates before the transaction must not trigger it.
	require.NoError(t, ds.manager.DB().Callback().Create().After("gorm:create").
		Register("test:cancel_before_commit", func(tx *gorm.DB) {
			if tx.Statement.Table == detectionsTable && tx.Error == nil {
				cancel()
			}
		}))

	note := &datastore.Note{
		Date:           "2024-01-15",
		Time:           "12:30:00",
		ScientificName: "Passer domesticus",
		CommonName:     "House Sparrow",
		Confidence:     0.85,
		ClipName:       "rolled_back.wav",
	}
	_, err := ds.saveDetection(ctx, writeFromNote(note, nil, time.UTC))
	require.Error(t, err)
	require.ErrorIs(t, err, datastore.ErrDetectionSaveRetrySafe, "COMMIT was never sent")
	assert.True(t, errors.Is(err, sql.ErrTxDone) || errors.Is(err, context.Canceled),
		"the error came from Tx.Commit: %v", err)
	assert.NotContains(t, err.Error(), "failed to save detection", "the body completed")

	var rows int64
	require.NoError(t, ds.manager.DB().WithContext(t.Context()).Table(detectionsTable).Count(&rows).Error)
	assert.Zero(t, rows, "the transaction was rolled back")
}

// TestRolledBackBeforeCommit pins each half of the check on its own: which error
// Tx.Commit returns after the context ends depends on scheduling, so the save
// test above cannot tell the two apart. A COMMIT error that is not the context's
// own error must stay unmarked even when the context has ended.
func TestRolledBackBeforeCommit(t *testing.T) {
	live := t.Context()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, cancelExpired := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancelExpired()

	tests := []struct {
		name  string
		txCtx context.Context
		err   error
		want  bool
	}{
		{"tx done with live context", live, sql.ErrTxDone, true},
		{"wrapped tx done", live, fmt.Errorf("commit: %w", sql.ErrTxDone), true},
		{"cancelled context error", cancelled, context.Canceled, true},
		{"expired deadline error", expired, context.DeadlineExceeded, true},
		{"context error with live context", live, context.Canceled, false},
		{"driver error after context ended", cancelled, driver.ErrBadConn, false},
		{"other context error than the one that ended it", cancelled, context.DeadlineExceeded, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, rolledBackBeforeCommit(tt.txCtx, tt.err))
		})
	}
}

func TestV2OnlyDatastore_GetAllDetectedSpeciesReturnsOnlyDetectionLabels(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	note := &datastore.Note{
		Date:           "2024-01-15",
		Time:           "12:30:00",
		ScientificName: "Passer domesticus",
		Confidence:     0.85,
	}
	results := []datastore.Results{
		{Species: "Passer domesticus", Confidence: 0.85},
		{Species: "Passer montanus", Confidence: 0.10},
	}
	require.NoError(t, ds.Save(note, results))

	ctx := t.Context()
	_, err := ds.label.GetOrCreate(ctx, "Crack", ds.defaultModelID, ds.speciesLabelTypeID, ds.avesClassID)
	require.NoError(t, err)
	_, err = ds.label.GetOrCreate(ctx, "Dishes", ds.defaultModelID, ds.speciesLabelTypeID, ds.avesClassID)
	require.NoError(t, err)

	otherModel, err := ds.model.GetOrCreate(ctx, "Perch", "1.0", "default", entities.ModelTypeBird, nil)
	require.NoError(t, err)
	duplicateLabel, err := ds.label.GetOrCreate(ctx, "Passer domesticus", otherModel.ID, ds.speciesLabelTypeID, ds.avesClassID)
	require.NoError(t, err)
	require.NoError(t, ds.detection.Save(ctx, &entities.Detection{
		ModelID:    otherModel.ID,
		LabelID:    duplicateLabel.ID,
		DetectedAt: time.Now().Unix(),
		Confidence: 0.91,
	}))

	ds.label = nilInjectingLabelRepository{LabelRepository: ds.label}

	species, err := ds.GetAllDetectedSpecies()
	require.NoError(t, err)

	names := make([]string, 0, len(species))
	for _, note := range species {
		names = append(names, note.ScientificName)
	}

	assert.ElementsMatch(t, []string{"Passer domesticus"}, names)
	assert.NotContains(t, names, "Passer montanus", "prediction-only labels must not be warmed as detected species")
	assert.NotContains(t, names, "Crack", "orphan species labels must not be warmed as detected species")
	assert.NotContains(t, names, "Dishes", "orphan species labels must not be warmed as detected species")
}

func TestV2OnlyDatastore_Delete(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Save a note
	note := &datastore.Note{
		Date:           "2024-01-15",
		Time:           "12:30:00",
		ScientificName: "Passer domesticus",
		Confidence:     0.85,
	}
	err := ds.Save(note, nil)
	require.NoError(t, err)

	// Get all notes to find the ID
	notes, err := ds.GetAllNotes()
	require.NoError(t, err)
	require.Len(t, notes, 1)

	// Delete the note
	err = ds.Delete("1")
	require.NoError(t, err)

	// Verify it's deleted
	notes, err = ds.GetAllNotes()
	require.NoError(t, err)
	assert.Empty(t, notes)
}

func TestV2OnlyDatastore_DynamicThreshold(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	threshold := &datastore.DynamicThreshold{
		SpeciesName:    "great tit",
		ScientificName: "Parus major",
		Level:          1,
		CurrentValue:   0.7,
		BaseThreshold:  0.6,
		HighConfCount:  5,
		ValidHours:     24,
		ExpiresAt:      time.Now().Add(24 * time.Hour),
		LastTriggered:  time.Now(),
		FirstCreated:   time.Now(),
		UpdatedAt:      time.Now(),
		TriggerCount:   10,
	}

	// Save threshold
	err := ds.SaveDynamicThreshold(threshold)
	require.NoError(t, err)

	// Get threshold by common name
	retrieved, err := ds.GetDynamicThreshold("great tit")
	require.NoError(t, err)
	assert.Equal(t, "great tit", retrieved.SpeciesName)
	assert.Equal(t, "Parus major", retrieved.ScientificName)
	assert.Equal(t, 1, retrieved.Level)
	assert.InDelta(t, 0.7, retrieved.CurrentValue, 0.001)

	// Get all thresholds
	all, err := ds.GetAllDynamicThresholds()
	require.NoError(t, err)
	assert.Len(t, all, 1)
	assert.Equal(t, "great tit", all[0].SpeciesName)
	assert.Equal(t, "Parus major", all[0].ScientificName)

	// Delete threshold by common name
	err = ds.DeleteDynamicThreshold("great tit")
	require.NoError(t, err)

	// Verify deletion
	all, err = ds.GetAllDynamicThresholds()
	require.NoError(t, err)
	assert.Empty(t, all)
}

// TestV2OnlyDatastore_DynamicThreshold_CommonNameDisplay verifies that
// SpeciesName round-trips as the stored lowercase common name and
// ScientificName round-trips as stored metadata.
func TestV2OnlyDatastore_DynamicThreshold_CommonNameDisplay(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	threshold := &datastore.DynamicThreshold{
		SpeciesName:    "great tit",
		ScientificName: "Parus major",
		Level:          2,
		CurrentValue:   0.5,
		BaseThreshold:  0.8,
		HighConfCount:  3,
		ValidHours:     12,
		ExpiresAt:      time.Now().Add(12 * time.Hour),
		LastTriggered:  time.Now(),
		FirstCreated:   time.Now(),
		UpdatedAt:      time.Now(),
		TriggerCount:   5,
	}
	err := ds.SaveDynamicThreshold(threshold)
	require.NoError(t, err)

	// GetDynamicThreshold should return lowercase common name and stored scientific name
	retrieved, err := ds.GetDynamicThreshold("great tit")
	require.NoError(t, err)
	assert.Equal(t, "great tit", retrieved.SpeciesName)
	assert.Equal(t, "Parus major", retrieved.ScientificName)

	// GetAllDynamicThresholds should also return lowercase common name and stored scientific name
	all, err := ds.GetAllDynamicThresholds()
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "great tit", all[0].SpeciesName)
	assert.Equal(t, "Parus major", all[0].ScientificName)
}

// TestV2OnlyDatastore_DynamicThreshold_SpeciesNameRetrieval verifies that
// GetAllDynamicThresholds and GetDynamicThreshold return lowercase common names.
func TestV2OnlyDatastore_DynamicThreshold_SpeciesNameRetrieval(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	threshold := &datastore.DynamicThreshold{
		SpeciesName:    "great tit",
		ScientificName: "Parus major",
		Level:          2,
		CurrentValue:   0.5,
		BaseThreshold:  0.8,
		HighConfCount:  3,
		ValidHours:     12,
		ExpiresAt:      time.Now().Add(12 * time.Hour),
		LastTriggered:  time.Now(),
		FirstCreated:   time.Now(),
		UpdatedAt:      time.Now(),
		TriggerCount:   5,
	}
	err := ds.SaveDynamicThreshold(threshold)
	require.NoError(t, err)

	// GetAllDynamicThresholds must return lowercase common name
	all, err := ds.GetAllDynamicThresholds()
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "great tit", all[0].SpeciesName,
		"SpeciesName must be lowercase")
	assert.Equal(t, "Parus major", all[0].ScientificName)

	// GetDynamicThreshold (single lookup) must also return lowercase common name
	single, err := ds.GetDynamicThreshold("great tit")
	require.NoError(t, err)
	assert.Equal(t, "great tit", single.SpeciesName,
		"Single lookup SpeciesName must be lowercase")
	assert.Equal(t, "Parus major", single.ScientificName)
}

// TestV2OnlyDatastore_DynamicThreshold_DeleteByCommonName verifies that
// DeleteDynamicThreshold deletes by common name.
func TestV2OnlyDatastore_DynamicThreshold_DeleteByCommonName(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	threshold := &datastore.DynamicThreshold{
		SpeciesName:    "great tit",
		ScientificName: "Parus major",
		Level:          1,
		CurrentValue:   0.6,
		BaseThreshold:  0.8,
		ValidHours:     12,
		ExpiresAt:      time.Now().Add(12 * time.Hour),
		LastTriggered:  time.Now(),
		FirstCreated:   time.Now(),
		UpdatedAt:      time.Now(),
	}
	err := ds.SaveDynamicThreshold(threshold)
	require.NoError(t, err)

	// Verify it exists
	all, err := ds.GetAllDynamicThresholds()
	require.NoError(t, err)
	require.Len(t, all, 1)

	// Delete using common name
	err = ds.DeleteDynamicThreshold("great tit")
	require.NoError(t, err)

	// Verify deletion
	all, err = ds.GetAllDynamicThresholds()
	require.NoError(t, err)
	assert.Empty(t, all, "threshold should be deleted when using common name")
}

// TestV2OnlyDatastore_DeleteDynamicThreshold_NotFoundSemantics verifies the
// Interface contract: deleting a species with no stored threshold succeeds,
// while genuine database failures are still returned.
func TestV2OnlyDatastore_DeleteDynamicThreshold_NotFoundSemantics(t *testing.T) {
	t.Run("MissingRowReturnsNil", func(t *testing.T) {
		ds, cleanup := setupTestDatastore(t)
		defer cleanup()

		require.NoError(t, ds.DeleteDynamicThreshold("never saved"))
	})

	t.Run("GenuineDBErrorStillReturned", func(t *testing.T) {
		ds, cleanup := setupTestDatastore(t)
		defer cleanup()

		// Drop the table instead of closing the pool: a closed pool reads as a retryable
		// lock error (lockPattern at internal/datastore/errors_helper.go:51 matches
		// "database is closed") and burns the full retry backoff, as in
		// internal/datastore/v2/migration/worker_test.go:708-709.
		require.NoError(t, ds.manager.DB().Migrator().DropTable(&entities.DynamicThreshold{}))

		err := ds.DeleteDynamicThreshold("never saved")
		require.Error(t, err)
		assert.NotErrorIs(t, err, repository.ErrDynamicThresholdNotFound)
	})
}

// TestV2OnlyDatastore_DynamicThreshold_GetByCommonName verifies case-insensitive
// retrieval of dynamic thresholds.
func TestV2OnlyDatastore_DynamicThreshold_GetByCommonName(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	threshold := &datastore.DynamicThreshold{
		SpeciesName:    "great tit",
		ScientificName: "Parus major",
		Level:          1,
		CurrentValue:   0.6,
		BaseThreshold:  0.8,
		ValidHours:     12,
		ExpiresAt:      time.Now().Add(12 * time.Hour),
		LastTriggered:  time.Now(),
		FirstCreated:   time.Now(),
		UpdatedAt:      time.Now(),
	}
	err := ds.SaveDynamicThreshold(threshold)
	require.NoError(t, err)

	// Retrieve using mixed-case common name
	retrieved, err := ds.GetDynamicThreshold("Great Tit")
	require.NoError(t, err)
	assert.Equal(t, "great tit", retrieved.SpeciesName)
	assert.Equal(t, "Parus major", retrieved.ScientificName)
}

// TestV2OnlyDatastore_DynamicThreshold_FallbackWithoutMapping verifies that
// with no name maps configured, a stored empty ScientificName stays empty,
// while a stored non-empty ScientificName round-trips.
func TestV2OnlyDatastore_DynamicThreshold_FallbackWithoutMapping(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Case 1: Stored empty ScientificName stays empty
	emptySci := &datastore.DynamicThreshold{
		SpeciesName:    "great tit",
		ScientificName: "",
		Level:          1,
		CurrentValue:   0.7,
		BaseThreshold:  0.6,
		ValidHours:     24,
		ExpiresAt:      time.Now().Add(24 * time.Hour),
		LastTriggered:  time.Now(),
		FirstCreated:   time.Now(),
		UpdatedAt:      time.Now(),
	}
	err := ds.SaveDynamicThreshold(emptySci)
	require.NoError(t, err)

	retrievedEmpty, err := ds.GetDynamicThreshold("great tit")
	require.NoError(t, err)
	assert.Equal(t, "great tit", retrievedEmpty.SpeciesName)
	assert.Empty(t, retrievedEmpty.ScientificName, "stored empty scientific name should stay empty without name maps")

	// Case 2: Stored non-empty ScientificName round-trips
	withSci := &datastore.DynamicThreshold{
		SpeciesName:    "house sparrow",
		ScientificName: "Passer domesticus",
		Level:          1,
		CurrentValue:   0.7,
		BaseThreshold:  0.6,
		ValidHours:     24,
		ExpiresAt:      time.Now().Add(24 * time.Hour),
		LastTriggered:  time.Now(),
		FirstCreated:   time.Now(),
		UpdatedAt:      time.Now(),
	}
	err = ds.SaveDynamicThreshold(withSci)
	require.NoError(t, err)

	retrievedWith, err := ds.GetDynamicThreshold("house sparrow")
	require.NoError(t, err)
	assert.Equal(t, "house sparrow", retrievedWith.SpeciesName)
	assert.Equal(t, "Passer domesticus", retrievedWith.ScientificName)
}

// TestV2OnlyDatastore_DynamicThreshold_UpdateExpiryByCommonName verifies that
// UpdateDynamicThresholdExpiry works when called with a common name.
func TestV2OnlyDatastore_DynamicThreshold_UpdateExpiryByCommonName(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	threshold := &datastore.DynamicThreshold{
		SpeciesName:    "great tit",
		ScientificName: "Parus major",
		Level:          1,
		CurrentValue:   0.6,
		BaseThreshold:  0.8,
		ValidHours:     12,
		ExpiresAt:      time.Now().Add(12 * time.Hour),
		LastTriggered:  time.Now(),
		FirstCreated:   time.Now(),
		UpdatedAt:      time.Now(),
	}
	err := ds.SaveDynamicThreshold(threshold)
	require.NoError(t, err)

	// Update expiry using lowercase common name
	newExpiry := time.Now().Add(48 * time.Hour)
	err = ds.UpdateDynamicThresholdExpiry("great tit", newExpiry)
	require.NoError(t, err, "UpdateDynamicThresholdExpiry should work with common name")

	// Verify the expiry was updated
	retrieved, err := ds.GetDynamicThreshold("great tit")
	require.NoError(t, err)
	assert.WithinDuration(t, newExpiry, retrieved.ExpiresAt, time.Second, "expiry should be updated")
}

// TestV2OnlyDatastore_DynamicThreshold_DeleteEventsByCommonName verifies that
// DeleteThresholdEvents works when called with a common name.
func TestV2OnlyDatastore_DynamicThreshold_DeleteEventsByCommonName(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	event := &datastore.ThresholdEvent{
		SpeciesName:    "great tit",
		ScientificName: "Parus major",
		PreviousLevel:  0,
		NewLevel:       1,
		PreviousValue:  0.8,
		NewValue:       0.6,
		ChangeReason:   "high_confidence",
		Confidence:     0.95,
		CreatedAt:      time.Now(),
	}
	err := ds.SaveThresholdEvent(event)
	require.NoError(t, err)

	// Verify event exists
	events, err := ds.GetThresholdEvents("great tit", 10)
	require.NoError(t, err)
	require.NotEmpty(t, events, "event should exist before delete")

	// Delete events using lowercase common name
	err = ds.DeleteThresholdEvents("great tit")
	require.NoError(t, err, "DeleteThresholdEvents should work with common name")

	// Verify events are deleted
	events, err = ds.GetThresholdEvents("great tit", 10)
	require.NoError(t, err)
	assert.Empty(t, events, "events should be deleted when using common name")
}

// TestV2OnlyDatastore_DynamicThreshold_FirstCreatedPreservedOnUpsert verifies that
// first_created timestamp is preserved across upsert conflicts.
func TestV2OnlyDatastore_DynamicThreshold_FirstCreatedPreservedOnUpsert(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	t0 := time.Now().Add(-72 * time.Hour)
	t1 := time.Now().Add(-1 * time.Hour)

	err := ds.BatchSaveDynamicThresholds([]datastore.DynamicThreshold{
		{
			SpeciesName:    "great tit",
			ScientificName: "Parus major",
			Level:          1,
			CurrentValue:   0.7,
			BaseThreshold:  0.8,
			HighConfCount:  1,
			ValidHours:     24,
			ExpiresAt:      time.Now().Add(24 * time.Hour),
			FirstCreated:   t0,
			LastTriggered:  t1,
			TriggerCount:   1,
		},
	})
	require.NoError(t, err)

	t2 := time.Now()
	t3 := time.Now()

	err = ds.BatchSaveDynamicThresholds([]datastore.DynamicThreshold{
		{
			SpeciesName:    "great tit",
			ScientificName: "Parus major",
			Level:          2,
			CurrentValue:   0.7,
			BaseThreshold:  0.8,
			HighConfCount:  1,
			ValidHours:     24,
			ExpiresAt:      time.Now().Add(24 * time.Hour),
			FirstCreated:   t2,
			LastTriggered:  t3,
			TriggerCount:   1,
		},
	})
	require.NoError(t, err)

	retrieved, err := ds.GetDynamicThreshold("great tit")
	require.NoError(t, err)
	assert.WithinDuration(t, t0, retrieved.FirstCreated, time.Second, "first_created must be preserved across upsert")
	assert.Equal(t, 2, retrieved.Level)
	assert.WithinDuration(t, t3, retrieved.LastTriggered, time.Second, "last_triggered must be updated across upsert")
}

func TestV2OnlyDatastore_ImageCache(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	cache := &datastore.ImageCache{
		ProviderName:   "wikimedia",
		ScientificName: "Passer domesticus",
		SourceProvider: "wikimedia",
		URL:            "https://example.com/sparrow.jpg",
		LicenseName:    "CC BY-SA 4.0",
		LicenseURL:     "https://creativecommons.org/licenses/by-sa/4.0/",
		AuthorName:     "Test Author",
		AuthorURL:      "https://example.com/author",
		CachedAt:       time.Now(),
	}

	// Save cache
	err := ds.SaveImageCache(cache)
	require.NoError(t, err)

	// Get cache
	query := datastore.ImageCacheQuery{
		ProviderName:   "wikimedia",
		ScientificName: "Passer domesticus",
	}
	retrieved, err := ds.GetImageCache(query)
	require.NoError(t, err)
	assert.Equal(t, "Passer domesticus", retrieved.ScientificName)
	assert.Equal(t, "https://example.com/sparrow.jpg", retrieved.URL)

	// Get all caches
	all, err := ds.GetAllImageCaches("wikimedia")
	require.NoError(t, err)
	assert.Len(t, all, 1)
}

func TestV2OnlyDatastore_Weather(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Save daily events
	daily := &datastore.DailyEvents{
		Date:     "2024-01-15",
		Sunrise:  1705308000, // Unix timestamp
		Sunset:   1705340400,
		Country:  "UK",
		CityName: "London",
	}
	err := ds.SaveDailyEvents(daily)
	require.NoError(t, err)

	// Get daily events
	retrieved, err := ds.GetDailyEvents("2024-01-15")
	require.NoError(t, err)
	assert.Equal(t, "2024-01-15", retrieved.Date)
	assert.Equal(t, "London", retrieved.CityName)
}

func TestV2OnlyDatastore_NotificationHistory(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	history := &datastore.NotificationHistory{
		ScientificName:   "Passer domesticus",
		NotificationType: "new_species",
		LastSent:         time.Now(),
		ExpiresAt:        time.Now().Add(24 * time.Hour),
		CreatedAt:        time.Now(),
		UpdatedAt:        time.Now(),
	}

	// Save history
	err := ds.SaveNotificationHistory(t.Context(), history)
	require.NoError(t, err)

	// Get history
	retrieved, err := ds.GetNotificationHistory(t.Context(), "Passer domesticus", "new_species")
	require.NoError(t, err)
	assert.Equal(t, "Passer domesticus", retrieved.ScientificName)
	assert.Equal(t, "new_species", retrieved.NotificationType)

	// Get active history
	active, err := ds.GetActiveNotificationHistory(t.Context(), time.Now().Add(-1*time.Hour))
	require.NoError(t, err)
	assert.Len(t, active, 1)
}

func TestV2OnlyDatastore_ThresholdEvent(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	event := &datastore.ThresholdEvent{
		SpeciesName:   "house sparrow",
		PreviousLevel: 0,
		NewLevel:      1,
		PreviousValue: 0.6,
		NewValue:      0.7,
		ChangeReason:  "high_confidence",
		Confidence:    0.95,
		CreatedAt:     time.Now(),
	}

	// Save event
	err := ds.SaveThresholdEvent(event)
	require.NoError(t, err)

	// Get events
	events, err := ds.GetThresholdEvents("house sparrow", 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "house sparrow", events[0].SpeciesName)
	assert.Equal(t, "high_confidence", events[0].ChangeReason)

	// Get recent events
	recent, err := ds.GetRecentThresholdEvents(10)
	require.NoError(t, err)
	assert.Len(t, recent, 1)
}

// TestV2OnlyDatastore_ThresholdReads_ErrorTelemetry pins #1019 and #1068: the v2only
// threshold read methods must wrap genuine DB errors with datastore Component/Category
// telemetry, while a benign not-found (ErrDynamicThresholdNotFound) must be wrapped as a
// CategoryNotFound EnhancedError (never CategoryDatabase) so the API maps it to 404 and it
// never reaches Sentry as a database error, all while staying reachable via errors.Is.
func TestV2OnlyDatastore_ThresholdReads_ErrorTelemetry(t *testing.T) {
	t.Run("NotFoundWrappedAsNotFoundCategory", func(t *testing.T) {
		ds, cleanup := setupTestDatastoreWithLabels(t, []string{"Parus major_Great Tit"})
		defer cleanup()

		// Label exists but no threshold was saved, so the repository returns the
		// ErrDynamicThresholdNotFound sentinel. This is a benign not-found, not a DB fault.
		// It is wrapped as a CategoryNotFound EnhancedError so the API layer's
		// handleErrorWithNotFound maps it to HTTP 404 (#1068), while the sentinel stays
		// reachable via errors.Is (EnhancedError.Unwrap) and the CategoryNotFound
		// "dynamic threshold not found" message is suppressed from Sentry, so it is never
		// surfaced as a database error (#1019).
		_, err := ds.GetDynamicThreshold("Parus major")
		require.Error(t, err)
		require.ErrorIs(t, err, repository.ErrDynamicThresholdNotFound,
			"not-found sentinel must propagate so callers can distinguish a benign miss from a genuine DB fault")
		ee, ok := errors.AsType[*errors.EnhancedError](err)
		require.True(t, ok,
			"not-found must be a CategoryNotFound EnhancedError so the API maps it to 404")
		assert.Equal(t, string(errors.CategoryNotFound), ee.GetCategory(),
			"not-found must be CategoryNotFound, never CategoryDatabase (which would be Sentry noise)")
	})

	t.Run("GenuineDBErrorIsWrapped", func(t *testing.T) {
		ds, cleanup := setupTestDatastoreWithLabels(t, []string{"Parus major_Great Tit"})
		defer cleanup()

		// Close the underlying DB so every query on the read paths fails for real.
		require.NoError(t, ds.Close())

		assertDatastoreWrapped := func(t *testing.T, err error, op string) {
			t.Helper()
			require.Error(t, err, "%s should surface the DB error", op)
			ee, ok := errors.AsType[*errors.EnhancedError](err)
			require.True(t, ok, "%s error must be an EnhancedError", op)
			assert.Equal(t, "datastore", ee.GetComponent(), "%s must tag datastore component", op)
			assert.Equal(t, string(errors.CategoryDatabase), ee.GetCategory(), "%s must tag database category", op)
		}

		_, errGet := ds.GetDynamicThreshold("Parus major")
		assertDatastoreWrapped(t, errGet, "GetDynamicThreshold")

		_, errAll := ds.GetAllDynamicThresholds()
		assertDatastoreWrapped(t, errAll, "GetAllDynamicThresholds")

		_, errRecent := ds.GetRecentThresholdEvents(10)
		assertDatastoreWrapped(t, errRecent, "GetRecentThresholdEvents")

		_, _, _, _, errStats := ds.GetDynamicThresholdStats()
		assertDatastoreWrapped(t, errStats, "GetDynamicThresholdStats")
	})
}

// TestV2OnlyDatastore_ThresholdEvent_Retrieval verifies that GetThresholdEvents and
// GetRecentThresholdEvents return events for the species.
func TestV2OnlyDatastore_ThresholdEvent_Retrieval(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	event := &datastore.ThresholdEvent{
		SpeciesName:   "parus major",
		PreviousLevel: 0,
		NewLevel:      1,
		PreviousValue: 0.6,
		NewValue:      0.7,
		ChangeReason:  "high_confidence",
		Confidence:    0.95,
		CreatedAt:     time.Now(),
	}
	require.NoError(t, ds.SaveThresholdEvent(event))

	events, err := ds.GetThresholdEvents("parus major", 10)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "parus major", events[0].SpeciesName)

	recent, err := ds.GetRecentThresholdEvents(10)
	require.NoError(t, err)
	require.Len(t, recent, 1)
	assert.Equal(t, "parus major", recent[0].SpeciesName)
}

func TestV2OnlyDatastore_SearchNotes(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Save some notes
	for i := range 5 {
		note := &datastore.Note{
			Date:           "2024-01-15",
			Time:           "12:30:00",
			ScientificName: "Passer domesticus",
			Confidence:     0.8 + float64(i)*0.02,
		}
		err := ds.Save(note, nil)
		require.NoError(t, err)
	}

	// Search notes
	notes, total, err := ds.SearchNotes("Passer", true, 10, 0)
	require.NoError(t, err)
	// Search may not work perfectly without full-text search, but shouldn't error
	assert.NotNil(t, notes)
	assert.Equal(t, int64(len(notes)), total, "total should match returned rows for limit=10, offset=0")
}

// TestV2OnlyDatastore_SearchNotes_CommonName reproduces issue #3378: a French-locale instance
// must find detections by a partial of the displayed common name, not only by scientific name.
func TestV2OnlyDatastore_SearchNotes_CommonName(t *testing.T) {
	ds, cleanup := setupTestDatastoreWithLabels(t, []string{
		"Corvus corone_Corneille noire",
		"Erithacus rubecula_Rougegorge familier",
	})
	defer cleanup()

	require.NoError(t, ds.Save(&datastore.Note{
		Date:           "2026-06-04",
		Time:           "09:44:26",
		ScientificName: "Corvus corone",
		CommonName:     "Corneille noire",
		Confidence:     0.9,
	}, nil))

	t.Run("scientific name still matches", func(t *testing.T) {
		notes, total, err := ds.SearchNotes("Corvus", false, 10, 0)
		require.NoError(t, err)
		require.Equal(t, int64(1), total)
		require.Len(t, notes, 1)
		assert.Equal(t, "Corvus corone", notes[0].ScientificName)
	})

	t.Run("partial common name (active locale) matches", func(t *testing.T) {
		notes, total, err := ds.SearchNotes("Corneille", false, 10, 0)
		require.NoError(t, err)
		require.Equal(t, int64(1), total, "partial French common name should match (issue #3378)")
		require.Len(t, notes, 1)
		assert.Equal(t, "Corvus corone", notes[0].ScientificName)
	})

	t.Run("unrelated query returns nothing", func(t *testing.T) {
		notes, total, err := ds.SearchNotes("Pinson", false, 10, 0)
		require.NoError(t, err)
		assert.Equal(t, int64(0), total)
		assert.Empty(t, notes)
	})
}

// TestV2OnlyDatastore_SearchNotesAdvanced_CommonName ensures the advanced-search free-text query
// also resolves common names (active locale). See issue #3378.
func TestV2OnlyDatastore_SearchNotesAdvanced_CommonName(t *testing.T) {
	ds, cleanup := setupTestDatastoreWithLabels(t, []string{"Corvus corone_Corneille noire"})
	defer cleanup()

	require.NoError(t, ds.Save(&datastore.Note{
		Date:           "2026-06-04",
		Time:           "09:44:26",
		ScientificName: "Corvus corone",
		CommonName:     "Corneille noire",
		Confidence:     0.9,
	}, nil))

	notes, total, err := ds.SearchNotesAdvanced(&datastore.AdvancedSearchFilters{
		TextQuery: "Corneille",
		Limit:     10,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), total, "advanced search free-text should match common name (issue #3378)")
	require.Len(t, notes, 1)
	assert.Equal(t, "Corvus corone", notes[0].ScientificName)
}

func TestV2OnlyDatastore_GetLastDetections(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Save multiple notes
	for range 10 {
		note := &datastore.Note{
			Date:           "2024-01-15",
			Time:           "12:30:00",
			ScientificName: "Passer domesticus",
			Confidence:     0.8,
		}
		err := ds.Save(note, nil)
		require.NoError(t, err)
	}

	// Get last 5 detections
	notes, err := ds.GetLastDetections(5)
	require.NoError(t, err)
	assert.Len(t, notes, 5)
}

func TestV2OnlyDatastore_GetDatabaseStats(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Save a note
	note := &datastore.Note{
		Date:           "2024-01-15",
		Time:           "12:30:00",
		ScientificName: "Passer domesticus",
		Confidence:     0.85,
	}
	err := ds.Save(note, nil)
	require.NoError(t, err)

	// Get stats
	stats, err := ds.GetDatabaseStats(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "sqlite", stats.Type)
	assert.Equal(t, int64(1), stats.TotalDetections)
	assert.True(t, stats.Connected)
}

func TestV2OnlyDatastore_LockUnlock(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Save a note
	note := &datastore.Note{
		Date:           "2024-01-15",
		Time:           "12:30:00",
		ScientificName: "Passer domesticus",
		Confidence:     0.85,
	}
	err := ds.Save(note, nil)
	require.NoError(t, err)

	// Lock the note
	err = ds.LockNote("1")
	require.NoError(t, err)

	// Check if locked
	locked, err := ds.IsNoteLocked("1")
	require.NoError(t, err)
	assert.True(t, locked)

	// Unlock the note
	err = ds.UnlockNote("1")
	require.NoError(t, err)

	// Check if unlocked
	locked, err = ds.IsNoteLocked("1")
	require.NoError(t, err)
	assert.False(t, locked)
}

func TestV2OnlyDatastore_ReviewOperations(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Save a note
	note := &datastore.Note{
		Date:           "2024-01-15",
		Time:           "12:30:00",
		ScientificName: "Passer domesticus",
		Confidence:     0.85,
	}
	err := ds.Save(note, nil)
	require.NoError(t, err)

	// Save a review
	review := &datastore.NoteReview{
		NoteID:   1,
		Verified: "correct",
	}
	err = ds.SaveNoteReview(review)
	require.NoError(t, err)

	// Get review
	retrieved, err := ds.GetNoteReview("1")
	require.NoError(t, err)
	assert.Equal(t, "correct", retrieved.Verified)
}

func TestV2OnlyDatastore_CommentOperations(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Save a note
	note := &datastore.Note{
		Date:           "2024-01-15",
		Time:           "12:30:00",
		ScientificName: "Passer domesticus",
		Confidence:     0.85,
	}
	err := ds.Save(note, nil)
	require.NoError(t, err)

	// Save a comment
	comment := &datastore.NoteComment{
		NoteID:    1,
		Entry:     "This is a test comment",
		CreatedAt: time.Now(),
	}
	err = ds.SaveNoteComment(comment)
	require.NoError(t, err)

	// Get comments
	comments, err := ds.GetNoteComments("1")
	require.NoError(t, err)
	require.Len(t, comments, 1)
	assert.Equal(t, "This is a test comment", comments[0].Entry)
}

func TestV2OnlyDatastore_Optimize(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Optimize should not error for SQLite
	err := ds.Optimize(t.Context())
	assert.NoError(t, err)
}

// TestV2OnlyDatastore_ImplementsInterface ensures the Datastore implements the full interface.
func TestV2OnlyDatastore_ImplementsInterface(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// This compile-time check ensures V2OnlyDatastore implements datastore.Interface
	var _ datastore.Interface = ds
}

// === Data gap regression tests ===
// These tests verify bugs identified in the v2only datastore audit (2026-02-21).

// saveTestNote is a helper that saves a note and returns its ID.
func saveTestNote(t *testing.T, ds *Datastore, date, timeStr, species string, confidence float64) {
	t.Helper()
	note := &datastore.Note{
		Date:           date,
		Time:           timeStr,
		ScientificName: species,
		CommonName:     species, // Use scientific name as common name for tests
		Confidence:     confidence,
		Latitude:       51.5074,
		Longitude:      -0.1278,
		ClipName:       "/clips/test.wav",
	}
	err := ds.Save(note, nil)
	require.NoError(t, err)
}

// TestV2OnlyDatastore_SpeciesDetections_LoadsRelations verifies that SpeciesDetections
// returns notes with all relations loaded (label, review, lock).
func TestV2OnlyDatastore_SpeciesDetections_LoadsRelations(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Save a note
	saveTestNote(t, ds, "2024-01-15", "12:30:00", "Passer domesticus", 0.85)

	// Add review and lock
	review := &datastore.NoteReview{NoteID: 1, Verified: "correct"}
	err := ds.SaveNoteReview(review)
	require.NoError(t, err)

	err = ds.LockNote("1")
	require.NoError(t, err)

	// Query via SpeciesDetections
	notes, err := ds.SpeciesDetections("Passer domesticus", "2024-01-15", "", 0, true, 10, 0)
	require.NoError(t, err)
	require.Len(t, notes, 1)

	// These require label loading (Search doesn't load relations)
	assert.Equal(t, "Passer domesticus", notes[0].ScientificName, "ScientificName should be populated from label")
	assert.InDelta(t, 0.85, notes[0].Confidence, 0.001)

	// These require review/lock loading
	assert.Equal(t, "correct", notes[0].Verified, "Verified should be populated from review")
	assert.True(t, notes[0].Locked, "Locked should be true when lock exists")
}

// TestV2OnlyDatastore_GetHourlyDetections_LoadsRelations verifies that GetHourlyDetections
// returns notes with all relations loaded.
func TestV2OnlyDatastore_GetHourlyDetections_LoadsRelations(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Save a note at 12:30
	saveTestNote(t, ds, "2024-01-15", "12:30:00", "Passer domesticus", 0.85)

	// Add review and lock
	review := &datastore.NoteReview{NoteID: 1, Verified: "correct"}
	err := ds.SaveNoteReview(review)
	require.NoError(t, err)

	err = ds.LockNote("1")
	require.NoError(t, err)

	// Query via GetHourlyDetections (hour 12, duration 1 hour)
	notes, err := ds.GetHourlyDetections("2024-01-15", "12", 1, 10, 0)
	require.NoError(t, err)
	require.Len(t, notes, 1)

	assert.Equal(t, "Passer domesticus", notes[0].ScientificName, "ScientificName should be populated")
	assert.Equal(t, "correct", notes[0].Verified, "Verified should be populated from review")
	assert.True(t, notes[0].Locked, "Locked should be true when lock exists")
}

// TestV2OnlyDatastore_SavePersistsAllFields verifies that Save() persists
// BeginTime, EndTime, and ProcessingTime fields.
func TestV2OnlyDatastore_SavePersistsAllFields(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	beginTime := time.Date(2024, 1, 15, 12, 30, 0, 0, time.UTC)
	endTime := time.Date(2024, 1, 15, 12, 30, 3, 0, time.UTC)

	note := &datastore.Note{
		Date:           "2024-01-15",
		Time:           "12:30:00",
		ScientificName: "Passer domesticus",
		Confidence:     0.85,
		BeginTime:      beginTime,
		EndTime:        endTime,
		ProcessingTime: 150 * time.Millisecond,
		ClipName:       "/clips/test.wav",
	}
	err := ds.Save(note, nil)
	require.NoError(t, err)

	// Retrieve via Get (uses GetWithRelations)
	got, err := ds.Get("1")
	require.NoError(t, err)

	assert.False(t, got.BeginTime.IsZero(), "BeginTime should not be zero")
	assert.False(t, got.EndTime.IsZero(), "EndTime should not be zero")
	assert.Equal(t, beginTime.Unix(), got.BeginTime.Unix(), "BeginTime should match saved value")
	assert.Equal(t, endTime.Unix(), got.EndTime.Unix(), "EndTime should match saved value")
	assert.Equal(t, 150*time.Millisecond, got.ProcessingTime, "ProcessingTime should match saved value")
}

// TestV2OnlyDatastore_DetectionToNote_MapsSourceAndComments verifies that
// detectionToNote populates Source and Comments fields used by the API.
func TestV2OnlyDatastore_DetectionToNote_MapsSourceAndComments(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Save a note with source info
	note := &datastore.Note{
		Date:           "2024-01-15",
		Time:           "12:30:00",
		ScientificName: "Passer domesticus",
		Confidence:     0.85,
		Source: datastore.AudioSource{
			SafeString: "rtsp_test_source",
		},
	}
	err := ds.Save(note, nil)
	require.NoError(t, err)

	// Add a comment
	comment := &datastore.NoteComment{
		NoteID:    1,
		Entry:     "Confirmed by ear",
		CreatedAt: time.Now(),
	}
	err = ds.SaveNoteComment(comment)
	require.NoError(t, err)

	// Retrieve via Get
	got, err := ds.Get("1")
	require.NoError(t, err)

	// Source should be loaded
	assert.NotEmpty(t, got.Source.SafeString, "Source SafeString should be populated")
	assert.Equal(t, "rtsp_test_source", got.Source.SafeString, "Source SafeString should match saved value")

	// Comments should be loaded
	assert.Len(t, got.Comments, 1, "Comments should be loaded with the note")
	if len(got.Comments) > 0 {
		assert.Equal(t, "Confirmed by ear", got.Comments[0].Entry)
	}
}

// TestV2OnlyDatastore_ReviewAndLockVisibleInGetAllNotes is a regression guard
// for the fix in PR #2016. Verifies review/lock are visible in GetAllNotes.
func TestV2OnlyDatastore_ReviewAndLockVisibleInGetAllNotes(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	saveTestNote(t, ds, "2024-01-15", "12:30:00", "Passer domesticus", 0.85)

	// Add review and lock
	review := &datastore.NoteReview{NoteID: 1, Verified: "correct"}
	err := ds.SaveNoteReview(review)
	require.NoError(t, err)

	err = ds.LockNote("1")
	require.NoError(t, err)

	// Retrieve via GetAllNotes
	notes, err := ds.GetAllNotes()
	require.NoError(t, err)
	require.Len(t, notes, 1)

	assert.Equal(t, "correct", notes[0].Verified, "Verified should be populated in GetAllNotes")
	assert.True(t, notes[0].Locked, "Locked should be true in GetAllNotes")
}

// TestV2OnlyDatastore_ConcatenatedLabelExtraction verifies that all read paths
// properly extract scientific names from legacy concatenated labels stored as
// "ScientificName_CommonName" in the labels table.
func TestV2OnlyDatastore_ConcatenatedLabelExtraction(t *testing.T) {
	t.Parallel()

	// Provide label mapping so commonNameMap resolves "Strix aluco" → "lehtopöllö"
	labels := []string{
		"Strix aluco_lehtopöllö",
	}
	ds, cleanup := setupTestDatastoreWithLabels(t, labels)
	defer cleanup()

	ctx := t.Context()

	// Simulate legacy data: directly create a label with concatenated scientific name
	// (this is what happened before the ExtractScientificName fix was applied to writes)
	concatenatedName := "Strix aluco_lehtopöllö"
	legacyLabel, err := ds.label.GetOrCreate(ctx, concatenatedName, ds.defaultModelID, ds.speciesLabelTypeID, ds.avesClassID)
	require.NoError(t, err)

	// Insert a detection referencing this concatenated label
	now := time.Now().In(ds.timezone)
	clipName := "/clips/test-owl.wav"
	det := &entities.Detection{
		LabelID:    legacyLabel.ID,
		ModelID:    ds.defaultModelID,
		DetectedAt: now.Unix(),
		Confidence: 0.92,
		ClipName:   &clipName,
	}
	err = ds.manager.DB().Create(det).Error
	require.NoError(t, err)

	t.Run("detectionToNote extracts scientific name from concatenated label", func(t *testing.T) {
		notes, err := ds.GetAllNotes()
		require.NoError(t, err)
		require.Len(t, notes, 1)

		assert.Equal(t, "Strix aluco", notes[0].ScientificName,
			"ScientificName should be extracted from concatenated label")
		assert.Equal(t, "lehtopöllö", notes[0].CommonName,
			"CommonName should be resolved from commonNameMap")
	})

	t.Run("GetAllDetectedSpecies extracts scientific name from concatenated label", func(t *testing.T) {
		species, err := ds.GetAllDetectedSpecies()
		require.NoError(t, err)
		require.NotEmpty(t, species)

		// Find our species in the list
		found := false
		for _, s := range species {
			if s.ScientificName == "Strix aluco" {
				found = true
				break
			}
		}
		assert.True(t, found, "GetAllDetectedSpecies should return extracted scientific name 'Strix aluco', not concatenated form")

		// Verify no concatenated names leaked through
		for _, s := range species {
			assert.NotContains(t, s.ScientificName, "_",
				"ScientificName should not contain underscore separator")
		}
	})

	t.Run("GetTopBirdsData extracts scientific name from concatenated label", func(t *testing.T) {
		dateStr := now.Format(time.DateOnly)
		topBirds, err := ds.GetTopBirdsData(t.Context(), dateStr, 0.0, 10)
		require.NoError(t, err)
		require.Len(t, topBirds, 1)

		assert.Equal(t, "Strix aluco", topBirds[0].ScientificName,
			"ScientificName should be extracted from concatenated label")
		assert.Equal(t, "lehtopöllö", topBirds[0].CommonName,
			"CommonName should be resolved from commonNameMap")
	})

	t.Run("Save with concatenated ScientificName extracts properly", func(t *testing.T) {
		// Simulate saving a detection where ScientificName is accidentally concatenated
		note := &datastore.Note{
			Date:           now.Format(time.DateOnly),
			Time:           now.Format(time.TimeOnly),
			ScientificName: "Picus viridis_vihertikka",
			CommonName:     "vihertikka",
			Confidence:     0.88,
		}
		err := ds.Save(note, nil)
		require.NoError(t, err)

		// Verify no concatenated label was stored: scan all species labels for viridis
		var allLabels []entities.Label
		err = ds.manager.DB().
			Where("label_type_id = ? AND scientific_name LIKE ?", ds.speciesLabelTypeID, "%viridis%").
			Find(&allLabels).Error
		require.NoError(t, err)
		require.Len(t, allLabels, 1, "exactly one label should exist for Picus viridis")
		assert.Equal(t, "Picus viridis", allLabels[0].ScientificName,
			"Save should store only the extracted scientific name, not the concatenated form")
	})
}

func TestV2OnlyDatastore_Save_DuplicatePredictionLabels(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	note := &datastore.Note{
		Date:           "2024-06-15",
		Time:           "08:30:00",
		ScientificName: "Periparus ater",
		CommonName:     "Coal Tit",
		Confidence:     0.99,
	}

	// Simulate duplicate species in prediction results (same species, different confidences).
	// This happens when custom BirdNET classifiers have the same species at multiple
	// positions in the label file.
	results := []datastore.Results{
		{Species: "Periparus ater_Coal Tit", Confidence: 0.99},
		{Species: "Parus major_Great Tit", Confidence: 0.50},
		{Species: "Periparus ater_Coal Tit", Confidence: 0.92}, // duplicate!
	}

	err := ds.Save(note, results)
	require.NoError(t, err, "Save should succeed even with duplicate prediction labels")

	// Verify the detection was saved
	notes, err := ds.GetAllNotes()
	require.NoError(t, err)
	require.Len(t, notes, 1)
	assert.Equal(t, "Periparus ater", notes[0].ScientificName)

	// Verify predictions were deduplicated: 3 input results → 2 unique labels
	noteID := fmt.Sprint(notes[0].ID)
	preds, err := ds.GetNoteResults(noteID)
	require.NoError(t, err)
	assert.Len(t, preds, 2, "duplicate label should be collapsed to single prediction")
}

// TestV2OnlyDatastore_Save_ResolvesSourceAndKeepsHighestDuplicateConfidence pins
// behaviours of the shared v2 write path that the other Save tests leave open: the
// unlikely flag,
// the audio source row takes the note's node name and display name (and a note
// with no source gets none), and duplicate prediction labels keep the highest
// confidence.
func TestV2OnlyDatastore_Save_ResolvesSourceAndKeepsHighestDuplicateConfidence(t *testing.T) {
	t.Parallel()

	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	note := &datastore.Note{
		Date:           "2024-06-15",
		Time:           "08:30:00",
		ScientificName: "Periparus ater",
		Confidence:     0.99,
		Unlikely:       true,
		SourceNode:     "garage-node",
		Source:         datastore.AudioSource{SafeString: "rtsp_garage", DisplayName: "Garage"},
	}
	results := []datastore.Results{
		{Species: "Periparus ater_Coal Tit", Confidence: 0.50},
		{Species: "Periparus ater_Coal Tit", Confidence: 0.92},
		{Species: "Periparus ater_Coal Tit", Confidence: 0.70},
	}
	require.NoError(t, ds.Save(note, results))
	require.NotZero(t, note.ID)

	var det entities.Detection
	require.NoError(t, ds.manager.DB().First(&det, note.ID).Error)
	assert.True(t, det.Unlikely, "the unlikely flag must reach the stored detection")
	require.NotNil(t, det.SourceID, "a note with a source must reference an audio source row")
	var src entities.AudioSource
	require.NoError(t, ds.manager.DB().First(&src, *det.SourceID).Error)
	assert.Equal(t, "rtsp_garage", src.SourceURI)
	assert.Equal(t, "garage-node", src.NodeName)
	require.NotNil(t, src.DisplayName)
	assert.Equal(t, "Garage", *src.DisplayName)

	var preds []entities.DetectionPrediction
	require.NoError(t, ds.manager.DB().Where("detection_id = ?", note.ID).Find(&preds).Error)
	require.Len(t, preds, 1, "duplicate labels collapse to one prediction")
	assert.InDelta(t, float64(float32(0.92)), preds[0].Confidence, 1e-9, "the highest duplicate confidence is kept")

	bare := &datastore.Note{Date: "2024-06-15", Time: "08:31:00", ScientificName: "Parus major", Confidence: 0.8}
	require.NoError(t, ds.Save(bare, nil))
	var bareDet entities.Detection
	require.NoError(t, ds.manager.DB().First(&bareDet, bare.ID).Error)
	assert.Nil(t, bareDet.SourceID, "a note without a source gets no audio source row")
}

// TestGetTopBirdsData_SpeciesCode verifies that species codes from eBird taxonomy
// are populated in the GetTopBirdsData response. Regression test for issue #2191.
func TestGetTopBirdsData_SpeciesCode(t *testing.T) {
	labels := []string{
		"Corvus corax_Common Raven",
		"Turdus merula_Eurasian Blackbird",
		"Passer domesticus_House Sparrow",
	}
	speciesCodeMap := map[string]string{
		"Corvus corax":  "comrav",
		"Turdus merula": "eurbla1",
		// Passer domesticus intentionally omitted
	}
	cfg, cfgCleanup := buildTestConfig(t, labels)
	cfg.SpeciesCodeMap = speciesCodeMap
	ds, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ds.Close()); cfgCleanup() }) // nolint:testifylint // assert not require: cfgCleanup must still run if Close errors; require would Goexit and skip it

	now := time.Now().UTC()
	dateStr := now.Format(time.DateOnly)

	// Save detections for all three species
	for _, sci := range []string{"Corvus corax", "Turdus merula", "Passer domesticus"} {
		note := &datastore.Note{
			Date:           dateStr,
			Time:           now.Format(time.TimeOnly),
			ScientificName: sci,
			Confidence:     0.9,
		}
		require.NoError(t, ds.Save(note, nil))
	}

	topBirds, err := ds.GetTopBirdsData(t.Context(), dateStr, 0.0, 10)
	require.NoError(t, err)
	require.Len(t, topBirds, 3)

	// Build lookup for easy assertion
	codeByScientific := make(map[string]string)
	for _, n := range topBirds {
		codeByScientific[n.ScientificName] = n.SpeciesCode
	}

	assert.Equal(t, "comrav", codeByScientific["Corvus corax"], "taxonomy species code should be populated")
	assert.Equal(t, "eurbla1", codeByScientific["Turdus merula"], "taxonomy species code should be populated")
	assert.Empty(t, codeByScientific["Passer domesticus"], "species not in taxonomy should have empty code")
}

// TestV2OnlyDatastore_GetBatchHourlyOccurrences_ScientificName is a regression
// test: the batch hourly query is keyed strictly on scientific
// name. One label carries an embedded common name that differs from the
// scientific name (Turdus merula -> "Common Blackbird"); the other is
// scientific-only like a BattyBirdNET bat label. Before the fix, the query
// reverse-mapped the localized common name to a scientific name and keyed the
// result by the input string, so querying by the common name returned the count
// and scientific-only labels were dropped. The negative assertion (querying by
// the localized common name now returns zero) is the discriminator that fails on
// the pre-fix code.
func TestV2OnlyDatastore_GetBatchHourlyOccurrences_ScientificName(t *testing.T) {
	ds, cleanup := setupTestDatastoreWithLabels(t, []string{
		"Turdus merula_Common Blackbird",
		"Barbastella barbastellus", // scientific-only, like a BattyBirdNET label
	})
	defer cleanup()

	const date = "2024-01-15"
	saveTestNote(t, ds, date, "08:20:00", "Turdus merula", 0.8)
	saveTestNote(t, ds, date, "23:15:00", "Barbastella barbastellus", 0.9)

	// Querying by scientific name returns the counts keyed by scientific name,
	// including the scientific-only bat label. Assert the daily total per species
	// rather than a specific hour index: the query buckets hours using SQLite's
	// OS-local timezone, which may differ from the test datastore's configured UTC.
	counts, err := ds.GetBatchHourlyOccurrences(t.Context(), date, date,
		[]string{"Turdus merula", "Barbastella barbastellus"}, 0.0)
	require.NoError(t, err)

	blackbird, ok := counts["Turdus merula"]
	require.True(t, ok, "result must be keyed by scientific name")
	assert.Equal(t, 1, hourlyTotal(&blackbird), "blackbird must be counted under its scientific name")

	bat, ok := counts["Barbastella barbastellus"]
	require.True(t, ok, "result must be keyed by scientific name")
	assert.Equal(t, 1, hourlyTotal(&bat), "scientific-only bat label must be counted under its scientific name")

	// The localized common name is no longer an accepted key. Pre-fix, the batch
	// query reverse-mapped "Common Blackbird" -> "Turdus merula" and returned the
	// blackbird's count under the common-name key; the fixed query returns zero.
	byCommon, err := ds.GetBatchHourlyOccurrences(t.Context(), date, date, []string{"Common Blackbird"}, 0.0)
	require.NoError(t, err)
	common, ok := byCommon["Common Blackbird"]
	require.True(t, ok)
	assert.Equal(t, 0, hourlyTotal(&common),
		"localized common name must not resolve to detections")
}

// TestV2OnlyDatastore_GetBatchHourlyOccurrences_DateRange verifies the batch hourly query sums
// detections across every day in the inclusive [startDate, endDate] range rather than a single
// day. The time-of-day chart requests the user's whole selected range; querying only one day made
// species that happened to be silent that day read as zero for the entire range.
func TestV2OnlyDatastore_GetBatchHourlyOccurrences_DateRange(t *testing.T) {
	ds, cleanup := setupTestDatastoreWithLabels(t, []string{"Turdus merula_Common Blackbird"})
	defer cleanup()

	// One detection on each of three consecutive days.
	saveTestNote(t, ds, "2024-01-15", "08:20:00", "Turdus merula", 0.8)
	saveTestNote(t, ds, "2024-01-16", "08:30:00", "Turdus merula", 0.8)
	saveTestNote(t, ds, "2024-01-17", "08:40:00", "Turdus merula", 0.8)

	// The full range sums all three days, including the end date itself.
	counts, err := ds.GetBatchHourlyOccurrences(t.Context(), "2024-01-15", "2024-01-17",
		[]string{"Turdus merula"}, 0.0)
	require.NoError(t, err)
	blackbird, ok := counts["Turdus merula"]
	require.True(t, ok)
	assert.Equal(t, 3, hourlyTotal(&blackbird), "range must cover every day, end date inclusive")

	// start == end still covers exactly that one day (the single-date callers' behavior).
	oneDay, err := ds.GetBatchHourlyOccurrences(t.Context(), "2024-01-16", "2024-01-16",
		[]string{"Turdus merula"}, 0.0)
	require.NoError(t, err)
	single, ok := oneDay["Turdus merula"]
	require.True(t, ok)
	assert.Equal(t, 1, hourlyTotal(&single), "start == end covers that single day only")
}

// TestV2OnlyDatastore_GetBatchHourlyOccurrences_InvertedRange verifies an end date before the start
// date is rejected. Such a range produces no zone segments, so without the guard the query would
// return all-zero counts for every species with a nil error - a silent wrong answer.
func TestV2OnlyDatastore_GetBatchHourlyOccurrences_InvertedRange(t *testing.T) {
	ds, cleanup := setupTestDatastoreWithLabels(t, []string{"Turdus merula_Common Blackbird"})
	defer cleanup()
	saveTestNote(t, ds, "2024-01-15", "08:20:00", "Turdus merula", 0.8)

	_, err := ds.GetBatchHourlyOccurrences(t.Context(), "2024-01-17", "2024-01-15",
		[]string{"Turdus merula"}, 0.0)
	require.Error(t, err, "an inverted range must not silently return zeroes")
	assert.Contains(t, err.Error(), "precedes")
}

// TestV2OnlyDatastore_GetBatchHourlyOccurrences_CancelledContext verifies that a cancelled
// request context surfaces as an error rather than silently returning zeroed counts. Before
// the #984 fix the per-species label lookup logged a warning and continued on error, so a
// cancelled context produced an all-zero result with a nil error (HTTP 200 with wrong data).
func TestV2OnlyDatastore_GetBatchHourlyOccurrences_CancelledContext(t *testing.T) {
	ds, cleanup := setupTestDatastoreWithLabels(t, []string{"Turdus merula_Common Blackbird"})
	defer cleanup()
	saveTestNote(t, ds, "2024-01-15", "08:20:00", "Turdus merula", 0.8)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := ds.GetBatchHourlyOccurrences(ctx, "2024-01-15", "2024-01-15", []string{"Turdus merula"}, 0.0)
	require.ErrorIs(t, err, context.Canceled, "cancelled context must surface as context.Canceled, not silently zeroed counts")
}

// hourlyTotal sums a 24-hour occurrence array.
func hourlyTotal(hours *[24]int) int {
	total := 0
	for _, c := range hours {
		total += c
	}
	return total
}

// TestGetSpeciesSummaryData_NoDateFilter verifies that species summary returns
// data when no date filter is provided. Regression test for issue #2191.
func TestGetSpeciesSummaryData_NoDateFilter(t *testing.T) {
	labels := []string{
		"Corvus corax_Common Raven",
	}
	speciesCodeMap := map[string]string{
		"Corvus corax": "comrav",
	}
	cfg, cfgCleanup := buildTestConfig(t, labels)
	cfg.SpeciesCodeMap = speciesCodeMap
	ds, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, ds.Close()); cfgCleanup() }) // nolint:testifylint // assert not require: cfgCleanup must still run if Close errors; require would Goexit and skip it

	now := time.Now().UTC()

	// Save a detection
	note := &datastore.Note{
		Date:           now.Format(time.DateOnly),
		Time:           now.Format(time.TimeOnly),
		ScientificName: "Corvus corax",
		CommonName:     "Common Raven",
		Confidence:     0.9,
	}
	require.NoError(t, ds.Save(note, nil))

	// Query with no date filter; this was returning empty before the fix
	summaries, err := ds.GetSpeciesSummaryData(t.Context(), "", "")
	require.NoError(t, err)
	require.NotEmpty(t, summaries, "summary should return data when no date filter is provided")
	assert.Equal(t, "Corvus corax", summaries[0].ScientificName)
	assert.Equal(t, "Common Raven", summaries[0].CommonName)
	assert.Equal(t, "comrav", summaries[0].SpeciesCode)
	assert.Equal(t, 1, summaries[0].Count)
}

// TestGetSpeciesSummaryData_WithDateFilter verifies that species summary correctly
// filters by date range.
func TestGetSpeciesSummaryData_WithDateFilter(t *testing.T) {
	labels := []string{
		"Corvus corax_Common Raven",
	}
	ds, cleanup := setupTestDatastoreWithLabels(t, labels)
	defer cleanup()

	// Save detection on a specific date
	note := &datastore.Note{
		Date:           "2024-06-15",
		Time:           "10:00:00",
		ScientificName: "Corvus corax",
		CommonName:     "Common Raven",
		Confidence:     0.9,
	}
	require.NoError(t, ds.Save(note, nil))

	// Query with matching date range
	summaries, err := ds.GetSpeciesSummaryData(t.Context(), "2024-06-15", "2024-06-15")
	require.NoError(t, err)
	require.Len(t, summaries, 1)
	assert.Equal(t, 1, summaries[0].Count)

	// Query with non-matching date range
	summaries, err = ds.GetSpeciesSummaryData(t.Context(), "2024-07-01", "2024-07-31")
	require.NoError(t, err)
	assert.Empty(t, summaries, "should return empty for dates with no detections")
}

func TestV2OnlyDatastore_SetSpeciesIndex_SwapsSnapshot(t *testing.T) {
	t.Parallel()

	// Start with English labels; New() seeds the fallback index from cfg.Labels.
	englishLabels := []string{
		"Turdus merula_Common Blackbird",
		"Parus major_Great Tit",
	}
	ds, cleanup := setupTestDatastoreWithLabels(t, englishLabels)
	t.Cleanup(cleanup)

	// Verify initial English resolution off the fallback seed.
	assert.Equal(t, "Common Blackbird", ds.resolveCommonName("Turdus merula"))
	assert.Equal(t, "Great Tit", ds.resolveCommonName("Parus major"))
	assert.Equal(t, "Turdus merula", ds.resolveToScientificName("common blackbird"))

	// Inject a shared index rebuilt with Finnish labels, the way the orchestrator
	// hands the datastore its service in APIServerService.Start.
	finnish := speciesindex.New(nil)
	finnish.Rebuild([]string{
		"Turdus merula_mustarastas",
		"Parus major_talitiainen",
		"Strix aluco_lehtopöllö",
	}, "")
	ds.SetSpeciesIndex(finnish)

	// Verify Finnish resolution after the swap.
	assert.Equal(t, "mustarastas", ds.resolveCommonName("Turdus merula"))
	assert.Equal(t, "talitiainen", ds.resolveCommonName("Parus major"))
	assert.Equal(t, "lehtopöllö", ds.resolveCommonName("Strix aluco"))

	// Verify reverse lookup works with the new locale.
	assert.Equal(t, "Turdus merula", ds.resolveToScientificName("mustarastas"))

	// Verify old English names no longer resolve.
	assert.Equal(t, "common blackbird", ds.resolveToScientificName("common blackbird"),
		"Old English common name should no longer resolve to scientific name")

	// Verify unknown species still falls back to scientific name.
	assert.Equal(t, "Unknown species", ds.resolveCommonName("Unknown species"))
}

// TestV2OnlyDatastore_FallbackSeedWithoutSharedIndex pins that New seeds the
// fallback index from cfg.Labels for a datastore that is never handed the shared
// service (file-analysis commands, fresh install, tests), byte-identical to Phase 1.
func TestV2OnlyDatastore_FallbackSeedWithoutSharedIndex(t *testing.T) {
	t.Parallel()

	ds, cleanup := setupTestDatastoreWithLabels(t, []string{"Turdus merula_Common Blackbird"})
	t.Cleanup(cleanup)

	// No SetSpeciesIndex call: resolution must still work off the constructor seed.
	assert.Equal(t, "Common Blackbird", ds.resolveCommonName("Turdus merula"))
	assert.Equal(t, "Turdus merula", ds.resolveToScientificName("common blackbird"))
}

// TestV2OnlyDatastore_SetSpeciesIndex_NilIgnored pins that a nil service is ignored,
// leaving the existing (fallback) index in place rather than clearing it.
func TestV2OnlyDatastore_SetSpeciesIndex_NilIgnored(t *testing.T) {
	t.Parallel()

	ds, cleanup := setupTestDatastoreWithLabels(t, []string{"Turdus merula_Common Blackbird"})
	t.Cleanup(cleanup)

	ds.SetSpeciesIndex(nil)
	assert.Equal(t, "Common Blackbird", ds.resolveCommonName("Turdus merula"),
		"a nil SetSpeciesIndex must leave the existing index in place")
}

func TestV2OnlyDatastore_SetSpeciesIndex_ConcurrentAccess(t *testing.T) {
	t.Parallel()

	labels := []string{"Turdus merula_Common Blackbird"}
	ds, cleanup := setupTestDatastoreWithLabels(t, labels)
	t.Cleanup(cleanup)

	// Prebuild the two shared snapshots the writer swaps between.
	english := speciesindex.New(nil)
	english.Rebuild([]string{"Turdus merula_Common Blackbird"}, "")
	finnish := speciesindex.New(nil)
	finnish.Rebuild([]string{"Turdus merula_mustarastas"}, "")

	var wg sync.WaitGroup
	const goroutines = 50
	const iterations = 100

	expectedCommon := map[string]bool{"Common Blackbird": true, "mustarastas": true}

	// Concurrent common name readers
	for range goroutines {
		wg.Go(func() {
			for range iterations {
				name := ds.resolveCommonName("Turdus merula")
				assert.Contains(t, expectedCommon, name,
					"Common name must be from one of the two snapshots")
			}
		})
	}

	// Concurrent reverse lookup readers (scientific name is stable across both snapshots)
	for range goroutines / 2 {
		wg.Go(func() {
			for range iterations {
				// Both snapshots map some common name to "Turdus merula",
				// so the scientific name should always resolve correctly
				sci := ds.resolveToScientificName("common blackbird")
				if sci != "common blackbird" {
					assert.Equal(t, "Turdus merula", sci)
				}
				sci = ds.resolveToScientificName("mustarastas")
				if sci != "mustarastas" {
					assert.Equal(t, "Turdus merula", sci)
				}
			}
		})
	}

	// Concurrent writer swapping the shared index (atomic pointer Store).
	wg.Go(func() {
		for range iterations {
			ds.SetSpeciesIndex(finnish)
			ds.SetSpeciesIndex(english)
		}
	})

	wg.Wait()
}

// Note: the name-map builder behaviors previously exercised here through
// buildNameMaps directly (scientific-only labels reverse-searchable via the batch
// seam, and the ambiguous-common-name drop) now live in internal/speciesindex,
// where the shared builder is owned and golden-tested against both former
// builders.

// TestUnixTimeOrZero verifies that a non-positive epoch yields the zero time (so the
// API renders an empty timestamp) instead of the 1970 epoch origin, while a positive
// epoch converts in the supplied location.
func TestUnixTimeOrZero(t *testing.T) {
	t.Parallel()

	t.Run("positive epoch converts in location", func(t *testing.T) {
		t.Parallel()
		got := unixTimeOrZero(1718000000, time.UTC)
		require.False(t, got.IsZero())
		assert.Equal(t, int64(1718000000), got.Unix())
		assert.Equal(t, time.UTC, got.Location())
	})

	t.Run("zero epoch returns zero time", func(t *testing.T) {
		t.Parallel()
		assert.True(t, unixTimeOrZero(0, time.UTC).IsZero())
	})

	t.Run("negative epoch returns zero time", func(t *testing.T) {
		t.Parallel()
		assert.True(t, unixTimeOrZero(-1, time.UTC).IsZero())
	})

	t.Run("nil location does not panic", func(t *testing.T) {
		t.Parallel()
		got := unixTimeOrZero(1718000000, nil)
		require.False(t, got.IsZero())
		assert.Equal(t, int64(1718000000), got.Unix())
	})
}

// TestConvertToNewSpeciesData_ZeroEpoch verifies the new-species path emits an empty
// date for a zero/negative FirstDetected epoch rather than formatting 1970-01-01.
func TestConvertToNewSpeciesData_ZeroEpoch(t *testing.T) {
	t.Parallel()
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	got := ds.convertToNewSpeciesData(t.Context(), []speciesFirstSeenInfo{
		{ScientificName: "Parus major", FirstDetected: 0, LastDetected: 0},
		{ScientificName: "Turdus merula", FirstDetected: 1718000000, LastDetected: 1718600000},
	})

	require.Len(t, got, 2)
	assert.Empty(t, got[0].FirstSeenDate, "zero epoch must not render the 1970 origin")
	assert.Empty(t, got[0].LastSeenDate)
	assert.NotEmpty(t, got[1].FirstSeenDate)
	assert.NotEmpty(t, got[1].LastSeenDate)
}

func TestV2OnlyDatastore_NewSpeciesWindowAfterMidnightReload(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	t.Cleanup(cleanup)
	location, err := time.LoadLocation("Europe/Amsterdam")
	require.NoError(t, err)
	ds.timezone = location
	day := time.Now().In(location).AddDate(0, 0, -7)
	first := time.Date(day.Year(), day.Month(), day.Day(), 23, 59, 50, 0, location)
	savedAt := first.Add(15 * time.Second)
	note := &datastore.Note{
		ScientificName: "Parus major", Confidence: 0.95,
		Date: savedAt.Format(time.DateOnly), Time: savedAt.Format(time.TimeOnly),
		BeginTime: first, EndTime: savedAt,
	}
	require.NoError(t, ds.Save(note, nil))
	// Reproduce mixed history through the supported Save boundary: an epoch-zero
	// audio start is persisted as integer zero, not SQL NULL.
	missing := *note
	missing.ID = 0
	missing.Time = savedAt.Add(time.Minute).Format(time.TimeOnly)
	missing.BeginTime = time.UnixMilli(0)
	missing.EndTime = time.Time{}
	require.NoError(t, ds.Save(&missing, nil))
	got, err := ds.GetNewSpeciesDetections(t.Context(), "1900-01-01", savedAt.Format(time.DateOnly), 100, 0)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, savedAt.Format(time.DateOnly), got[0].FirstSeenDate)
	assert.True(t, first.Equal(got[0].FirstBeginTime))
	assert.Equal(t, first.Format(time.DateOnly), got[0].FirstBeginTime.Format(time.DateOnly))

	tracker := speciestracker.NewTrackerFromSettings(ds, &conf.SpeciesTrackingSettings{
		Enabled: true, NewSpeciesWindowDays: 7, NotificationSuppressionHours: 168,
	})
	t.Cleanup(func() { assert.NoError(t, tracker.Close()) })
	require.NoError(t, tracker.InitFromDatabase())
	isNew, _, novelty := tracker.CheckAndUpdateSpeciesWithNovelty("Parus major", first.Add(168*time.Hour))
	assert.False(t, isNew, "reloading must not extend notification eligibility past suppression")
	assert.True(t, novelty.NoveltyEpisodeActive, "restoring the audio date must preserve the first-ever novelty episode")
	assert.GreaterOrEqual(t, novelty.NoveltyEpisodeDays, 7, "first-ever metadata must still match novelty alert rules")
}

// TestV2OnlyDatastore_GetSpeciesDiversityData_TimezoneBucketing verifies the date grouping in
// GetSpeciesDiversityData buckets by the configured timezone, not UTC or the OS-local zone. A
// detection at a fixed UTC instant 30 minutes before midnight must group on the NEXT calendar day
// when the configured zone is UTC+5. The negative assertion (the UTC date does not match) proves
// the bucketing is genuinely offset-aware, and exercises the date range filter end-to-end.
func TestV2OnlyDatastore_GetSpeciesDiversityData_TimezoneBucketing(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()
	ctx := t.Context()

	// Force a deterministic non-UTC zone so the assertion does not depend on the test host.
	ds.timezone = time.FixedZone("UTC+5", 5*3600)

	label, err := ds.label.GetOrCreate(ctx, "Turdus merula", ds.defaultModelID, ds.speciesLabelTypeID, ds.avesClassID)
	require.NoError(t, err)

	// 2024-06-14T23:30:00Z -> 2024-06-15 04:30 in UTC+5, so the detection belongs to 2024-06-15.
	nearMidnight := time.Date(2024, 6, 14, 23, 30, 0, 0, time.UTC).Unix()
	require.NoError(t, ds.detection.Save(ctx, &entities.Detection{
		ModelID:    ds.defaultModelID,
		LabelID:    label.ID,
		DetectedAt: nearMidnight,
		Confidence: 0.9,
	}))

	// The configured-zone date matches.
	data, err := ds.GetSpeciesDiversityData(ctx, "2024-06-15", "2024-06-15")
	require.NoError(t, err)
	require.Len(t, data, 1, "near-midnight detection must bucket on the configured-zone date 2024-06-15")
	assert.Equal(t, "2024-06-15", data[0].Date)
	assert.Equal(t, 1, data[0].Count)

	// The UTC date must NOT match, proving bucketing is not in UTC.
	none, err := ds.GetSpeciesDiversityData(ctx, "2024-06-14", "2024-06-14")
	require.NoError(t, err)
	assert.Empty(t, none, "detection must not bucket on the UTC date when the configured zone is UTC+5")
}

// TestV2OnlyDatastore_GetThresholdEvents_OrderingAndLimit verifies events are returned
// most-recent-first (created_at DESC) and that the limit truncates to the newest (#4195).
func TestV2OnlyDatastore_GetThresholdEvents_OrderingAndLimit(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	base := time.Now().Truncate(time.Second)
	offsets := []time.Duration{0, time.Minute, 2 * time.Minute}
	for i, off := range offsets {
		require.NoError(t, ds.SaveThresholdEvent(&datastore.ThresholdEvent{
			SpeciesName:  "great tit",
			NewLevel:     i + 1,
			NewValue:     0.7,
			ChangeReason: "high_confidence",
			Confidence:   0.95,
			CreatedAt:    base.Add(off),
		}))
	}

	events, err := ds.GetThresholdEvents("great tit", 10)
	require.NoError(t, err)
	require.Len(t, events, 3)
	// Descending by created_at: newest first.
	assert.Equal(t, base.Add(2*time.Minute).Unix(), events[0].CreatedAt.Unix(), "newest event must be first")
	assert.Equal(t, base.Unix(), events[2].CreatedAt.Unix(), "oldest event must be last")

	// Limit truncates to the newest.
	top, err := ds.GetThresholdEvents("great tit", 1)
	require.NoError(t, err)
	require.Len(t, top, 1)
	assert.Equal(t, base.Add(2*time.Minute).Unix(), top[0].CreatedAt.Unix())
}

// TestV2OnlyDatastore_GetThresholdEvents_SameTimestampTiebreak verifies the id DESC
// tiebreaker makes same-created_at truncation deterministic under the limit (#4195).
func TestV2OnlyDatastore_GetThresholdEvents_SameTimestampTiebreak(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	ts := time.Now().Truncate(time.Second)
	require.NoError(t, ds.SaveThresholdEvent(&datastore.ThresholdEvent{
		SpeciesName: "great tit", NewLevel: 1, NewValue: 0.7, ChangeReason: "first", Confidence: 0.9, CreatedAt: ts,
	}))
	require.NoError(t, ds.SaveThresholdEvent(&datastore.ThresholdEvent{
		SpeciesName: "great tit", NewLevel: 2, NewValue: 0.6, ChangeReason: "second", Confidence: 0.9, CreatedAt: ts,
	}))

	all, err := ds.GetThresholdEvents("great tit", 10)
	require.NoError(t, err)
	require.Len(t, all, 2)
	// Under "created_at DESC, id DESC" the higher id (saved second) sorts first.
	assert.Greater(t, all[0].ID, all[1].ID, "same-timestamp events must order by id DESC")

	top, err := ds.GetThresholdEvents("great tit", 1)
	require.NoError(t, err)
	require.Len(t, top, 1)
	assert.Equal(t, all[0].ID, top[0].ID, "same-timestamp truncation must deterministically keep the higher id")
}

// TestV2OnlyDatastore_DynamicThreshold_EmptySpeciesRejected verifies the empty-key guard:
// a save with an empty species key is rejected by the repository rather than silently
// keying a row on the empty string (#4195).
func TestV2OnlyDatastore_DynamicThreshold_EmptySpeciesRejected(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	err := ds.SaveDynamicThreshold(&datastore.DynamicThreshold{
		SpeciesName:   "",
		Level:         1,
		CurrentValue:  0.7,
		BaseThreshold: 0.8,
		ValidHours:    24,
		ExpiresAt:     time.Now().Add(24 * time.Hour),
	})
	require.Error(t, err, "empty species name must be rejected")

	batchErr := ds.BatchSaveDynamicThresholds([]datastore.DynamicThreshold{{
		SpeciesName:   "",
		Level:         1,
		CurrentValue:  0.7,
		BaseThreshold: 0.8,
		ValidHours:    24,
		ExpiresAt:     time.Now().Add(24 * time.Hour),
	}})
	require.Error(t, batchErr, "empty species name must be rejected in batch save")
}

// TestV2OnlyDatastore_Save_PersistsModelContributions verifies that saving a detection
// via DetectionRepository.Save (and Datastore.Save) persists per-model consensus
// contributions to detection_model_contributions and deduplicates colliding model IDs (#4648).
func TestV2OnlyDatastore_Save_PersistsModelContributions(t *testing.T) {
	t.Parallel()

	ds, cleanup := setupTestDatastore(t)
	defer cleanup()
	ctx := t.Context()

	repo := NewDetectionRepository(ds)

	now := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	result := &detection.Result{
		Timestamp:  now,
		SourceNode: "Large Garage Wall",
		Species: detection.Species{
			ScientificName: "Poecile carolinensis",
			CommonName:     "carolina chickadee",
		},
		Confidence: 0.92,
		Model:      detection.ModelInfo{Name: "BirdNET", Version: "2.4", Variant: "default"},
		ModelContributions: map[string]detection.ResultModelContrib{
			"BirdNET_V2.4": {
				Model:         detection.ModelInfo{Name: "BirdNET", Version: "2.4", Variant: "default"},
				HitCount:      8,
				MaxConfidence: 0.92,
				MinConfidence: 0.55,
				ConfidenceSum: 5.4,
				FirstHitAt:    now,
				LastHitAt:     now.Add(6 * time.Second),
			},
			"BirdNET_V3.0": {
				Model:         detection.ModelInfo{Name: "BirdNET", Version: "3.0", Variant: "EUNA"},
				HitCount:      5,
				MaxConfidence: 0.87,
				MinConfidence: 0.61,
				ConfidenceSum: 3.7,
				FirstHitAt:    now.Add(time.Second),
				LastHitAt:     now.Add(5 * time.Second),
			},
			"Perch_V2": {
				Model:         detection.ModelInfo{Name: "Perch", Version: "2", Variant: "default"},
				HitCount:      3,
				MaxConfidence: 0.84,
			},
			"Bat": {
				Model: detection.ModelInfo{Name: "BatNET", Version: "1", Variant: "default"},
			},
		},
	}

	require.NoError(t, repo.Save(ctx, result, nil))
	require.NotZero(t, result.ID)

	var contribs []entities.DetectionModelContribution
	require.NoError(t, ds.manager.DB().
		Preload("Model").
		Where("detection_id = ?", result.ID).
		Find(&contribs).Error)
	require.Len(t, contribs, 4, "hit models and the zero-hit model must be saved in detection_model_contributions")

	byModel := make(map[string]entities.DetectionModelContribution, len(contribs))
	for _, c := range contribs {
		require.NotNil(t, c.Model)
		key := fmt.Sprintf("%s_%s_%s", c.Model.Name, c.Model.Version, c.Model.Variant)
		byModel[key] = c
	}

	require.Contains(t, byModel, "BirdNET_2.4_default")
	assert.Equal(t, 8, byModel["BirdNET_2.4_default"].HitCount)
	assert.InDelta(t, 0.92, byModel["BirdNET_2.4_default"].MaxConfidence, 1e-9)
	v24 := byModel["BirdNET_2.4_default"]
	require.NotNil(t, v24.MinConfidence)
	require.NotNil(t, v24.ConfidenceSum)
	require.NotNil(t, v24.FirstHitAt)
	require.NotNil(t, v24.LastHitAt)
	assert.InDelta(t, 0.55, *v24.MinConfidence, 1e-9)
	assert.InDelta(t, 5.4, *v24.ConfidenceSum, 1e-9)
	assert.Equal(t, now.UnixMilli(), *v24.FirstHitAt)
	assert.Equal(t, now.Add(6*time.Second).UnixMilli(), *v24.LastHitAt)

	require.Contains(t, byModel, "BirdNET_3.0_EUNA")
	assert.Equal(t, 5, byModel["BirdNET_3.0_EUNA"].HitCount)
	assert.InDelta(t, 0.87, byModel["BirdNET_3.0_EUNA"].MaxConfidence, 1e-9)
	v30 := byModel["BirdNET_3.0_EUNA"]
	require.NotNil(t, v30.MinConfidence)
	require.NotNil(t, v30.ConfidenceSum)
	require.NotNil(t, v30.FirstHitAt)
	require.NotNil(t, v30.LastHitAt)
	assert.InDelta(t, 0.61, *v30.MinConfidence, 1e-9)
	assert.InDelta(t, 3.7, *v30.ConfidenceSum, 1e-9)
	assert.Equal(t, now.Add(time.Second).UnixMilli(), *v30.FirstHitAt)
	assert.Equal(t, now.Add(5*time.Second).UnixMilli(), *v30.LastHitAt)

	require.Contains(t, byModel, "Perch_2_default")
	assert.Equal(t, 3, byModel["Perch_2_default"].HitCount)
	assert.InDelta(t, 0.84, byModel["Perch_2_default"].MaxConfidence, 1e-9)
	perch := byModel["Perch_2_default"]
	assert.Nil(t, perch.MinConfidence, "unknown stats are stored as NULL, not zero")
	assert.Nil(t, perch.ConfidenceSum)
	assert.Nil(t, perch.FirstHitAt)
	assert.Nil(t, perch.LastHitAt)

	require.Contains(t, byModel, "BatNET_1_default")
	bat := byModel["BatNET_1_default"]
	assert.Zero(t, bat.HitCount, "a model active without a hit is stored with a hit count of 0")
	assert.Zero(t, bat.MaxConfidence)
	assert.Nil(t, bat.MinConfidence)
	assert.Nil(t, bat.ConfidenceSum)
	assert.Nil(t, bat.FirstHitAt)
	assert.Nil(t, bat.LastHitAt)

	// Also verify deduplication when two contribution entries resolve to the same AIModel row.
	dupNote := &datastore.Note{
		ScientificName: "Spizella pallida",
		CommonName:     "clay-colored sparrow",
		Date:           "2026-10-17",
		Time:           "12:01:00",
		Confidence:     0.93,
		ModelContributions: map[string]detection.ResultModelContrib{
			"default_a": {
				Model:         detection.ModelInfo{}, // resolves via WithDefaults() to BirdNET 2.4 default
				HitCount:      2,
				MaxConfidence: 0.81,
				MinConfidence: 0.7,
				ConfidenceSum: 1.5,
				FirstHitAt:    now.Add(2 * time.Second),
				LastHitAt:     now.Add(9 * time.Second),
			},
			"default_b": {
				Model:         detection.ModelInfo{Name: "BirdNET", Version: "2.4", Variant: "default"},
				HitCount:      4,
				MaxConfidence: 0.93,
				MinConfidence: 0.6,
				ConfidenceSum: 3.1,
				FirstHitAt:    now.Add(time.Second),
				LastHitAt:     now.Add(4 * time.Second),
			},
		},
	}
	require.NoError(t, ds.Save(dupNote, nil))
	require.NotZero(t, dupNote.ID)

	var dupContribs []entities.DetectionModelContribution
	require.NoError(t, ds.manager.DB().
		Where("detection_id = ?", dupNote.ID).
		Find(&dupContribs).Error)
	require.Len(t, dupContribs, 1, "colliding ModelIDs must be merged into a single row")
	assert.Equal(t, 6, dupContribs[0].HitCount)
	assert.InDelta(t, 0.93, dupContribs[0].MaxConfidence, 1e-9)
	merged := dupContribs[0]
	require.NotNil(t, merged.MinConfidence)
	require.NotNil(t, merged.ConfidenceSum)
	require.NotNil(t, merged.FirstHitAt)
	require.NotNil(t, merged.LastHitAt)
	assert.InDelta(t, 0.6, *merged.MinConfidence, 1e-9, "min of mins")
	assert.InDelta(t, 4.6, *merged.ConfidenceSum, 1e-9, "sum of sums")
	assert.Equal(t, now.Add(time.Second).UnixMilli(), *merged.FirstHitAt, "earliest first hit")
	assert.Equal(t, now.Add(9*time.Second).UnixMilli(), *merged.LastHitAt, "latest last hit")

	// When one side of a collision lacks stats, the merged row has none: a sum
	// over only some of the hits would give a wrong mean.
	partialNote := &datastore.Note{
		ScientificName: "Spizella pusilla",
		CommonName:     "field sparrow",
		Date:           "2026-10-17",
		Time:           "12:02:00",
		Confidence:     0.9,
		ModelContributions: map[string]detection.ResultModelContrib{
			"with_stats": {
				Model:         detection.ModelInfo{},
				HitCount:      2,
				MaxConfidence: 0.8,
				MinConfidence: 0.7,
				ConfidenceSum: 1.5,
				FirstHitAt:    now,
				LastHitAt:     now.Add(time.Second),
			},
			"without_stats": {
				Model:         detection.ModelInfo{Name: "BirdNET", Version: "2.4", Variant: "default"},
				HitCount:      1,
				MaxConfidence: 0.9,
			},
		},
	}
	require.NoError(t, ds.Save(partialNote, nil))

	var partialContribs []entities.DetectionModelContribution
	require.NoError(t, ds.manager.DB().
		Where("detection_id = ?", partialNote.ID).
		Find(&partialContribs).Error)
	require.Len(t, partialContribs, 1)
	assert.Equal(t, 3, partialContribs[0].HitCount)
	assert.Nil(t, partialContribs[0].MinConfidence)
	assert.Nil(t, partialContribs[0].ConfidenceSum)
	assert.Nil(t, partialContribs[0].FirstHitAt)
	assert.Nil(t, partialContribs[0].LastHitAt)

	// A zero-hit entry that resolves to the same model as a hit entry never takes
	// its row: the stored row keeps the hit entry's count and statistics.
	zeroHitNote := &datastore.Note{
		ScientificName: "Spizella breweri",
		CommonName:     "brewer's sparrow",
		Date:           "2026-10-17",
		Time:           "12:03:00",
		Confidence:     0.8,
		ModelContributions: map[string]detection.ResultModelContrib{
			"zero_hit": {Model: detection.ModelInfo{Name: "BirdNET", Version: "2.4", Variant: "default"}},
			"with_hits": {
				Model:         detection.ModelInfo{},
				HitCount:      2,
				MaxConfidence: 0.8,
				MinConfidence: 0.7,
				ConfidenceSum: 1.5,
				FirstHitAt:    now,
				LastHitAt:     now.Add(time.Second),
			},
		},
	}
	require.NoError(t, ds.Save(zeroHitNote, nil))

	var zeroHitContribs []entities.DetectionModelContribution
	require.NoError(t, ds.manager.DB().
		Where("detection_id = ?", zeroHitNote.ID).
		Find(&zeroHitContribs).Error)
	require.Len(t, zeroHitContribs, 1)
	assert.Equal(t, 2, zeroHitContribs[0].HitCount)
	require.NotNil(t, zeroHitContribs[0].ConfidenceSum)
	assert.InDelta(t, 1.5, *zeroHitContribs[0].ConfidenceSum, 1e-9)
}

// zeroHitKeyCount is how many zero-hit entries the order test puts next to its hit
// entry. Each range over the map starts at a random position, so with this many
// entries that resolve to the hit entry's model, a missing hits-first order puts a
// zero-hit entry in front of the hit entry in nearly every call.
const zeroHitKeyCount = 8

// resolveOrderRuns is how many times the order test resolves the same map. Every
// call ranges over the map afresh, so each one draws a new order.
const resolveOrderRuns = 50

// TestResolveModelContributions_HitEntryKeepsItsRowWhateverTheMapOrder pins that a
// zero-hit entry resolving to the same model as a hit entry never takes the row of
// the hit entry or clears its statistics. The hit count alone is the same in both
// orders, so the test checks the statistics, which a zero-hit row in front of the
// hit entry would clear.
func TestResolveModelContributions_HitEntryKeepsItsRowWhateverTheMapOrder(t *testing.T) {
	t.Parallel()

	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	now := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	contribs := map[string]detection.ResultModelContrib{
		"with_hits": {
			Model:         detection.ModelInfo{}, // resolves via WithDefaults() to BirdNET 2.4 default
			HitCount:      2,
			MaxConfidence: 0.8,
			MinConfidence: 0.7,
			ConfidenceSum: 1.5,
			FirstHitAt:    now,
			LastHitAt:     now.Add(time.Second),
		},
	}
	for i := range zeroHitKeyCount {
		contribs[fmt.Sprintf("zero_hit_%d", i)] = detection.ResultModelContrib{
			Model: detection.ModelInfo{Name: "BirdNET", Version: "2.4", Variant: "default"},
		}
	}

	for run := range resolveOrderRuns {
		rows := ds.resolveModelContributions(t.Context(), contribs)
		require.Len(t, rows, 1, "run %d: entries resolving to one model must give one row", run)
		row := rows[0]
		require.Equal(t, 2, row.HitCount, "run %d", run)
		require.NotNil(t, row.ConfidenceSum, "run %d: the hit entry's statistics must survive", run)
		require.NotNil(t, row.MinConfidence, "run %d", run)
		require.NotNil(t, row.FirstHitAt, "run %d", run)
		require.NotNil(t, row.LastHitAt, "run %d", run)
		assert.InDelta(t, 1.5, *row.ConfidenceSum, 1e-9, "run %d", run)
	}
}

// TestV2OnlyDatastore_Save_KeepsDetectionWhenContributionsFail verifies that model
// contributions are best-effort: a failure to persist them must not fail the save
// or roll back the detection (#4648).
func TestV2OnlyDatastore_Save_KeepsDetectionWhenContributionsFail(t *testing.T) {
	t.Parallel()

	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Make every contribution write fail while detections stay writable.
	require.NoError(t, ds.manager.DB().Migrator().DropTable(&entities.DetectionModelContribution{}))

	note := &datastore.Note{
		ScientificName: "Poecile carolinensis",
		CommonName:     "carolina chickadee",
		Date:           "2026-10-17",
		Time:           "12:00:00",
		Confidence:     0.92,
		ModelContributions: map[string]detection.ResultModelContrib{
			"BirdNET_V2.4": {
				Model:         detection.ModelInfo{Name: "BirdNET", Version: "2.4", Variant: "default"},
				HitCount:      8,
				MaxConfidence: 0.92,
			},
		},
	}

	require.NoError(t, ds.Save(note, nil), "a contribution failure must not fail the detection save")
	require.NotZero(t, note.ID, "the detection ID must still be propagated to the note")

	var count int64
	require.NoError(t, ds.manager.DB().Model(&entities.Detection{}).
		Where("id = ?", note.ID).Count(&count).Error)
	assert.Equal(t, int64(1), count, "the detection row must survive a contribution failure")
}

// TestMergeContribution_Stats pins both orders of a merge, which the map-iteration
// order of resolveModelContributions leaves random: stats survive only when both
// sides have them, whichever side arrived first.
func TestMergeContribution_Stats(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	withStats := detection.ResultModelContrib{
		HitCount: 2, MaxConfidence: 0.8, MinConfidence: 0.7, ConfidenceSum: 1.5,
		FirstHitAt: base, LastHitAt: base.Add(time.Second),
	}
	withoutStats := detection.ResultModelContrib{HitCount: 1, MaxConfidence: 0.9}

	assertNoStats := func(t *testing.T, e *entities.DetectionModelContribution) {
		t.Helper()
		assert.Equal(t, 3, e.HitCount)
		assert.InDelta(t, 0.9, e.MaxConfidence, 1e-9)
		assert.Nil(t, e.FirstHitAt)
		assert.Nil(t, e.LastHitAt)
		assert.Nil(t, e.MinConfidence)
		assert.Nil(t, e.ConfidenceSum)
	}

	t.Run("destination has stats, merged entry lacks them", func(t *testing.T) {
		t.Parallel()
		dst := contributionEntity(1, &withStats)
		mergeContribution(dst, &withoutStats)
		assertNoStats(t, dst)
	})
	t.Run("destination lacks stats, merged entry has them", func(t *testing.T) {
		t.Parallel()
		dst := contributionEntity(1, &withoutStats)
		mergeContribution(dst, &withStats)
		assertNoStats(t, dst)
	})
	t.Run("both have stats", func(t *testing.T) {
		t.Parallel()
		other := detection.ResultModelContrib{
			HitCount: 1, MaxConfidence: 0.6, MinConfidence: 0.6, ConfidenceSum: 0.6,
			FirstHitAt: base.Add(-time.Second), LastHitAt: base.Add(5 * time.Second),
		}
		dst := contributionEntity(1, &withStats)
		mergeContribution(dst, &other)
		require.NotNil(t, dst.FirstHitAt)
		require.NotNil(t, dst.LastHitAt)
		require.NotNil(t, dst.MinConfidence)
		require.NotNil(t, dst.ConfidenceSum)
		assert.Equal(t, base.Add(-time.Second).UnixMilli(), *dst.FirstHitAt)
		assert.Equal(t, base.Add(5*time.Second).UnixMilli(), *dst.LastHitAt)
		assert.InDelta(t, 0.6, *dst.MinConfidence, 1e-9)
		assert.InDelta(t, 2.1, *dst.ConfidenceSum, 1e-9)
	})
}
