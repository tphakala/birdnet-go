package repository

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
)

// TestGetNewSpecies_ExcludesFalsePositives guards the "New Species Detected" chart against counting
// species whose detections were all reviewed as false positives, and against a species' lifetime
// first-seen being pinned to a false-positive detection.
func TestGetNewSpecies_ExcludesFalsePositives(t *testing.T) {
	db := setupInsightsTestDB(t)
	repo := NewDetectionRepository(db, nil, false, false)
	ctx := t.Context()

	withFP := seedLabel(t, db, "Parus major")
	allFP := seedLabel(t, db, "Turdus merula")

	// Parus major's earliest detection is a false positive: first-seen must skip it for the next real one.
	fpID := seedDetection(t, db, withFP, 1000, 0.6)
	seedFalsePositiveReview(t, db, fpID)
	seedDetection(t, db, withFP, 1800, 0.9)

	// Turdus merula has only a false-positive detection: it is not a newly detected species.
	allFPID := seedDetection(t, db, allFP, 1200, 0.5)
	seedFalsePositiveReview(t, db, allFPID)

	got, err := repo.GetNewSpecies(ctx, 500, 5000, 100, 0)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "Parus major", got[0].ScientificName)
	assert.Equal(t, int64(1800), got[0].FirstDetected)
}

// TestGetNewSpecies_FalsePositiveBeforeWindowDoesNotHideNewSpecies checks the exclusion is applied
// when computing the lifetime first-seen, not only within the window. A false positive predating the
// window must not count as prior history: the species is genuinely new and must still be reported.
// This is the inverse failure of the reported bug — the old query hid real new species this way.
func TestGetNewSpecies_FalsePositiveBeforeWindowDoesNotHideNewSpecies(t *testing.T) {
	db := setupInsightsTestDB(t)
	repo := NewDetectionRepository(db, nil, false, false)
	ctx := t.Context()

	label := seedLabel(t, db, "Parus major")
	fpID := seedDetection(t, db, label, 100, 0.6) // false positive before the window
	seedFalsePositiveReview(t, db, fpID)
	seedDetection(t, db, label, 1000, 0.8) // first real detection, inside the window

	got, err := repo.GetNewSpecies(ctx, 500, 5000, 100, 0)
	require.NoError(t, err)
	require.Len(t, got, 1, "a species whose only prior detection was a false positive is still new")
	assert.Equal(t, "Parus major", got[0].ScientificName)
	assert.Equal(t, int64(1000), got[0].FirstDetected)
}

// TestGetNewSpecies_RealDetectionBeforeWindowIsNotNew guards the window bound itself while the
// false-positive filter moves around it: genuine prior history still disqualifies a species.
func TestGetNewSpecies_RealDetectionBeforeWindowIsNotNew(t *testing.T) {
	db := setupInsightsTestDB(t)
	repo := NewDetectionRepository(db, nil, false, false)
	ctx := t.Context()

	label := seedLabel(t, db, "Parus major")
	seedDetection(t, db, label, 100, 0.9) // real detection before the window
	seedDetection(t, db, label, 1000, 0.8)

	got, err := repo.GetNewSpecies(ctx, 500, 5000, 100, 0)
	require.NoError(t, err)
	assert.Empty(t, got, "species first detected before the window is not new")
}

// TestGetNewSpecies_CountInPeriod pins count_in_period to the number of detections of the
// species inside the queried window, excluding false positives and detections after the window.
// The field was declared and always reported as zero.
func TestGetNewSpecies_CountInPeriod(t *testing.T) {
	db := setupInsightsTestDB(t)
	repo := NewDetectionRepository(db, nil, false, false)
	ctx := t.Context()

	label := seedLabel(t, db, "Megascops asio")
	seedDetection(t, db, label, 600, 0.7)          // first ever, inside the window
	seedDetection(t, db, label, 900, 0.8)          // inside
	fpID := seedDetection(t, db, label, 1200, 0.6) // inside but reviewed away
	seedFalsePositiveReview(t, db, fpID)
	seedDetection(t, db, label, 5000, 0.9) // exactly at the end: the window is [start, end)
	seedDetection(t, db, label, 9000, 0.9) // after the window

	got, err := repo.GetNewSpecies(ctx, 500, 5000, 100, 0)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "Megascops asio", got[0].ScientificName)
	assert.Equal(t, int64(600), got[0].FirstDetected)
	assert.Equal(t, 2, got[0].CountInPeriod)
}

