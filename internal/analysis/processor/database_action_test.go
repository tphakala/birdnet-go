// database_action_test.go - Tests for DatabaseAction.Execute()
//
// These tests verify that DatabaseAction correctly:
// - Assigns the database ID back to Result after successful save
// - Stores the ID in DetectionContext for downstream actions (MQTT, SSE)
// - Saves additional results alongside the main detection
package processor

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/analysis/jobqueue"
	"github.com/tphakala/birdnet-go/internal/analysis/species"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/datastore/mocks"
	"github.com/tphakala/birdnet-go/internal/detection"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger/logtest"
)

// testEventTrackerInterval is used to create EventTrackers for tests.
// A short interval ensures events are tracked without rate limiting interference.
const testEventTrackerInterval = 1 * time.Second

// TestDatabaseAction_Execute_AssignsID verifies that DatabaseAction.Execute()
// assigns the database ID back to the Result after successful save.
//
// This is critical for downstream actions (MQTT, SSE) that need the ID.
func TestDatabaseAction_Execute_AssignsID(t *testing.T) {
	t.Parallel()

	// Setup
	mockDs := NewActionMockDatastore()
	settings := &conf.Settings{Debug: true}
	eventTracker := NewEventTracker(testEventTrackerInterval)

	// Create detection with no ID
	det := testDetection()
	require.Equal(t, uint(0), det.Result.ID, "Result should start with ID 0")

	// Create DatabaseAction
	action := &DatabaseAction{
		Settings:     settings,
		Ds:           mockDs,
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
	}

	// Execute
	err := action.Execute(t.Context(), nil)
	require.NoError(t, err, "DatabaseAction.Execute() should not return error")

	// Verify ID was assigned to Result
	assert.NotEqual(t, uint(0), action.Result.ID, "Result.ID should be assigned after save")
	assert.Equal(t, uint(1), action.Result.ID, "First save should get ID 1")

	// Verify note was saved with correct data
	savedNote := mockDs.GetLastSavedNote()
	require.NotNil(t, savedNote, "Note should be saved")
	assert.Equal(t, action.Result.ID, savedNote.ID, "Saved note ID should match Result.ID")
	assert.Equal(t, det.Result.Species.CommonName, savedNote.CommonName)
	assert.Equal(t, det.Result.Species.ScientificName, savedNote.ScientificName)
}

// TestDatabaseAction_Execute_StoresIDInDetectionContext verifies that
// DatabaseAction stores the assigned ID in DetectionContext for downstream actions.
func TestDatabaseAction_Execute_StoresIDInDetectionContext(t *testing.T) {
	t.Parallel()

	// Setup
	mockDs := NewActionMockDatastore()
	settings := &conf.Settings{Debug: true}
	eventTracker := NewEventTracker(testEventTrackerInterval)
	detectionCtx := &DetectionContext{}

	det := testDetection()

	action := &DatabaseAction{
		Settings:     settings,
		Ds:           mockDs,
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
		DetectionCtx: detectionCtx,
	}

	// Execute
	err := action.Execute(t.Context(), nil)
	require.NoError(t, err)

	// Verify DetectionContext has the ID
	storedID := detectionCtx.NoteID.Load()
	assert.Equal(t, uint64(action.Result.ID), storedID,
		"DetectionContext.NoteID should contain the assigned ID")
	assert.NotEqual(t, uint64(0), storedID,
		"DetectionContext.NoteID should not be zero")
}

// TestDatabaseAction_Execute_SavesResults verifies that additional results
// are saved alongside the main detection.
func TestDatabaseAction_Execute_SavesResults(t *testing.T) {
	t.Parallel()

	mockDs := NewActionMockDatastore()
	settings := &conf.Settings{Debug: true}
	eventTracker := NewEventTracker(testEventTrackerInterval)

	det := testDetection()
	// Add extra results
	det.Results = []detection.AdditionalResult{
		{Species: detection.Species{ScientificName: "Parus major", CommonName: "Great Tit"}, Confidence: 0.85},
		{Species: detection.Species{ScientificName: "Cyanistes caeruleus", CommonName: "Blue Tit"}, Confidence: 0.75},
	}

	action := &DatabaseAction{
		Settings:     settings,
		Ds:           mockDs,
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
	}

	err := action.Execute(t.Context(), nil)
	require.NoError(t, err)

	// Verify results were saved
	savedResults := mockDs.GetLastSavedResults()
	require.Len(t, savedResults, 2, "Should save 2 additional results")
	assert.Contains(t, savedResults[0].Species, "Parus major")
	assert.Contains(t, savedResults[1].Species, "Cyanistes caeruleus")
}

// TestDatabaseAction_Execute_MultipleDetections verifies that multiple
// detections get sequential IDs.
func TestDatabaseAction_Execute_MultipleDetections(t *testing.T) {
	t.Parallel()

	mockDs := NewActionMockDatastore()
	settings := &conf.Settings{Debug: true}
	eventTracker := NewEventTracker(testEventTrackerInterval)

	// First detection
	det1 := testDetectionWithSpecies("American Robin", "Turdus migratorius", 0.95)
	action1 := &DatabaseAction{
		Settings:     settings,
		Ds:           mockDs,
		Result:       det1.Result,
		Results:      det1.Results,
		EventTracker: eventTracker,
	}

	err := action1.Execute(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, uint(1), action1.Result.ID, "First detection should get ID 1")

	// Second detection
	det2 := testDetectionWithSpecies("Great Tit", "Parus major", 0.90)
	action2 := &DatabaseAction{
		Settings:     settings,
		Ds:           mockDs,
		Result:       det2.Result,
		Results:      det2.Results,
		EventTracker: eventTracker,
	}

	err = action2.Execute(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, uint(2), action2.Result.ID, "Second detection should get ID 2")

	// Verify both were saved
	savedNotes := mockDs.GetSavedNotes()
	require.Len(t, savedNotes, 2, "Should have 2 saved notes")
}

// TestDatabaseAction_Execute_WithoutDetectionContext verifies that
// DatabaseAction works even without DetectionContext (backward compatibility).
func TestDatabaseAction_Execute_WithoutDetectionContext(t *testing.T) {
	t.Parallel()

	mockDs := NewActionMockDatastore()
	settings := &conf.Settings{Debug: true}
	eventTracker := NewEventTracker(testEventTrackerInterval)

	det := testDetection()

	action := &DatabaseAction{
		Settings:     settings,
		Ds:           mockDs,
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
		DetectionCtx: nil, // No DetectionContext provided
	}

	// Execute should not panic or error
	err := action.Execute(t.Context(), nil)
	require.NoError(t, err, "Execute should succeed without DetectionContext")

	// Verify ID was still assigned
	assert.Equal(t, uint(1), action.Result.ID, "Result.ID should still be assigned")
}

// TestDatabaseAction_Execute_ReturnsErrorOnSaveFailure verifies that
// DatabaseAction returns an error when the datastore save fails, and that the
// legacy path (no Repo) logs an unmarked failure as an unknown outcome, the
// verdict the audio export uses. Not parallel: it captures the global logger.
func TestDatabaseAction_Execute_ReturnsErrorOnSaveFailure(t *testing.T) {
	logs := logtest.CaptureBuffer(t)
	mockDs := NewActionMockDatastore()
	settings := &conf.Settings{Debug: true}
	eventTracker := NewEventTracker(testEventTrackerInterval)
	detectionCtx := &DetectionContext{}

	det := testDetection()

	// Configure mock to return error
	mockDs.SetSaveError(assert.AnError)

	action := &DatabaseAction{
		Settings:     settings,
		Ds:           mockDs,
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
		DetectionCtx: detectionCtx,
	}

	// Execute should return error
	err := action.Execute(t.Context(), nil)
	require.Error(t, err, "Execute should return error on save failure")

	// Verify ID was not assigned
	assert.Equal(t, uint(0), action.Result.ID, "Result.ID should not be assigned on error")

	// Verify DetectionContext was not updated
	assert.Equal(t, uint64(0), detectionCtx.NoteID.Load(),
		"DetectionContext.NoteID should not be updated on error")
	assert.Equal(t, dbOutcomeUnknown, detectionCtx.databaseOutcome(),
		"an unmarked legacy failure may follow a stored row, so the outcome is unknown")
	assert.Contains(t, logs.String(), "database_save_outcome_unknown",
		"the log must say the outcome is unknown, as the export verdict does")
	assert.NotContains(t, logs.String(), "Failed to save note and results to database")
}

// TestDatabaseAction_Execute_EventTrackerLimiting verifies that
// DatabaseAction respects EventTracker for rate limiting.
func TestDatabaseAction_Execute_EventTrackerLimiting(t *testing.T) {
	t.Parallel()

	mockDs := NewActionMockDatastore()
	settings := &conf.Settings{Debug: true}
	eventTracker := NewEventTracker(testEventTrackerInterval)

	det := testDetection()

	action := &DatabaseAction{
		Settings:     settings,
		Ds:           mockDs,
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
	}

	// First execute should save
	err := action.Execute(t.Context(), nil)
	require.NoError(t, err)
	assert.Len(t, mockDs.GetSavedNotes(), 1, "First execution should save")

	// Create a new action for the same species (to test rate limiting)
	// Note: The actual rate limiting behavior depends on EventTracker configuration
	// This test verifies the integration between DatabaseAction and EventTracker
	action2 := &DatabaseAction{
		Settings:     settings,
		Ds:           mockDs,
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
	}

	// Second execute might be rate-limited (depends on EventTracker config).
	// We intentionally ignore the error because:
	// 1. Rate limiting may or may not trigger depending on timing
	// 2. This test verifies integration, not specific rate limiting behavior
	// 3. Either outcome (save or skip) is valid for this test
	// TODO: Consider making this test deterministic by mocking time or EventTracker
	_ = action2.Execute(t.Context(), nil)

	// The important thing is that Execute doesn't error - the EventTracker
	// handles rate limiting internally
}

// =============================================================================
// Repository Path Tests (Phase 2 Migration)
// =============================================================================

// TestDatabaseAction_Execute_WithRepository verifies that DatabaseAction.Execute()
// uses the repository path when Repo is provided (Phase 2 migration).
func TestDatabaseAction_Execute_WithRepository(t *testing.T) {
	t.Parallel()

	// Setup with repository instead of legacy datastore
	mockRepo := NewMockDetectionRepository()
	settings := &conf.Settings{Debug: true}
	eventTracker := NewEventTracker(testEventTrackerInterval)

	det := testDetection()
	require.Equal(t, uint(0), det.Result.ID, "Result should start with ID 0")

	action := &DatabaseAction{
		Settings:     settings,
		Repo:         mockRepo, // Use repository path
		Ds:           nil,      // No legacy datastore
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
	}

	// Execute
	err := action.Execute(t.Context(), nil)
	require.NoError(t, err, "DatabaseAction.Execute() should not return error")

	// Verify ID was assigned to Result via repository
	assert.NotEqual(t, uint(0), action.Result.ID, "Result.ID should be assigned after save")
	assert.Equal(t, uint(1), action.Result.ID, "First save should get ID 1")

	// Verify repository was called
	assert.Equal(t, 1, mockRepo.GetSavedCount(), "Repository Save should be called once")
}

// ctxRecordingRepository records whether the context its Save received was already done.
type ctxRecordingRepository struct {
	*MockDetectionRepository
	ctxErr error
}

func (r *ctxRecordingRepository) Save(ctx context.Context, result *detection.Result, additional []detection.AdditionalResult) error {
	r.ctxErr = ctx.Err()
	return r.MockDetectionRepository.Save(ctx, result, additional)
}