// seedDetectionWithBegin creates a detection for a model with an explicit capture begin time in
// Unix milliseconds, or none when beginMillis is nil.
func seedDetectionWithBegin(t *testing.T, db *gorm.DB, labelID, modelID uint, detectedAt int64, confidence float64, beginMillis *int64) uint {
	t.Helper()
	det := entities.Detection{
		LabelID:    labelID,
		ModelID:    modelID,
		DetectedAt: detectedAt,
		Confidence: confidence,
		BeginTime:  beginMillis,
	}
	require.NoError(t, db.Create(&det).Error)
	return det.ID
}

// TestGetNewSpecies_FirstBeginTimeIsEarliestNonZeroAcrossLabels pins FirstBeginTime to the earliest
// non-zero capture begin time among the species' non-false-positive detections, across every model's
// label for it. A zero or missing begin time means "unknown" and is skipped, as is a false positive
// even when it carries the earliest begin time.
func TestGetNewSpecies_FirstBeginTimeIsEarliestNonZeroAcrossLabels(t *testing.T) {
	db := setupInsightsTestDBMultiModel(t)
	repo := NewDetectionRepository(db, nil, false, false)
	ctx := t.Context()

	birdnetLabel := seedLabelForModel(t, db, "Sitta carolinensis", 1)
	perchLabel := seedLabelForModel(t, db, "Sitta carolinensis", 2)
	ms := func(v int64) *int64 { return &v }

	seedDetectionWithBegin(t, db, birdnetLabel, 1, 1000, 0.7, ms(0))         // zero: unknown, skipped
	seedDetectionWithBegin(t, db, birdnetLabel, 1, 1100, 0.7, nil)           // missing: skipped
	seedDetectionWithBegin(t, db, birdnetLabel, 1, 1200, 0.7, ms(1_150_000)) // later than the Perch one
	seedDetectionWithBegin(t, db, perchLabel, 2, 1300, 0.8, ms(1_120_000))   // earliest real begin time
	fpID := seedDetectionWithBegin(t, db, birdnetLabel, 1, 1400, 0.6, ms(1_010_000))
	seedFalsePositiveReview(t, db, fpID) // earliest begin time of all, but reviewed away

	got, err := repo.GetNewSpecies(ctx, 500, 5000, 100, 0)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, int64(1000), got[0].FirstDetected)
	assert.Equal(t, int64(1_120_000), got[0].FirstBeginTime)
}

// TestGetNewSpecies_SpeciesAcrossModelLabels checks a species with one label per model is reported
// once: the lifetime span and count_in_period cover every label, false positives are skipped at both
// ends of the span, and the representative first detection is chosen among the non-false-positive
// detections at the first timestamp (lowest label ID, lowest detection ID, highest confidence).
func TestGetNewSpecies_SpeciesAcrossModelLabels(t *testing.T) {
	db := setupInsightsTestDBMultiModel(t)
	repo := NewDetectionRepository(db, nil, false, false)
	ctx := t.Context()

	birdnetLabel := seedLabelForModel(t, db, "Poecile carolinensis", 1)
	perchLabel := seedLabelForModel(t, db, "Poecile carolinensis", 2)
	require.Less(t, birdnetLabel, perchLabel)

	// Three detections share the first timestamp. The false positive has the lowest ID and the
	// highest confidence, so it would win both aggregates if it were not excluded.
	fpFirstID := seedDetectionForModel(t, db, birdnetLabel, 1, 1000, 0.95)
	seedFalsePositiveReview(t, db, fpFirstID)
	perchFirstID := seedDetectionForModel(t, db, perchLabel, 2, 1000, 0.5)
	seedDetectionForModel(t, db, birdnetLabel, 1, 1000, 0.7)

	seedDetectionForModel(t, db, perchLabel, 2, 3000, 0.8) // last real detection
	fpLastID := seedDetectionForModel(t, db, birdnetLabel, 1, 4000, 0.9)
	seedFalsePositiveReview(t, db, fpLastID) // later, but reviewed away

	got, err := repo.GetNewSpecies(ctx, 500, 5000, 100, 0)
	require.NoError(t, err)
	require.Len(t, got, 1, "one row per species, not per label")
	assert.Equal(t, "Poecile carolinensis", got[0].ScientificName)
	assert.Equal(t, int64(1000), got[0].FirstDetected)
	assert.Equal(t, int64(3000), got[0].LastDetected)
	assert.Equal(t, birdnetLabel, got[0].LabelID)
	assert.Equal(t, perchFirstID, got[0].DetectionID)
	assert.InDelta(t, 0.7, got[0].Confidence, 1e-9)
	assert.Equal(t, 3, got[0].CountInPeriod)
}