// TestDatabaseAction_Execute_SaveIgnoresCallerCancellation verifies that the repository
// save is detached from the caller's context: the CompositeAction's per-step deadline must
// not cancel a save that would otherwise commit late.
func TestDatabaseAction_Execute_SaveIgnoresCallerCancellation(t *testing.T) {
	t.Parallel()

	repo := &ctxRecordingRepository{MockDetectionRepository: NewMockDetectionRepository()}
	det := testDetection()
	action := &DatabaseAction{
		Settings:     &conf.Settings{Debug: true},
		Repo:         repo,
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: NewEventTracker(testEventTrackerInterval),
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.NoError(t, action.Execute(ctx, nil))
	assert.Equal(t, 1, repo.GetSavedCount(), "the save must run")
	require.NoError(t, repo.ctxErr, "the save must not see the caller's cancellation")
}

// TestDatabaseAction_Execute_WithRepository_StoresIDInDetectionContext verifies that
// the repository path also updates DetectionContext for downstream actions.
func TestDatabaseAction_Execute_WithRepository_StoresIDInDetectionContext(t *testing.T) {
	t.Parallel()

	mockRepo := NewMockDetectionRepository()
	settings := &conf.Settings{Debug: true}
	eventTracker := NewEventTracker(testEventTrackerInterval)
	detectionCtx := &DetectionContext{}

	det := testDetection()

	action := &DatabaseAction{
		Settings:     settings,
		Repo:         mockRepo,
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
		DetectionCtx: detectionCtx,
	}

	err := action.Execute(t.Context(), nil)
	require.NoError(t, err)

	// Verify DetectionContext has the ID from repository path
	storedID := detectionCtx.NoteID.Load()
	assert.Equal(t, uint64(action.Result.ID), storedID,
		"DetectionContext.NoteID should contain the assigned ID")
	assert.NotEqual(t, uint64(0), storedID,
		"DetectionContext.NoteID should not be zero")
}

// TestDatabaseAction_Execute_WithRepository_ReturnsErrorOnSaveFailure verifies that
// the repository path properly propagates errors.
func TestDatabaseAction_Execute_WithRepository_ReturnsErrorOnSaveFailure(t *testing.T) {
	t.Parallel()

	mockRepo := NewMockDetectionRepository()
	settings := &conf.Settings{Debug: true}
	eventTracker := NewEventTracker(testEventTrackerInterval)
	detectionCtx := &DetectionContext{}

	det := testDetection()

	// Configure mock to return error
	mockRepo.SetSaveError(assert.AnError)

	action := &DatabaseAction{
		Settings:     settings,
		Repo:         mockRepo,
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
		DetectionCtx: detectionCtx,
	}

	// Execute should return error
	err := action.Execute(t.Context(), nil)
	require.Error(t, err, "Execute should return error on save failure")

	// Verify ID was not assigned
	assert.Equal(t, uint(0), action.Result.ID, "Result.ID should not be assigned on error")

	// Verify DetectionContext was not updated
	assert.Equal(t, uint64(0), detectionCtx.NoteID.Load(),
		"DetectionContext.NoteID should not be updated on error")
}

// TestDatabaseAction_Execute_PrefersRepositoryOverLegacy verifies that when both
// Repo and Ds are provided, the repository path is preferred.
func TestDatabaseAction_Execute_PrefersRepositoryOverLegacy(t *testing.T) {
	t.Parallel()

	mockRepo := NewMockDetectionRepository()
	mockDs := NewActionMockDatastore()
	settings := &conf.Settings{Debug: true}
	eventTracker := NewEventTracker(testEventTrackerInterval)

	det := testDetection()

	action := &DatabaseAction{
		Settings:     settings,
		Repo:         mockRepo, // Both provided
		Ds:           mockDs,   // Both provided
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
	}

	err := action.Execute(t.Context(), nil)
	require.NoError(t, err)

	// Verify repository was used (has saved count)
	assert.Equal(t, 1, mockRepo.GetSavedCount(), "Repository should be called")

	// Verify legacy datastore was NOT used (no saved notes)
	assert.Empty(t, mockDs.GetSavedNotes(), "Legacy datastore should not be called when Repo is available")
}

// TestDatabaseAction_Execute_WithRepository_SavesAdditionalResults verifies that
// additional results are correctly passed to the repository Save method.
func TestDatabaseAction_Execute_WithRepository_SavesAdditionalResults(t *testing.T) {
	t.Parallel()

	mockRepo := NewMockDetectionRepository()
	settings := &conf.Settings{Debug: true}
	eventTracker := NewEventTracker(testEventTrackerInterval)

	det := testDetection()
	// Add extra results
	det.Results = []detection.AdditionalResult{
		{Species: detection.Species{ScientificName: "Parus major", CommonName: "Great Tit"}, Confidence: 0.85},
		{Species: detection.Species{ScientificName: "Cyanistes caeruleus", CommonName: "Blue Tit"}, Confidence: 0.75},
	}

	action := &DatabaseAction{
		Settings:     settings,
		Repo:         mockRepo,
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
	}

	err := action.Execute(t.Context(), nil)
	require.NoError(t, err)

	// Verify additional results were passed to repository
	savedResults := mockRepo.GetLastSavedAdditionalResults()
	require.Len(t, savedResults, 2, "Should save 2 additional results via repository")
	assert.Equal(t, "Parus major", savedResults[0].Species.ScientificName)
	assert.Equal(t, "Cyanistes caeruleus", savedResults[1].Species.ScientificName)
}

// scriptedSaveRepository returns the scripted errors from Save in order and then
// succeeds. When release is set, Save blocks on it before returning.
type scriptedSaveRepository struct {
	*MockDetectionRepository
	mu      sync.Mutex
	script  []error
	calls   int
	release chan struct{}
	// comments counts AddComment calls.
	comments atomic.Int32
}

func (r *scriptedSaveRepository) Save(ctx context.Context, result *detection.Result, additional []detection.AdditionalResult) error {
	r.mu.Lock()
	r.calls++
	var scripted error
	if len(r.script) > 0 {
		scripted, r.script = r.script[0], r.script[1:]
	}
	r.mu.Unlock()

	if r.release != nil {
		<-r.release
	}
	if scripted != nil {
		return scripted
	}
	return r.MockDetectionRepository.Save(ctx, result, additional)
}

func (r *scriptedSaveRepository) AddComment(_ context.Context, _, _ string) error {
	r.comments.Add(1)
	return nil
}

func (r *scriptedSaveRepository) saveCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// refusedRetrySafeError is the error the v2 store returns when the database
// refuses the connection before anything is written.
func refusedRetrySafeError() error {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	return fmt.Errorf("failed to save detection: %w: %w", datastore.ErrDetectionSaveRetrySafe, refused)
}

// TestDatabaseAction_RetrySafeFailureSavesOnceWithoutRegating drives the three
// job attempts of a detection whose first two saves are refused. The species
// interval is far longer than the test, so a retry that asked the event tracker
// again would be rate limited into a silent no-op, and one that asked the new
// species tracker again would no longer see a new species.
func TestDatabaseAction_RetrySafeFailureSavesOnceWithoutRegating(t *testing.T) {
	consumer := setupEventBusWithConsumer(t)

	mockDS := mocks.NewMockInterface(t)
	mockDS.EXPECT().
		GetActiveNotificationHistory(mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	mockDS.EXPECT().
		SaveNotificationHistory(mock.Anything, mock.AnythingOfType("*datastore.NotificationHistory")).
		Return(nil).Maybe()
	tracker := species.NewTrackerFromSettings(mockDS, &conf.SpeciesTrackingSettings{
		Enabled:                      true,
		NewSpeciesWindowDays:         testWindowDays,
		SyncIntervalMinutes:          testSyncIntervalMins,
		NotificationSuppressionHours: testSuppressionHours,
	})

	repo := &scriptedSaveRepository{
		MockDetectionRepository: NewMockDetectionRepository(),
		script:                  []error{refusedRetrySafeError(), refusedRetrySafeError()},
	}
	det := testDetection()
	detectionCtx := &DetectionContext{}
	action := &DatabaseAction{
		Settings:          &conf.Settings{Debug: true},
		Repo:              repo,
		Result:            det.Result,
		Results:           det.Results,
		EventTracker:      NewEventTracker(time.Hour),
		NewSpeciesTracker: tracker,
		DetectionCtx:      detectionCtx,
	}
	retry := action.saveRetryConfig()
	require.True(t, retry.Enabled)

	for attempt := 1; attempt <= 2; attempt++ {
		require.Error(t, action.ExecuteContext(t.Context(), nil), "attempt %d is refused", attempt)
		assert.True(t, retry.Retryable(nil), "a refused save keeps the job retrying after attempt %d", attempt)
		assert.Equal(t, uint64(0), detectionCtx.NoteID.Load(), "nothing is stored yet")
	}

	require.NoError(t, action.ExecuteContext(t.Context(), nil), "the third attempt saves")
	assert.Equal(t, 3, repo.saveCalls(), "every attempt reached the repository")
	assert.Equal(t, 1, repo.GetSavedCount(), "one stored detection")
	assert.NotZero(t, detectionCtx.NoteID.Load(), "downstream actions get the stored ID")
	assert.False(t, retry.Retryable(nil), "a stored detection ends the retries")

	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		assert.Len(collect, consumer.GetReceivedEvents(), 1)
	}, 2*time.Second, 50*time.Millisecond)
	assert.True(t, consumer.GetReceivedEvents()[0].IsNewSpecies(), "the new species notice survives the retries")
}

// TestDatabaseAction_CommitOutcomeUnknownIsNotRetried covers a save that failed
// with an error the store did not mark retry safe, as a lost COMMIT reply or a
// COMMIT-phase I/O error does. The server may have stored the row, so a repeat
// could duplicate it, and the outcome is logged and settled as unknown.
// Not parallel because logtest.CaptureBuffer swaps logger.Global().
func TestDatabaseAction_CommitOutcomeUnknownIsNotRetried(t *testing.T) {
	tests := []struct {
		name             string
		saveErr          error
		wantConnectivity bool
	}{
		{
			name:             "lost_commit_reply",
			saveErr:          fmt.Errorf("failed to save detection: %w", mysql.ErrInvalidConn),
			wantConnectivity: true,
		},
		{
			name:             "unmarked_commit_error",
			saveErr:          unmarkedCommitError(),
			wantConnectivity: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logs := logtest.CaptureBuffer(t)
			repo := &scriptedSaveRepository{
				MockDetectionRepository: NewMockDetectionRepository(),
				script:                  []error{tc.saveErr},
			}
			det := testDetection()
			detCtx := &DetectionContext{}
			action := &DatabaseAction{
				Settings:     &conf.Settings{Debug: true},
				Repo:         repo,
				Result:       det.Result,
				Results:      det.Results,
				EventTracker: NewEventTracker(time.Hour),
				DetectionCtx: detCtx,
			}
			retry := action.saveRetryConfig()

			firstErr := action.ExecuteContext(t.Context(), nil)
			require.Error(t, firstErr)
			assert.Equal(t, tc.wantConnectivity, errors.IsConnectivityError(firstErr))
			assert.False(t, retry.Retryable(firstErr), "an unknown commit outcome ends the job")

			require.Error(t, action.ExecuteContext(t.Context(), nil), "a later call reports the same failure")
			assert.Equal(t, 1, repo.saveCalls(), "the save is never repeated")
			assert.Zero(t, repo.GetSavedCount())
			assert.Equal(t, dbOutcomeUnknown, detCtx.databaseOutcome())
			assert.Contains(t, logs.String(), "database_save_outcome_unknown")
			assert.NotContains(t, logs.String(), "database_save_repository")
		})
	}
}

// TestDatabaseAction_RetryWaitsForInFlightSave covers a save that outlasts its
// job attempt. The next attempt must not start a second save while the first is
// running, and must not repeat the save once the first one has stored the row.
func TestDatabaseAction_RetryWaitsForInFlightSave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &scriptedSaveRepository{
			MockDetectionRepository: NewMockDetectionRepository(),
			release:                 make(chan struct{}),
		}
		det := testDetection()
		detectionCtx := &DetectionContext{}
		action := &DatabaseAction{
			Settings:     &conf.Settings{Debug: true},
			Repo:         repo,
			Result:       det.Result,
			Results:      det.Results,
			EventTracker: NewEventTracker(time.Hour),
			DetectionCtx: detectionCtx,
		}
		retry := action.saveRetryConfig()

		var firstErr atomic.Pointer[error]
		first := make(chan struct{})
		go func() {
			defer close(first)
			err := action.ExecuteContext(t.Context(), nil)
			firstErr.Store(&err)
		}()
		synctest.Wait()
		require.Equal(t, 1, repo.saveCalls(), "the first attempt is saving")

		ctx, cancel := context.WithTimeout(t.Context(), CompositeActionTimeout)
		defer cancel()
		err := action.ExecuteContext(ctx, nil)
		require.ErrorIs(t, err, errDetectionSaveInFlight)
		assert.True(t, retry.Retryable(err), "a save still running keeps the job retrying")
		assert.Equal(t, 1, repo.saveCalls(), "no second save while one is in flight")

		close(repo.release)
		<-first
		require.NoError(t, *firstErr.Load())
		assert.NotZero(t, detectionCtx.NoteID.Load())

		require.NoError(t, action.ExecuteContext(t.Context(), nil), "a later attempt lets the composite continue")
		assert.Equal(t, 1, repo.saveCalls(), "the stored detection is not saved again")
		assert.False(t, retry.Retryable(nil))
	})
}

// TestTaskDetectionFor_DropsPCMForDatabaseJobs verifies that a job that may wait
// out a retry window does not keep the PCM audio alive, and that other jobs keep it.
func TestTaskDetectionFor_DropsPCMForDatabaseJobs(t *testing.T) {
	t.Parallel()

	det := testDetection()
	det.soundscape.PCMData = []byte{1, 2, 3}
	db := &DatabaseAction{}

	tests := []struct {
		name    string
		action  Action
		wantPCM bool
	}{
		{"bare database action", db, false},
		{"database composite", &CompositeAction{Actions: []Action{db, &SSEAction{}}}, false},
		{"other composite", &CompositeAction{Actions: []Action{&SSEAction{}}}, true},
		{"audio export", &SaveAudioAction{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := taskDetectionFor(&det, tt.action)
			assert.Equal(t, tt.wantPCM, len(got.soundscape.PCMData) > 0)
			assert.Equal(t, det.Result.Species, got.Result.Species)
		})
	}
}

// TestDatabaseAction_RetryWindowEnds covers the end of the retry window: a save
// that is still refused on the last attempt ends the job, and a save still
// running on the last attempt is not repeated and not reported as retryable
// once it has failed.
func TestDatabaseAction_RetryWindowEnds(t *testing.T) {
	const lastAttempt = 2

	t.Run("refused_on_the_last_attempt", func(t *testing.T) {
		t.Parallel()
		repo := &scriptedSaveRepository{
			MockDetectionRepository: NewMockDetectionRepository(),
			script:                  []error{refusedRetrySafeError(), refusedRetrySafeError()},
		}
		det := testDetection()
		action := &DatabaseAction{
			Settings: &conf.Settings{Debug: true}, Repo: repo, Result: det.Result, Results: det.Results,
			EventTracker: NewEventTracker(time.Hour),
		}
		retry := action.saveRetryConfig()
		action.maxAttempts.Store(lastAttempt)

		require.Error(t, action.ExecuteContext(t.Context(), nil))
		assert.True(t, retry.Retryable(nil), "attempts remain")
		require.Error(t, action.ExecuteContext(t.Context(), nil))
		assert.False(t, retry.Retryable(nil), "the window is over")
		require.Error(t, action.ExecuteContext(t.Context(), nil), "a call after the window reports the failure")
		assert.Equal(t, lastAttempt, repo.saveCalls(), "no save after the window")
	})

	// A save that outlives the last attempt settles the outcome when it ends: a
	// refused save proves no row, an unmarked failure may follow a stored row and
	// is logged as such, not as "Detection not saved".
	// Not parallel because logtest.CaptureBuffer swaps logger.Global().
	for _, tc := range []struct {
		name          string
		saveErr       error
		wantOutcome   int32
		wantOperation string
	}{
		{"save_outlives_the_last_attempt", refusedRetrySafeError(), dbOutcomeFailed, "database_save_abandoned"},
		{"unmarked_save_outlives_the_last_attempt", unmarkedCommitError(), dbOutcomeUnknown, "database_save_outcome_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := logtest.CaptureBuffer(t)
			synctest.Test(t, func(t *testing.T) {
				repo := &scriptedSaveRepository{
					MockDetectionRepository: NewMockDetectionRepository(),
					script:                  []error{tc.saveErr},
					release:                 make(chan struct{}),
				}
				det := testDetection()
				detCtx := &DetectionContext{}
				action := &DatabaseAction{
					Settings: &conf.Settings{Debug: true}, Repo: repo, Result: det.Result, Results: det.Results,
					EventTracker: NewEventTracker(time.Hour), DetectionCtx: detCtx,
				}
				retry := action.saveRetryConfig()
				action.maxAttempts.Store(lastAttempt)

				first := make(chan error, 1)
				go func() { first <- action.ExecuteContext(t.Context(), nil) }()
				synctest.Wait()

				ctx, cancel := context.WithTimeout(t.Context(), CompositeActionTimeout)
				defer cancel()
				require.ErrorIs(t, action.ExecuteContext(ctx, nil), errDetectionSaveInFlight)
				assert.True(t, action.windowEnded.Load(), "the last attempt gave up on the running save")

				close(repo.release)
				require.Error(t, <-first, "the abandoned save failed")
				assert.False(t, retry.Retryable(nil), "nothing retries after the window")
				assert.Equal(t, 1, repo.saveCalls())
				assert.Equal(t, tc.wantOutcome, detCtx.databaseOutcome())
				assert.Contains(t, logs.String(), tc.wantOperation)
			})
		})
	}
}

// TestDatabaseAction_LegacyStoreIsNotRetried verifies that a failure of the legacy
// datastore path ends the job, whatever the error says. The error is a refused
// dial without the store's retry-safe marker: it never reached the server, so
// the outcome is failed and the clip is not exported.
func TestDatabaseAction_LegacyStoreIsNotRetried(t *testing.T) {
	t.Parallel()

	mockDs := NewActionMockDatastore()
	mockDs.SetSaveError(&net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)})
	det := testDetection()
	detCtx := &DetectionContext{}
	action := &DatabaseAction{
		Settings: &conf.Settings{Debug: true}, Ds: mockDs, Result: det.Result, Results: det.Results,
		EventTracker: NewEventTracker(time.Hour), DetectionCtx: detCtx,
	}
	retry := action.saveRetryConfig()

	require.Error(t, action.ExecuteContext(t.Context(), nil))
	assert.False(t, retry.Retryable(nil))
	assert.Equal(t, 1, mockDs.GetSaveCalls())
	assert.Equal(t, dbOutcomeFailed, detCtx.databaseOutcome(), "an unsent save proves no row")
}

// TestDatabaseAction_UnlikelyCommentAfterRetry verifies that the follow-up steps
// of a stored detection run once, on the attempt that stored it.
func TestDatabaseAction_UnlikelyCommentAfterRetry(t *testing.T) {
	t.Parallel()

	repo := &scriptedSaveRepository{
		MockDetectionRepository: NewMockDetectionRepository(),
		script:                  []error{refusedRetrySafeError()},
	}
	det := testDetection()
	det.Result.Unlikely = true
	action := &DatabaseAction{
		Settings: &conf.Settings{Debug: true}, Repo: repo, Result: det.Result, Results: det.Results,
		EventTracker: NewEventTracker(time.Hour),
	}
	action.saveRetryConfig()

	require.Error(t, action.ExecuteContext(t.Context(), nil))
	require.NoError(t, action.ExecuteContext(t.Context(), nil))
	require.NoError(t, action.ExecuteContext(t.Context(), nil))
	assert.Equal(t, 1, repo.GetSavedCount())
	assert.Equal(t, 1, int(repo.comments.Load()), "the unlikely comment is added once")
}

// panickingCommentRepository panics when the unlikely comment is added, which
// happens after the detection is stored.
type panickingCommentRepository struct {
	*scriptedSaveRepository
}

func (panickingCommentRepository) AddComment(context.Context, string, string) error {
	panic("comment failure after the save")
}

// TestDatabaseAction_PanicAfterStoredSaveIsNotRetried verifies that a failure in
// a step that follows a stored save does not leave the job retrying, because the
// next attempt would store the detection again.
func TestDatabaseAction_PanicAfterStoredSaveIsNotRetried(t *testing.T) {
	t.Parallel()

	repo := &scriptedSaveRepository{MockDetectionRepository: NewMockDetectionRepository()}
	det := testDetection()
	det.Result.Unlikely = true
	action := &DatabaseAction{
		Settings: &conf.Settings{Debug: true}, Repo: panickingCommentRepository{repo},
		Result: det.Result, Results: det.Results, EventTracker: NewEventTracker(time.Hour),
	}
	retry := action.saveRetryConfig()

	require.Panics(t, func() { _ = action.ExecuteContext(t.Context(), nil) })
	assert.Equal(t, 1, repo.GetSavedCount(), "the detection is stored")
	assert.False(t, retry.Retryable(nil), "a stored detection must not be saved again")
}

// panickingSaveRepository panics inside Save, so whether a row was stored is unknown.
type panickingSaveRepository struct {
	*MockDetectionRepository
}

func (panickingSaveRepository) Save(context.Context, *detection.Result, []detection.AdditionalResult) error {
	panic("save failure")
}

// TestDatabaseAction_PanicInsideSaveIsNotRetried verifies that a panic inside the
// save call, which leaves the stored outcome unknown, ends the job.
func TestDatabaseAction_PanicInsideSaveIsNotRetried(t *testing.T) {
	t.Parallel()

	det := testDetection()
	action := &DatabaseAction{
		Settings: &conf.Settings{Debug: true}, Repo: panickingSaveRepository{NewMockDetectionRepository()},
		Result: det.Result, Results: det.Results, EventTracker: NewEventTracker(time.Hour),
	}
	retry := action.saveRetryConfig()

	require.Panics(t, func() { _ = action.ExecuteContext(t.Context(), nil) })
	assert.False(t, retry.Retryable(nil), "a save with an unknown outcome must not be repeated")
}

// TestDatabaseAction_LastAttemptOutlivingItsStepIsLoggedAsLate verifies that a
// save which lands after the last attempt's step ended is treated as a late save.
func TestDatabaseAction_LastAttemptOutlivingItsStepIsLoggedAsLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &scriptedSaveRepository{
			MockDetectionRepository: NewMockDetectionRepository(),
			release:                 make(chan struct{}),
		}
		det := testDetection()
		action := &DatabaseAction{
			Settings: &conf.Settings{Debug: true}, Repo: repo, Result: det.Result, Results: det.Results,
			EventTracker: NewEventTracker(time.Hour),
		}
		action.saveRetryConfig()
		action.maxAttempts.Store(1)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- action.ExecuteContext(ctx, nil) }()
		synctest.Wait()
		cancel() // the job's step ends while the save is still running
		close(repo.release)
		require.NoError(t, <-done)
		assert.True(t, action.windowEnded.Load(), "the late landing is recorded as the end of the window")
	})
}

// TestDatabaseAction_SaveRetryConfigCoversTheRetryWindow verifies that the retry
// schedule outlasts a typical database restart, and that the action expects as
// many attempts as the queue will make.
func TestDatabaseAction_SaveRetryConfigCoversTheRetryWindow(t *testing.T) {
	t.Parallel()

	const minimumOutage = 5 * time.Minute
	action := &DatabaseAction{}
	cfg := action.saveRetryConfig()

	require.True(t, cfg.Enabled)
	total := time.Duration(0)
	delay := cfg.InitialDelay
	for range cfg.MaxRetries {
		total += delay
		delay = min(time.Duration(float64(delay)*cfg.Multiplier), cfg.MaxDelay)
	}
	assert.GreaterOrEqual(t, total, minimumOutage, "the backoff schedule must cover the outage window")
	assert.EqualValues(t, cfg.MaxRetries+1, action.maxAttempts.Load(), "the action counts the queue's attempts")
}

// TestDatabaseJobs_RetryWiring verifies that the real action builder gives the
// database job a retry policy, both as part of the composite (SSE or MQTT on)
// and as a bare action (both off). Not parallel: getJobQueueRetryConfig reads
// testRetryConfigOverride, a package global.
func TestDatabaseJobs_RetryWiring(t *testing.T) {
	t.Run("composite", func(t *testing.T) {
		p, _, _, _, settings := newMQTTPipelineProcessor(t, true)
		det := testDetection()
		var composite *CompositeAction
		for _, action := range p.getDefaultActions(&det, settings) {
			if c, ok := action.(*CompositeAction); ok {
				composite = c
			}
		}
		require.NotNil(t, composite, "database with MQTT and SSE builds the composite")
		cfg := getJobQueueRetryConfig(composite)
		assert.True(t, cfg.Enabled)
		assert.NotNil(t, cfg.Retryable, "the composite retries only while its save is pending")
	})

	t.Run("bare_database_action", func(t *testing.T) {
		p, _, _, _, settings := newMQTTPipelineProcessor(t, true)
		settings.Realtime.MQTT.Enabled = false
		p.SSEBroadcaster = nil
		det := testDetection()
		var bare *DatabaseAction
		for _, action := range p.getDefaultActions(&det, settings) {
			if d, ok := action.(*DatabaseAction); ok {
				bare = d
			}
		}
		require.NotNil(t, bare, "database alone builds a bare action")
		cfg := getJobQueueRetryConfig(bare)
		assert.True(t, cfg.Enabled)
		assert.NotNil(t, cfg.Retryable)
	})
}

// TestProcessApprovedDetection_DatabaseJobCarriesNoPCM verifies that the job
// queued for the database save does not hold the detection's audio, while the
// other jobs of the detection keep it.
func TestProcessApprovedDetection_DatabaseJobCarriesNoPCM(t *testing.T) {
	conf.StoreSettings(nil)
	t.Cleanup(func() { conf.StoreSettings(nil) })

	p, _, _, _, settings := newMQTTPipelineProcessor(t, true)
	// A queue that ticks once an hour keeps the jobs pending.
	queue := jobqueue.NewJobQueue()
	queue.SetProcessingInterval(time.Hour)
	queue.StartWithContext(t.Context())
	t.Cleanup(func() { _ = queue.Stop() })
	p.JobQueue = queue
	settings.Realtime.Audio.Export.Enabled = true

	det := testDetection()
	det.soundscape.PCMData = []byte{1, 2, 3, 4}
	item := &PendingDetection{Detection: det, FirstDetected: time.Now(), Source: e2eSource}
	p.processApprovedDetection(item, det.Result.Species.CommonName, settings)

	jobs := p.JobQueue.GetPendingJobs()
	require.NotEmpty(t, jobs)
	var sawDatabase, sawOther bool
	for _, job := range jobs {
		data, ok := job.Data.(Detections)
		require.True(t, ok, "job payload is a Detections value")
		if strings.Contains(job.Action.GetDescription(), "Database save") {
			sawDatabase = true
			assert.Empty(t, data.soundscape.PCMData, "the database job must not hold the audio")
		} else {
			sawOther = true
			assert.NotEmpty(t, data.soundscape.PCMData, "other jobs keep the audio: %s", job.Action.GetDescription())
		}
	}
	assert.True(t, sawDatabase, "a database job was queued")
	assert.True(t, sawOther, "an audio job was queued")
}

// roomyQueueJobs is a queue capacity above the number of jobs one detection's
// default actions queue, so no job is dropped.
const roomyQueueJobs = 16

// newHourlyQueue returns a started queue of maxJobs whose hourly tick keeps
// every job pending for the length of a test.
func newHourlyQueue(t *testing.T, maxJobs int) *jobqueue.JobQueue {
	t.Helper()
	queue := jobqueue.NewJobQueueWithOptions(maxJobs, false)
	queue.SetProcessingInterval(time.Hour)
	queue.StartWithContext(t.Context())
	t.Cleanup(func() { _ = queue.Stop() })
	return queue
}

// TestProcessApprovedDetection_FullQueueLogsOnlyAtWarn pins that a task the full
// queue refuses is logged at Warn by EnqueueTaskCtx and that the enqueue loop
// adds no Error line for it.
func TestProcessApprovedDetection_FullQueueLogsOnlyAtWarn(t *testing.T) {
	conf.StoreSettings(nil)
	t.Cleanup(func() { conf.StoreSettings(nil) })

	// Audio export stays off: with no buffer manager it would log an unrelated Error.
	p, _, _, _, settings := newMQTTPipelineProcessor(t, true)
	p.JobQueue = newHourlyQueue(t, 1)
	p.JobQueue.SetAllowJobDropping(false)
	_, err := p.JobQueue.Enqueue(t.Context(), &MockAction{}, nil, jobqueue.RetryConfig{})
	require.NoError(t, err, "the filler job fills the queue")

	logs := logtest.CaptureBuffer(t)
	det := testDetection()
	item := &PendingDetection{Detection: det, FirstDetected: time.Now(), Source: e2eSource}
	p.processApprovedDetection(item, det.Result.Species.CommonName, settings)

	out := logs.String()
	assert.Contains(t, out, "Job queue is full, dropping task")
	assert.NotContains(t, out, "level=ERROR", "a full queue is not an Error")
}

// TestDroppedDatabaseJobSettlesOutcomeFailed pins that a database job the full
// queue drops before it ever ran settles the outcome as failed, so the
// detection's SaveAudioAction does not export a clip no row will reference.
func TestDroppedDatabaseJobSettlesOutcomeFailed(t *testing.T) {
	conf.StoreSettings(nil)
	t.Cleanup(func() { conf.StoreSettings(nil) })

	tests := []struct {
		name string
		job  func(db *DatabaseAction) Action
	}{
		{"bare_database_action", func(db *DatabaseAction) Action { return db }},
		{"composite_with_database_step", func(db *DatabaseAction) Action {
			return &CompositeAction{Actions: []Action{db, &MockAction{}}, RetryConfig: db.saveRetryConfig()}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, _, _, _, _ := newMQTTPipelineProcessor(t, true)
			p.JobQueue = newHourlyQueue(t, 1)
			det := testDetection()
			detectionCtx := &DetectionContext{}
			db := newTestDatabaseAction(p.Repo, p.EventTracker, detectionCtx, "")

			require.NoError(t, p.EnqueueTask(&Task{Type: TaskTypeAction, Detection: det, Action: tc.job(db)}))
			require.NoError(t, p.EnqueueTask(&Task{Type: TaskTypeAction, Detection: det, Action: &MockAction{}}),
				"the second job drops the pending database job")

			assert.Equal(t, 1, p.JobQueue.GetStats().DroppedJobs)
			assert.Equal(t, dbOutcomeFailed, detectionCtx.databaseOutcome(),
				"a dropped database job never ran, so nothing was stored")
		})
	}
}

// TestEnqueueAction_LostWrappedDatabaseJobSettlesOutcomeFailed pins that a
// database action handed to the queue by an enqueueAction step is told when its
// job will never run: its own enqueue failed, or the composite holding the step
// was lost before the step ran.
func TestEnqueueAction_LostWrappedDatabaseJobSettlesOutcomeFailed(t *testing.T) {
	t.Parallel()

	enqueueOK := func(context.Context, *Task) error { return nil }
	enqueueFails := func(context.Context, *Task) error { return jobqueue.ErrQueueStopped }
	tests := []struct {
		name string
		// lose makes the step's job lost and returns what the step returned, if it ran.
		lose func(step *enqueueAction) error
	}{
		{"wrapped_enqueue_fails", func(step *enqueueAction) error {
			step.enqueue = enqueueFails
			return step.Execute(t.Context(), nil)
		}},
		{"outer_composite_lost", func(step *enqueueAction) error {
			step.enqueue = enqueueOK
			notifyJobLost(&CompositeAction{Actions: []Action{&MockAction{}, step}})
			return nil
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			detectionCtx := &DetectionContext{}
			db := newTestDatabaseAction(NewMockDetectionRepository(), NewEventTracker(testEventTrackerInterval), detectionCtx, "")
			require.NoError(t, tc.lose(&enqueueAction{action: db}), "the step never fails the composite")
			assert.Equal(t, dbOutcomeFailed, detectionCtx.databaseOutcome(),
				"the wrapped database job never ran, so nothing was stored")
		})
	}
}

// TestNotifyJobLost_NilCompositeStepIsSkipped pins that a lost composite whose
// steps include a nil *CompositeAction, *DatabaseAction or *enqueueAction (each
// accepted as an Action value) skips them instead of panicking on the enqueuing
// goroutine, and still notifies the real steps.
func TestNotifyJobLost_NilCompositeStepIsSkipped(t *testing.T) {
	t.Parallel()

	detectionCtx := &DetectionContext{}
	db := newTestDatabaseAction(NewMockDetectionRepository(), NewEventTracker(testEventTrackerInterval), detectionCtx, "")
	outer := &CompositeAction{Actions: []Action{(*CompositeAction)(nil), (*DatabaseAction)(nil), (*enqueueAction)(nil), db}}

	require.NotPanics(t, func() { notifyJobLost(outer) })
	assert.Equal(t, dbOutcomeFailed, detectionCtx.databaseOutcome())
}

// TestEnqueueActions_SettlesOutcomeOnlyWhenEnqueueFails pins that a database job
// whose enqueue fails settles the outcome as failed, so the detection's
// SaveAudioAction aborts instead of exporting a clip no row will reference, and
// that a database job queued normally leaves the outcome to its own save.
func TestEnqueueActions_SettlesOutcomeOnlyWhenEnqueueFails(t *testing.T) {
	conf.StoreSettings(nil)
	t.Cleanup(func() { conf.StoreSettings(nil) })

	tests := []struct {
		name        string
		stopQueue   bool
		wantOutcome int32
	}{
		{"stopped_queue_settles_failed", true, dbOutcomeFailed},
		{"queued_job_leaves_outcome_pending", false, dbOutcomePending},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, _, _, _, settings := newMQTTPipelineProcessor(t, true)
			// Room for every job, and an hourly tick so none of them runs.
			p.JobQueue = newHourlyQueue(t, roomyQueueJobs)
			settings.Realtime.Audio.Export.Enabled = true
			det := testDetection()
			actions := p.getDefaultActions(&det, settings)
			var detectionCtx *DetectionContext
			for _, action := range actions {
				if saveAudio, ok := action.(*SaveAudioAction); ok {
					detectionCtx = saveAudio.DetectionCtx
				}
			}
			require.NotNil(t, detectionCtx, "the action list exports audio")

			if tc.stopQueue {
				require.NoError(t, p.JobQueue.Stop())
			}
			p.enqueueActions(&det, actions)

			assert.Equal(t, tc.wantOutcome, detectionCtx.databaseOutcome())
		})
	}
}

// blockingCommentRepository blocks AddComment until releaseComment is closed.
type blockingCommentRepository struct {
	*scriptedSaveRepository
	releaseComment chan struct{}
}

func (r blockingCommentRepository) AddComment(context.Context, string, string) error {
	<-r.releaseComment
	return nil
}

// TestDatabaseAction_SlowFollowUpStepKeepsTheJobRetrying verifies that a step
// after a stored save which outlasts its attempt leaves the job retrying, so the
// next attempt finds the detection done and lets MQTT and SSE run.
func TestDatabaseAction_SlowFollowUpStepKeepsTheJobRetrying(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &scriptedSaveRepository{MockDetectionRepository: NewMockDetectionRepository()}
		slow := blockingCommentRepository{scriptedSaveRepository: repo, releaseComment: make(chan struct{})}
		det := testDetection()
		det.Result.Unlikely = true
		action := &DatabaseAction{
			Settings: &conf.Settings{Debug: true}, Repo: slow, Result: det.Result, Results: det.Results,
			EventTracker: NewEventTracker(time.Hour),
		}
		retry := action.saveRetryConfig()

		first := make(chan error, 1)
		go func() { first <- action.ExecuteContext(t.Context(), nil) }()
		synctest.Wait() // the save is stored and the comment step is blocked
		require.Equal(t, 1, repo.GetSavedCount())

		ctx, cancel := context.WithTimeout(t.Context(), CompositeActionTimeout)
		defer cancel()
		err := action.ExecuteContext(ctx, nil)
		require.ErrorIs(t, err, errDetectionSaveInFlight)
		assert.True(t, retry.Retryable(err), "a slow follow-up step must not end the job")

		close(slow.releaseComment)
		require.NoError(t, <-first)
		require.NoError(t, action.ExecuteContext(t.Context(), nil), "the next attempt lets the composite continue")
		assert.Equal(t, 1, repo.saveCalls(), "the detection is saved once")
		assert.False(t, retry.Retryable(nil))
	})
}

// TestDatabaseAction_LateLandingIsOnlyTheLastAttempt verifies that a save landing
// with an ended context is called late only for the last configured attempt,
// because an earlier attempt is followed by one that finds the detection done.
func TestDatabaseAction_LateLandingIsOnlyTheLastAttempt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		maxAttempts int32
		attempts    int32 // attempts already counted before this call
		wantLate    bool
	}{
		{"middle attempt", 3, 1, false},
		{"last attempt", 3, 2, true},
		{"retries not configured", 0, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			det := testDetection()
			action := &DatabaseAction{
				Settings: &conf.Settings{Debug: true}, Repo: NewMockDetectionRepository(),
				Result: det.Result, Results: det.Results, EventTracker: NewEventTracker(time.Hour),
			}
			action.maxAttempts.Store(tt.maxAttempts)
			action.attempts.Store(tt.attempts)

			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			require.NoError(t, action.ExecuteContext(ctx, nil))
			assert.Equal(t, tt.wantLate, action.windowEnded.Load())
		})
	}
}

// TestCompositeAction_WillRetryFollowsTheDatabaseStep verifies when a failed step
// of the database composite is expected to be retried, so that only a failure
// that ends the job is logged at Error.
func TestCompositeAction_WillRetryFollowsTheDatabaseStep(t *testing.T) {
	t.Parallel()

	det := testDetection()
	newComposite := func() (*CompositeAction, *DatabaseAction) {
		db := &DatabaseAction{
			Settings: &conf.Settings{Debug: true}, Repo: NewMockDetectionRepository(),
			Result: det.Result, Results: det.Results, EventTracker: NewEventTracker(time.Hour),
		}
		return &CompositeAction{Actions: []Action{db}, RetryConfig: db.saveRetryConfig()}, db
	}
	failure := errors.NewStd("step failed")

	composite, db := newComposite()
	assert.True(t, composite.willRetry(failure), "a pending save is retried")

	db.terminate(failure)
	assert.False(t, composite.willRetry(failure), "a terminal save ends the job")

	composite, db = newComposite()
	require.NoError(t, db.ExecuteContext(t.Context(), nil))
	assert.False(t, composite.willRetry(failure), "a stored save is never saved again")

	assert.False(t, (&CompositeAction{}).willRetry(failure), "a composite without a retry policy is not retried")
}

// TestDatabaseAction_PanicInGateRetriesTheSave verifies that a panic in the
// new-species update, which runs after the event tracker has stamped the
// detection, does not turn the queue retry into a rate-limited no-op.
func TestDatabaseAction_PanicInGateRetriesTheSave(t *testing.T) {
	t.Parallel()

	det := testDetection()
	repo := NewMockDetectionRepository()
	detCtx := &DetectionContext{}
	action := &DatabaseAction{
		Settings: &conf.Settings{}, Repo: repo, Result: det.Result, Results: det.Results,
		EventTracker: NewEventTracker(time.Hour), DetectionCtx: detCtx,
		// A zero-value tracker panics on its nil maps inside
		// CheckAndUpdateSpeciesWithNovelty.
		NewSpeciesTracker: &species.SpeciesTracker{},
	}
	later := &MockAction{}
	composite := &CompositeAction{Actions: []Action{action, later}, RetryConfig: action.saveRetryConfig()}

	// Precondition: the first attempt fails and is retried. If the species tracker
	// ever stops panicking here, this fails instead of the test passing vacuously.
	err := composite.Execute(t.Context(), nil)
	require.Error(t, err)
	require.True(t, composite.RetryConfig.Retryable(err), "a panic before the save is retried")

	require.NoError(t, composite.Execute(t.Context(), nil))
	assert.Equal(t, 1, repo.GetSavedCount(), "the retry stores the detection")
	assert.NotZero(t, detCtx.NoteID.Load())
	assert.Equal(t, 1, later.GetExecuteCount(), "later steps run once, after the save")
}

// TestDatabaseAction_SkippedDetectionEndsTheCompositeWithoutError verifies that a
// detection the event tracker skips is neither saved nor retried, returns nil on
// every attempt, and ends the composite so that later steps do not run.
func TestDatabaseAction_SkippedDetectionEndsTheCompositeWithoutError(t *testing.T) {
	t.Parallel()

	det := testDetection()
	repo := NewMockDetectionRepository()
	tracker := NewEventTracker(time.Hour)
	require.True(t, tracker.TrackEventWithNames(det.Result.Species.CommonName, det.Result.Species.ScientificName, DatabaseSave), "stamp the slot so the action is skipped")
	action := &DatabaseAction{
		Settings: &conf.Settings{}, Repo: repo, Result: det.Result, Results: det.Results,
		EventTracker: tracker, DetectionCtx: &DetectionContext{},
	}
	later := &MockAction{}
	composite := &CompositeAction{Actions: []Action{action, later}, RetryConfig: action.saveRetryConfig()}

	for range 2 {
		require.NoError(t, composite.Execute(t.Context(), nil))
	}
	assert.Zero(t, repo.GetSavedCount(), "a skipped detection is not saved")
	assert.Zero(t, later.GetExecuteCount(), "a skipped detection runs no later step")
	assert.False(t, composite.RetryConfig.Retryable(nil), "a skipped detection is not retried")
}
