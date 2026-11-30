// Package migration provides background migration of legacy data to the v2 schema.
package migration

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/tphakala/birdnet-go/internal/datastore"
	datastoreV2 "github.com/tphakala/birdnet-go/internal/datastore/v2"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/repository"
	"github.com/tphakala/birdnet-go/internal/detection"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/notification"
	"github.com/tphakala/birdnet-go/internal/privacy"
)

// DefaultBatchSize is the default number of records processed per batch.
const DefaultBatchSize = 100

// MySQLBatchSize is the batch size for MySQL migrations.
// MySQL handles larger batches more efficiently than SQLite.
const MySQLBatchSize = 1000

// DefaultSleepBetweenBatches is the default sleep duration between batches
// to reduce database load and allow other operations (used for SQLite).
const DefaultSleepBetweenBatches = 100 * time.Millisecond

// MySQLSleepBetweenBatches is the sleep duration for MySQL migrations.
// MySQL handles concurrent access better than SQLite, so we use minimal throttling.
const MySQLSleepBetweenBatches = 10 * time.Millisecond

// DefaultErrorBackoff is the sleep duration after encountering errors.
const DefaultErrorBackoff = 5 * time.Second

// DefaultMaxConsecutiveErrors is the threshold for auto-pausing on repeated failures.
const DefaultMaxConsecutiveErrors = 10

// DefaultRateWindowSize is the number of samples for rate calculation.
const DefaultRateWindowSize = 10

// ProgressLogInterval is the minimum time between progress log entries.
const ProgressLogInterval = 10 * time.Second

// ProgressLogRecordThreshold is the minimum records between progress log entries.
const ProgressLogRecordThreshold = 1000

// validationMaxRetries is the maximum number of validation retry attempts.
const validationMaxRetries = 5

// validationCatchUpPercent is the max record difference as a percentage of legacy count
// to attempt auto-recovery. For example, 5.0 means up to 5% difference is recoverable.
const validationCatchUpPercent = 5.0

// validationCatchUpMinThreshold is the minimum absolute threshold for catch-up,
// used when the percentage-based threshold would be too small for small datasets.
const validationCatchUpMinThreshold = 100

// validationPreDelay is the delay before each validation attempt.
const validationPreDelay = 3 * time.Second

// catchUpScanBatchSize is the smallest number of legacy rows one read of the catch-up
// scan fetches. Every legacy search also counts all rows after its cursor, so the smaller
// the reads, the more a full scan costs. The IDs of a read go into one IN list, so it must
// stay below SQLite's limit of 32766 bound parameters, and it must be a multiple of the
// migration batch sizes because cancellation is checked every batchSize rows.
const catchUpScanBatchSize = 5000

// catchUpMaxGrowthBatches is how many reads the catch-up scan may make past the size the
// legacy table had when the scan started. The scan goes on into rows added above
// its cursor before its last read, so without this limit it would not end if rows arrived
// faster than it reads them.
const catchUpMaxGrowthBatches = 100

// tailSyncInterval is the interval between tail sync checks after migration completes.
// The worker stays alive in COMPLETED state to catch detections saved to the legacy
// database between migration completion and system restart.
const tailSyncInterval = 10 * time.Second

// relatedFullScanInterval is how often the tail sync reconciles reviews and
// locks. Both are edited in place in the legacy store, so seeing an edit needs a
// read of the whole legacy tables; comments and predictions use cursors and are
// synced on every tail sync cycle. The first cycle after the worker starts and
// the final drain always reconcile.
const relatedFullScanInterval = time.Minute

// Operation names for log fields of the related data sync in tail sync mode.
const (
	operationTailSyncRelated   = "tail_sync_related_data"
	operationFinalDrainRelated = "final_drain_related_data"
)

// ErrMigrationPaused is returned when migration is paused by user.
var ErrMigrationPaused = errors.NewStd("migration paused")

// ErrMigrationCancelled is returned when migration is cancelled.
var ErrMigrationCancelled = errors.NewStd("migration cancelled")

// ErrTooManyErrors is returned when too many consecutive errors occur.
var ErrTooManyErrors = errors.NewStd("too many consecutive errors")

// ErrWorkerStopTimeout is returned by Stop and Abandon when the worker goroutine
// has not exited before the caller's context ended. The worker keeps stopping in
// the background.
var ErrWorkerStopTimeout = errors.NewStd("migration worker did not stop in time")

// errDrainInterrupted ends a related data pass of an interrupted final drain.
var errDrainInterrupted = errors.NewStd("final drain interrupted")

// rateSample records a batch's timing for rate calculation.
type rateSample struct {
	records  int64
	duration time.Duration
}

// Worker performs background migration of legacy records to v2 schema.
type Worker struct {
	legacy            datastore.DetectionRepository
	v2Detection       repository.DetectionRepository
	labelRepo         repository.LabelRepository
	modelRepo         repository.ModelRepository
	sourceRepo        repository.AudioSourceRepository
	stateManager      *datastoreV2.StateManager
	relatedMigrator   *RelatedDataMigrator
	auxiliaryMigrator *AuxiliaryMigrator
	logger            logger.Logger
	batchSize         int
	catchUpBatchSize  int // legacy rows per read of the catch-up scan
	sleepBetween      time.Duration
	timezone          *time.Location
	useBatchMode      bool // Use efficient batch inserts (for MySQL)

	// Lookup table IDs for label creation
	speciesLabelTypeID uint  // "species" label type ID
	avesClassID        *uint // "Aves" taxonomic class ID (optional)
	chiropteraClassID  *uint // "Chiroptera" taxonomic class ID (optional)

	// Control channels
	pauseCh  chan struct{}
	resumeCh chan struct{}
	stopCh   chan struct{}

	// State
	mu                sync.RWMutex
	running           bool
	paused            bool
	done              chan struct{} // closed when the current run goroutine has exited; nil before the first Start
	stopping          bool          // stopCh is already closed for the current run
	skipFinalDrain    bool          // Abandon was requested: tail sync must not drain on exit
	draining          bool          // the final drain is running
	drainInterrupted  bool          // InterruptDrain was called during the running final drain
	lastError         error
	consecutiveErrors int
	maxConsecErrors   int

	// Tail sync state. Only the run goroutine touches these; Start resets them
	// before it spawns the goroutine.
	lastRelatedFullScan          time.Time // when the last complete review and lock reconcile started
	relatedSyncUnavailableLogged bool      // the "older version" notice was logged for this run

	// Rate tracking for time estimates (sliding window for display)
	rateSamples []rateSample
	rateIndex   int

	// Cumulative rate tracking for stable ETA calculations
	phaseStartTime        time.Time // When current phase started
	phaseRecordsAtStart   int64     // Records already migrated when phase started
	cumulativeRate        float64   // Running average rate (records/second)
	cumulativeRateSamples int       // Number of samples contributing to cumulative rate

	// Progress logging tracking
	lastProgressLog     time.Time
	recordsSinceLastLog int64

	// Telemetry
	telemetry *MigrationTelemetry
}

// WorkerConfig configures the migration worker.
type WorkerConfig struct {
	Legacy              datastore.DetectionRepository
	V2Detection         repository.DetectionRepository
	LabelRepo           repository.LabelRepository
	ModelRepo           repository.ModelRepository
	SourceRepo          repository.AudioSourceRepository
	StateManager        *datastoreV2.StateManager
	RelatedMigrator     *RelatedDataMigrator // Optional: migrates reviews, comments, locks, predictions
	AuxiliaryMigrator   *AuxiliaryMigrator   // Optional: migrates weather, thresholds, image cache, notifications
	Logger              logger.Logger
	BatchSize           int
	SleepBetweenBatches time.Duration // Optional: defaults to DefaultSleepBetweenBatches; use MySQLSleepBetweenBatches for MySQL
	Timezone            *time.Location
	MaxConsecErrors     int  // Optional: defaults to DefaultMaxConsecutiveErrors
	UseBatchMode        bool // Use efficient batch inserts (recommended for MySQL)

	// Lookup table IDs for label creation (required for V2 normalized schema)
	SpeciesLabelTypeID uint  // "species" label type ID
	AvesClassID        *uint // "Aves" taxonomic class ID (optional)
	ChiropteraClassID  *uint // "Chiroptera" taxonomic class ID (optional)

	Telemetry *MigrationTelemetry // Optional: Sentry lifecycle reporting
}

// NewWorker creates a new migration worker.
// Returns an error if required dependencies are not provided.
func NewWorker(cfg *WorkerConfig) (*Worker, error) {
	// Validate required dependencies
	if cfg == nil {
		return nil, errors.NewStd("worker config is required")
	}
	if cfg.Legacy == nil {
		return nil, errors.NewStd("legacy repository is required")
	}
	if cfg.V2Detection == nil {
		return nil, errors.NewStd("v2 detection repository is required")
	}
	if cfg.LabelRepo == nil {
		return nil, errors.NewStd("label repository is required")
	}
	if cfg.ModelRepo == nil {
		return nil, errors.NewStd("model repository is required")
	}
	if cfg.SourceRepo == nil {
		return nil, errors.NewStd("source repository is required")
	}
	if cfg.StateManager == nil {
		return nil, errors.NewStd("state manager is required")
	}
	if cfg.Logger == nil {
		return nil, errors.NewStd("logger is required")
	}
	if cfg.SpeciesLabelTypeID == 0 {
		return nil, errors.NewStd("species label type ID is required")
	}

	batchSize := cfg.BatchSize
	if batchSize <= 0 {
		batchSize = DefaultBatchSize
	}

	tz := cfg.Timezone
	if tz == nil {
		tz = time.Local
	}

	maxConsecErrors := cfg.MaxConsecErrors
	if maxConsecErrors <= 0 {
		maxConsecErrors = DefaultMaxConsecutiveErrors
	}

	sleepBetween := cfg.SleepBetweenBatches
	if sleepBetween <= 0 {
		sleepBetween = DefaultSleepBetweenBatches
	}

	return &Worker{
		legacy:             cfg.Legacy,
		v2Detection:        cfg.V2Detection,
		labelRepo:          cfg.LabelRepo,
		modelRepo:          cfg.ModelRepo,
		sourceRepo:         cfg.SourceRepo,
		stateManager:       cfg.StateManager,
		relatedMigrator:    cfg.RelatedMigrator,
		auxiliaryMigrator:  cfg.AuxiliaryMigrator,
		logger:             cfg.Logger,
		batchSize:          batchSize,
		catchUpBatchSize:   max(batchSize, catchUpScanBatchSize),
		sleepBetween:       sleepBetween,
		timezone:           tz,
		useBatchMode:       cfg.UseBatchMode,
		speciesLabelTypeID: cfg.SpeciesLabelTypeID,
		avesClassID:        cfg.AvesClassID,
		chiropteraClassID:  cfg.ChiropteraClassID,
		pauseCh:            make(chan struct{}),
		resumeCh:           make(chan struct{}),
		stopCh:             make(chan struct{}),
		maxConsecErrors:    maxConsecErrors,
		rateSamples:        make([]rateSample, DefaultRateWindowSize),
		telemetry:          cfg.Telemetry,
	}, nil
}

// Start begins the background migration process.
// It should be called after the state manager transitions to DUAL_WRITE.
// It fails while a previous run goroutine is still alive, including one that is
// still stopping; Stop or Abandon return only after the goroutine has exited.
// A start clears the abandon request and the tail sync bookkeeping of the
// previous run (the last review and lock reconcile time and the "older version"
// notice), so the first tail sync cycle of the new run reconciles reviews and locks.
func (w *Worker) Start(ctx context.Context) error {
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		return errors.NewStd("worker already running")
	}
	w.running = true
	w.paused = false
	w.lastError = nil
	w.consecutiveErrors = 0
	w.stopping = false
	w.skipFinalDrain = false
	w.lastRelatedFullScan = time.Time{}
	w.relatedSyncUnavailableLogged = false
	done := make(chan struct{})
	w.done = done

	// Reinitialize control channels in case they were closed by a previous Stop()
	w.stopCh = make(chan struct{})
	w.pauseCh = make(chan struct{})
	w.resumeCh = make(chan struct{})

	// Reset rate samples for fresh estimates
	w.rateSamples = make([]rateSample, DefaultRateWindowSize)
	w.rateIndex = 0
	w.lastProgressLog = time.Time{}
	w.recordsSinceLastLog = 0

	w.mu.Unlock()

	go w.run(ctx, done)
	return nil
}

// Pause temporarily stops migration processing.
func (w *Worker) Pause() {
	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.running || w.stopping || w.paused {
		return
	}

	w.paused = true
	close(w.pauseCh)
	w.pauseCh = make(chan struct{})
}

// Resume continues migration after a pause.
func (w *Worker) Resume() {
	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.running || w.stopping || !w.paused {
		return
	}

	w.paused = false
	close(w.resumeCh)
	w.resumeCh = make(chan struct{})
}

// Stop asks the worker to stop and waits until its goroutine has exited or ctx
// ends. A stop once the migration is completed (tail sync mode) drains legacy
// rows written since the last sync, detections first, then related data;
// Abandon skips the drain. A stop while migrating or validating exits without
// it; a paused worker whose migration is completed drains too. It is safe to
// call repeatedly and concurrently, and returns nil when the worker is not running. On timeout it returns an error wrapping
// ErrWorkerStopTimeout and the worker keeps stopping in the background; a final
// drain it is in goes on until it is complete or InterruptDrain ends it.
func (w *Worker) Stop(ctx context.Context) error {
	return w.stop(ctx, false)
}

// Abandon stops the worker like Stop but skips the final tail sync drain. Use it
// when the migration is being discarded (cancel, rollback), so nothing writes to
// the v2 tables after the caller resets the state.
func (w *Worker) Abandon(ctx context.Context) error {
	return w.stop(ctx, true)
}

// stop signals the current run to exit and waits for it.
func (w *Worker) stop(ctx context.Context, skipDrain bool) error {
	w.mu.Lock()
	if !w.running {
		w.mu.Unlock()
		return nil
	}
	if skipDrain {
		w.skipFinalDrain = true
	}
	if !w.stopping {
		w.stopping = true
		close(w.stopCh)
	}
	done := w.done
	w.mu.Unlock()

	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", ErrWorkerStopTimeout, ctx.Err())
	}
}

// InterruptDrain ends the final drain if one is running and reports whether one was.
// The drain checks for it between detections, batches and phases, after each legacy
// read, and before each review that is compared and each lock that is removed; past a
// check that sees it, it starts nothing new. What it is in the middle of is finished
// and recorded: a detection, a batch of comments or predictions and the lock inserts
// of a batch once their rows are read, the update of a review or the removal of a
// lock, and the inserts of missing reviews once every review of the batch is compared
// (an earlier interrupt leaves them out). No database call is cancelled. What the
// drain did not reach is left for a later run of the worker, if there is one.
// InterruptDrain does not wait for the worker (see Stop). It has no effect on a worker
// that is not in its final drain, nor on the drain of a later run.
func (w *Worker) InterruptDrain() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.drainInterrupted = w.draining
	return w.draining
}

// isDrainInterrupted reports whether the running final drain was interrupted. It
// is false outside the final drain.
func (w *Worker) isDrainInterrupted() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.drainInterrupted
}

// setDraining marks the start and the end of the final drain.
func (w *Worker) setDraining(draining bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.draining = draining
	w.drainInterrupted = false
}

// shouldSkipFinalDrain reports whether Abandon was requested for the current run.
func (w *Worker) shouldSkipFinalDrain() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.skipFinalDrain
}

// IsRunning returns whether a run goroutine is alive, including while it is
// stopping.
func (w *Worker) IsRunning() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.running
}

// IsPaused returns whether the worker is currently paused.
func (w *Worker) IsPaused() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.paused
}

// LastError returns the last error encountered during migration.
func (w *Worker) LastError() error {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.lastError
}

// runAction represents the result of processing a single iteration.
type runAction int

const (
	runActionContinue runAction = iota
	runActionReturn
)

// run is the main migration loop. It closes done as its last step, after
// clearing running, so a caller that waited on done sees a worker that has made
// its last write. When the loop ends while the migration is completed, run
// performs the final drain (detections, then related data) before that, unless
// Abandon was requested; InterruptDrain can end that drain early.
func (w *Worker) run(ctx context.Context, done chan struct{}) {
	var panicked bool

	defer func() {
		w.mu.RLock()
		wasPaused := w.paused
		w.mu.RUnlock()
		// Clear phase on exit
		_ = w.stateManager.SetCurrentPhase(entities.MigrationPhaseNone)

		// Report cancellation to telemetry only for genuine cancellation/stop.
		// Skip if: completed normally (ReportCompleted handles it),
		// auto-paused (ReportAutoPaused handles it), or panicked (ReportPanic handles it).
		if !wasPaused && !panicked {
			if state, err := w.stateManager.GetState(); err == nil &&
				state.State != entities.MigrationStatusCompleted &&
				state.State != entities.MigrationStatusPaused {
				w.telemetry.ReportCancelled(state.MigratedRecords, state.TotalRecords)
			}
		}

		// Last step: only now may Start spawn a new run or a caller touch state.
		w.mu.Lock()
		w.running = false
		w.mu.Unlock()
		close(done)
	}()

	// Recover from panics in the migration goroutine to prevent silent death.
	// Reports to Sentry and records the error message in state so the UI shows it.
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			scrubbedPanic := privacy.ScrubMessage(fmt.Sprintf("%v", r))
			w.logger.Error("migration worker panic recovered",
				logger.String("panic", scrubbedPanic))

			w.telemetry.ReportPanic(r)

			errMsg := fmt.Sprintf("migration worker panic: %s", scrubbedPanic)
			_ = w.stateManager.SetError(errMsg)
		}
	}()

	w.logger.Info("migration worker started")

	// Report migration started to telemetry
	if state, err := w.stateManager.GetState(); err == nil {
		w.telemetry.ReportStarted(state.TotalRecords)
	}

	// Set initial phase to detections
	if err := w.stateManager.SetCurrentPhase(entities.MigrationPhaseDetections); err != nil {
		w.logger.Warn("failed to set migration phase", logger.Error(err))
	}

	for {
		action := w.runIteration(ctx)
		if action == runActionReturn {
			break
		}
	}

	// Once the migration is completed, every exit that is not an abandon
	// drains, whether the stop arrived while waiting, between batches, inside a
	// related data pass or before the first tail sync cycle. A panic in the
	// drain is recovered by the deferred handler above.
	if w.inTailSyncMode() {
		w.finalDrain("worker exiting")
	}
}

// inTailSyncMode reports whether the migration is completed and a legacy
// repository is available, which is when the worker keeps legacy rows
// synced and an exit has a final drain to run.
func (w *Worker) inTailSyncMode() bool {
	if w.legacy == nil {
		return false
	}
	state, err := w.stateManager.GetState()
	return err == nil && state.State == entities.MigrationStatusCompleted
}

// runIteration processes one iteration of the migration loop.
// Returns runActionReturn if the loop should exit, runActionContinue otherwise.
func (w *Worker) runIteration(ctx context.Context) runAction {
	// Check for stop signal
	if w.checkStopSignal(ctx) {
		return runActionReturn
	}

	// Handle paused state
	if action := w.handlePausedState(ctx); action == runActionReturn {
		return runActionReturn
	}

	// Check migration state
	state, err := w.stateManager.GetState()
	if err != nil {
		if w.handleError(err, "failed to get migration state") {
			return runActionReturn
		}
		w.waitErrorBackoff(ctx)
		return runActionContinue
	}

	// Handle different states
	switch state.State {
	case entities.MigrationStatusValidating:
		return w.handleValidatingState(ctx)
	case entities.MigrationStatusFailed:
		// Worker was resumed after a failed validation via RetryValidation().
		// The state manager already transitioned FAILED → VALIDATING before
		// the worker was woken up, but if we see FAILED here the retry hasn't
		// transitioned yet. Wait briefly for the state transition.
		w.logger.Debug("migration in failed state, waiting for retry")
		time.Sleep(time.Second)
		return runActionContinue
	case entities.MigrationStatusCutover:
		return w.handleCutoverState(ctx)
	case entities.MigrationStatusCompleted:
		// Stay alive in tail sync mode to catch detections saved to legacy DB
		// between migration completion and system restart (issue #2442).
		return w.runTailSync(ctx)
	case entities.MigrationStatusDualWrite, entities.MigrationStatusMigrating:
		return w.handleMigratingState(ctx)
	default:
		w.logger.Debug("migration not active", logger.String("status", string(state.State)))
		time.Sleep(time.Second)
		return runActionContinue
	}
}

// checkStopSignal checks for context cancellation or stop request.
func (w *Worker) checkStopSignal(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		w.logger.Info("migration worker stopped: context cancelled")
		return true
	case <-w.stopCh:
		w.logger.Info("migration worker stopped: stop requested")
		return true
	default:
		return false
	}
}

// handlePausedState handles the paused state, waiting for resume or stop.
func (w *Worker) handlePausedState(ctx context.Context) runAction {
	w.mu.RLock()
	paused := w.paused
	resumeCh := w.resumeCh // Capture under lock to avoid race with Resume()
	stopCh := w.stopCh     // Capture under lock to avoid race with Stop()
	w.mu.RUnlock()

	if !paused {
		return runActionContinue
	}

	w.logger.Info("migration worker paused")
	select {
	case <-ctx.Done():
		return runActionReturn
	case <-stopCh: // Use captured channel
		return runActionReturn
	case <-resumeCh: // Use captured channel
		w.logger.Info("migration worker resumed")
		w.resetConsecutiveErrors()
		return runActionContinue
	}
}

// handleValidatingState runs validation with auto-retry and catch-up logic.
// It returns promptly when the context ends or the worker is asked to stop,
// including during the delay before each validation attempt.
// If validation fails due to small count differences (from records added during migration),
// it attempts to catch up by migrating the new records and retrying validation.
func (w *Worker) handleValidatingState(ctx context.Context) runAction {
	var legacyCount, v2Count int64
	var err error

	for attempt := 1; attempt <= validationMaxRetries; attempt++ {
		w.logger.Info("running validation", logger.Int("attempt", attempt))

		// Wait before counting records
		select {
		case <-ctx.Done():
			return runActionReturn
		case <-w.stopCh:
			return runActionReturn
		case <-time.After(validationPreDelay):
		}

		// Run validation and get counts for recovery logic
		legacyCount, v2Count, err = w.validateWithCounts(ctx)
		if err == nil {
			// Validation passed - complete the migration
			return w.completeValidation(ctx)
		}

		// Check if this is a recoverable count mismatch
		diff := legacyCount - v2Count
		threshold := max(int64(float64(legacyCount)*validationCatchUpPercent/100.0), validationCatchUpMinThreshold)
		if diff > 0 && diff <= threshold {
			w.logger.Info("validation: count mismatch, attempting catch-up",
				logger.Int64("legacy_count", legacyCount),
				logger.Int64("v2_count", v2Count),
				logger.Int64("difference", diff),
				logger.Int64("threshold", threshold),
				logger.Int("attempt", attempt))

			// Run catch-up to migrate new records
			caught, catchErr := w.runCatchUp(ctx)
			if catchErr != nil {
				w.logger.Warn("catch-up failed", logger.Error(catchErr))
			} else {
				w.logger.Info("catch-up completed", logger.Int64("records_caught", caught))
			}
			continue // Retry validation
		}

		// Non-recoverable error or large difference - fail
		w.logger.Error("validation failed", logger.Error(err),
			logger.Int64("legacy_count", legacyCount),
			logger.Int64("v2_count", v2Count),
			logger.Int64("threshold", threshold))
		if setErr := w.stateManager.SetError(fmt.Sprintf("validation failed: %v", err)); setErr != nil {
			w.logger.Warn("failed to set error in state", logger.Error(setErr))
		}
		dirtyCount, _ := w.stateManager.GetDirtyIDCount()
		w.telemetry.ReportValidationFailed(legacyCount, v2Count, dirtyCount, err.Error())
		w.failOnValidation()
		return runActionContinue
	}

	// Exhausted retries
	w.logger.Error("validation failed after max retries",
		logger.Int("max_retries", validationMaxRetries))
	if setErr := w.stateManager.SetError("validation failed after maximum retry attempts"); setErr != nil {
		w.logger.Warn("failed to set error in state", logger.Error(setErr))
	}
	dirtyCount, _ := w.stateManager.GetDirtyIDCount()
	w.telemetry.ReportValidationFailed(legacyCount, v2Count, dirtyCount, "validation failed after maximum retry attempts")
	w.failOnValidation()
	return runActionContinue
}

// reportCompletedTelemetry reports a successful migration to Sentry telemetry.
// It fetches state to compute duration and overall rate.
func (w *Worker) reportCompletedTelemetry() {
	state, stateErr := w.stateManager.GetState()
	if stateErr != nil || state.StartedAt == nil {
		return
	}
	duration := time.Since(*state.StartedAt)
	dirtyCount, _ := w.stateManager.GetDirtyIDCount()
	var overallRate float64
	if duration.Seconds() > 0 {
		overallRate = float64(state.MigratedRecords) / duration.Seconds()
	}
	w.telemetry.ReportCompleted(state.MigratedRecords, duration, overallRate, dirtyCount)
}

// completeValidation handles the successful validation path.
// After completing, the worker continues running in tail sync mode (issue #2442).
func (w *Worker) completeValidation(_ context.Context) runAction {
	w.logger.Info("validation passed, transitioning to cutover")

	if err := w.stateManager.TransitionToCutover(); err != nil {
		w.logger.Error("failed to transition to cutover", logger.Error(err))
		return runActionContinue
	}

	if err := w.stateManager.Complete(); err != nil {
		w.logger.Error("failed to complete migration", logger.Error(err))
		return runActionContinue
	}

	w.logger.Info("migration completed, entering tail sync mode to catch post-completion detections")

	w.reportCompletedTelemetry()

	// Send completion notification
	if notifService := notification.GetService(); notifService != nil {
		// Build notification fully before broadcast to ensure SSE subscribers see translation keys
		notif := notification.NewNotification(
			notification.TypeSystem,
			notification.PriorityMedium,
			"Database Migration Completed",
			"Migration completed. Please restart BirdNET-Go to switch to the new database.",
		).WithComponent("database").
			WithTitleKey(notification.MsgMigrationCompletedTitle, nil).
			WithMessageKey(notification.MsgMigrationCompletedMessage, nil)

		if err := notifService.CreateWithMetadata(notif); err != nil {
			w.logger.Warn("failed to send migration completion notification", logger.Error(err))
		}
	}

	// Continue running: next iteration will enter tail sync via COMPLETED case
	return runActionContinue
}

// processDirtyIDs fetches and migrates known dirty IDs from the state manager.
// Dirty IDs are records that failed migration previously, the most likely cause of
// count mismatches, and the record an interrupted final drain ended at. Iterates over batches until all dirty IDs are
// processed or no progress is made (to avoid infinite loops on persistent errors).
// Returns the number of dirty IDs reconciled (migrated from legacy, or removed from v2 when
// the legacy row was deleted).
// Returns ctx.Err() if the context is cancelled during processing.
func (w *Worker) processDirtyIDs(ctx context.Context) (int64, error) {
	var totalCaught int64
	for {
		dirtyIDs, err := w.stateManager.GetDirtyIDsBatch(w.batchSize)
		if err != nil {
			w.logger.Warn("failed to fetch dirty IDs for catch-up", logger.Error(err))
			return totalCaught, nil
		}
		if len(dirtyIDs) == 0 {
			break
		}

		w.logger.Info("catch-up: processing dirty IDs batch", logger.Int("count", len(dirtyIDs)))
		batchCaught, err := w.processDirtyIDsBatch(ctx, dirtyIDs)
		totalCaught += batchCaught
		if err != nil {
			return totalCaught, err
		}
		// Stop if no progress was made: remaining IDs have persistent errors
		if batchCaught == 0 {
			break
		}
	}

	if totalCaught > 0 {
		w.logger.Info("catch-up: dirty ID processing complete",
			logger.Int64("records_caught", totalCaught))
	}
	return totalCaught, nil
}

// processDirtyIDsBatch processes a single batch of dirty IDs, migrating each from legacy to
// v2. Returns the count of dirty IDs reconciled in this batch: records migrated, plus ghosts
// removed from v2 when their legacy row was deleted (both count as forward progress).
func (w *Worker) processDirtyIDsBatch(ctx context.Context, dirtyIDs []uint) (int64, error) {
	var caught int64
	for _, dirtyID := range dirtyIDs {
		if dirtyID == 0 {
			_ = w.stateManager.RemoveDirtyID(dirtyID)
			continue
		}

		// Check for cancellation
		select {
		case <-ctx.Done():
			return caught, ctx.Err()
		default:
		}

		// Fetch legacy record using cursor pagination
		// WithMinID returns records with ID > argument, so use dirtyID-1
		filters := datastore.NewDetectionFilters().
			WithMinID(dirtyID - 1).
			WithLimit(1)
		results, _, fetchErr := w.legacy.Search(ctx, filters)
		if fetchErr != nil {
			w.logger.Warn("failed to fetch legacy record for dirty ID, will retry",
				logger.Uint64("id", uint64(dirtyID)),
				logger.Error(fetchErr))
			continue
		}
		if len(results) == 0 || results[0].ID != dirtyID {
			// The legacy row for this dirty ID is gone, so the detection was deleted and any
			// surviving v2 row is an orphan that would resurrect after v2 promotion.
			// Reconcile the v2 side and clear the marker; on any error other than
			// not-found/locked, leave the id dirty for retry.
			if recErr := reconcileDeletedGhost(ctx, w.v2Detection, w.stateManager, dirtyID); recErr != nil {
				w.logger.Warn("failed to reconcile deleted dirty ID in v2, will retry",
					logger.Uint64("id", uint64(dirtyID)),
					logger.Error(recErr))
				continue
			}
			// Count the reconciled ghost as progress so processDirtyIDs does not stop early
			// when a batch contained only deletions.
			w.logger.Debug("dirty ID missing from legacy, reconciled deletion in v2",
				logger.Uint64("id", uint64(dirtyID)))
			caught++
			continue
		}

		// Migrate the record
		if migrateErr := w.migrateRecord(ctx, results[0]); migrateErr != nil {
			w.logger.Warn("failed to migrate dirty ID during catch-up",
				logger.Uint64("id", uint64(dirtyID)),
				logger.Error(migrateErr))
			continue // Leave as dirty for next attempt
		}

		// Successfully migrated: remove from dirty set
		if removeErr := w.stateManager.RemoveDirtyID(dirtyID); removeErr != nil {
			w.logger.Warn("failed to remove dirty ID after migration",
				logger.Uint64("id", uint64(dirtyID)),
				logger.Error(removeErr))
		}
		caught++
	}
	return caught, nil
}

// reconcileDeletedGhost removes from v2 a detection whose legacy row no longer exists and
// clears its dirty marker. Legacy is the source of truth during migration, so a missing
// legacy row means the detection was deleted; a surviving v2 row is an orphan that would
// resurrect after v2 promotion. A row already absent from v2 (ErrDetectionNotFound) needs
// no delete. A locked, user-verified v2 row (ErrDetectionLocked) is never force-deleted;
// its marker is still cleared so the id does not linger in the dirty set and block
// migration validation forever, and the protected row is left in place. Any other delete
// error leaves the marker for a later retry (a non-nil return); it returns nil once the
// marker is cleared or the row was already gone.
func reconcileDeletedGhost(ctx context.Context, v2Repo repository.DetectionRepository, sm *datastoreV2.StateManager, id uint) error {
	if v2Repo == nil || sm == nil {
		return fmt.Errorf("reconcile deleted ghost %d: nil repository or state manager", id)
	}
	if delErr := v2Repo.Delete(ctx, id); delErr != nil &&
		!errors.Is(delErr, repository.ErrDetectionNotFound) && !errors.Is(delErr, repository.ErrDetectionLocked) {
		return delErr
	}
	return sm.RemoveDirtyID(id)
}

// runCatchUp finds and migrates records that exist in legacy but not in V2.
// Unlike processBatch which continues from LastMigratedID, this function
// scans the entire legacy database to find actually missing records, and goes on into
// rows added above its cursor before its last read. The number of reads is limited to
// what the table size at the start of the scan needs plus catchUpMaxGrowthBatches.
// A cancelled context ends the scan. Returns the number of records caught up.
func (w *Worker) runCatchUp(ctx context.Context) (int64, error) {
	var totalCaught int64

	// Phase 1: Process known dirty IDs first, since these are the most likely cause
	// of count mismatches and can be resolved without a full scan.
	dirtyCaught, dirtyErr := w.processDirtyIDs(ctx)
	if dirtyErr != nil {
		return dirtyCaught, dirtyErr
	}
	totalCaught += dirtyCaught

	// Phase 2: Full scan for any remaining missing records.
	var lastID uint
	reachedEnd := false

	maxBatches := int64(catchUpMaxGrowthBatches) // the first read adds the size of the table

	for batch := int64(0); batch < maxBatches; batch++ {
		// Check for cancellation
		select {
		case <-ctx.Done():
			return totalCaught, ctx.Err()
		default:
		}

		// Fetch a batch of legacy records starting from lastID
		filters := datastore.NewDetectionFilters().
			WithMinID(lastID).
			WithLimit(w.catchUpBatchSize)

		results, total, err := w.legacy.Search(ctx, filters)
		if err != nil {
			return totalCaught, fmt.Errorf("failed to fetch legacy records for catch-up: %w", err)
		}
		if batch == 0 {
			maxBatches += total/int64(w.catchUpBatchSize) + 1
		}

		if len(results) == 0 {
			reachedEnd = true
			break // No more records
		}

		// Collect IDs from this batch
		ids := make([]uint, len(results))
		idToResult := make(map[uint]*detection.Result, len(results))
		for i, r := range results {
			ids[i] = r.ID
			idToResult[r.ID] = r
			lastID = r.ID // Track for next batch
		}

		// Find which IDs already exist in V2
		existingIDs, err := w.v2Detection.FilterExistingIDs(ctx, ids)
		if err != nil {
			return totalCaught, fmt.Errorf("failed to filter existing IDs: %w", err)
		}

		// Create set of existing IDs for quick lookup
		existingSet := make(map[uint]bool, len(existingIDs))
		for _, id := range existingIDs {
			existingSet[id] = true
		}

		// Find missing IDs and migrate them
		var migratedInBatch int64
		for i, id := range ids {
			// Rows reached after a cancellation fail and are marked dirty. Checking every
			// batchSize rows limits that to the rest of one block, however large the read is.
			if i > 0 && i%w.batchSize == 0 && ctx.Err() != nil {
				return totalCaught, ctx.Err()
			}

			if existingSet[id] {
				continue // Already exists in V2
			}

			// This record is missing from V2 - migrate it
			r := idToResult[id]
			if err := w.migrateRecord(ctx, r); err != nil {
				w.logger.Warn("failed to migrate missing record during catch-up",
					logger.Uint64("id", uint64(id)),
					logger.Error(err))
				if addErr := w.stateManager.AddDirtyID(id); addErr != nil {
					w.logger.Error("failed to track dirty ID", logger.Uint64("id", uint64(id)), logger.Error(addErr))
				}
				continue
			}
			migratedInBatch++
			totalCaught++
		}

		if migratedInBatch > 0 {
			w.logger.Info("catch-up batch found missing records",
				logger.Int64("migrated", migratedInBatch),
				logger.Int("batch_size", len(results)),
				logger.Int64("batch_number", batch+1))
		}

		// If we processed fewer than batch size, we're done
		if len(results) < w.catchUpBatchSize {
			reachedEnd = true
			break
		}
	}

	if !reachedEnd {
		w.logger.Warn("catch-up exhausted batch budget without completing full scan",
			logger.Int64("max_batches", maxBatches),
			logger.Int("batch_size", w.catchUpBatchSize),
			logger.Int64("records_caught", totalCaught),
		)
	}

	return totalCaught, nil
}

// handleCutoverState handles the cutover state by attempting to complete migration.
// This handles recovery when TransitionToCutover succeeded but Complete failed.
func (w *Worker) handleCutoverState(ctx context.Context) runAction {
	w.logger.Info("in cutover state, attempting to complete migration")

	if err := w.stateManager.Complete(); err != nil {
		w.logger.Error("failed to complete migration from cutover state", logger.Error(err))
		// Use select for responsive backoff - allows stop signals during wait
		select {
		case <-ctx.Done():
			return runActionReturn
		case <-w.stopCh:
			return runActionReturn
		case <-time.After(DefaultErrorBackoff):
			return runActionContinue
		}
	}

	w.logger.Info("migration completed from cutover state, entering tail sync mode")

	w.reportCompletedTelemetry()

	// Send notification that migration has completed
	if notifService := notification.GetService(); notifService != nil {
		// Build notification fully before broadcast to ensure SSE subscribers see translation keys
		notif := notification.NewNotification(
			notification.TypeSystem,
			notification.PriorityMedium,
			"Database Migration Completed",
			"Migration completed. Please restart BirdNET-Go to switch to the new database.",
		).WithComponent("database").
			WithTitleKey(notification.MsgMigrationCompletedTitle, nil).
			WithMessageKey(notification.MsgMigrationCompletedMessage, nil)

		if err := notifService.CreateWithMetadata(notif); err != nil {
			w.logger.Warn("failed to send migration completion notification", logger.Error(err))
		}
	}

	// Continue running: next iteration will enter tail sync via COMPLETED case
	return runActionContinue
}

// finalDrain runs the last tail sync drain on exit unless Abandon was requested.
// It ends early when InterruptDrain is called.
func (w *Worker) finalDrain(reason string) {
	if w.shouldSkipFinalDrain() {
		w.logger.Info("tail sync: migration abandoned, skipping final drain", logger.String("reason", reason))
		return
	}
	w.logger.Info("tail sync: performing final drain", logger.String("reason", reason))

	w.setDraining(true)
	defer w.setDraining(false)

	w.drainLegacyRecords(context.Background())
	if w.isDrainInterrupted() {
		w.logger.Info("tail sync: final drain interrupted before the related data", logger.String("reason", reason))
		return
	}
	w.drainRelatedData(context.Background())
}

// drainRelatedData runs the last related data sync of the final drain: comments
// and predictions from their cursors, then a full review and lock reconcile. It
// runs after the detections drain so the detections the rows belong to are in v2.
func (w *Worker) drainRelatedData(ctx context.Context) {
	if w.relatedMigrator == nil {
		return
	}
	result, err := w.relatedMigrator.interruptible(w.isDrainInterrupted).SyncTail(ctx, true)
	w.logRelatedTailSync(&result, err, operationFinalDrainRelated)
}

// logRelatedTailSync logs the outcome of a related data tail sync.
// datastoreV2.ErrRelatedSyncNotRecorded (related data copied by an older
// version) is logged once per run, other errors on every call.
func (w *Worker) logRelatedTailSync(result *TailSyncResult, err error, operation string) {
	switch {
	case err == nil:
		if result.Blocked {
			w.logger.Debug("related data sync waiting for detections not yet in v2",
				logger.String("operation", operation))
		}
	case errors.Is(err, errDrainInterrupted):
		// The error also names what failed before the interrupt, if anything did.
		w.logger.Info("related data tail sync ended early",
			logger.String("operation", operation),
			logger.Error(err))
	case errors.Is(err, context.Canceled):
		w.logger.Debug("related data tail sync interrupted by shutdown",
			logger.String("operation", operation))
	case errors.Is(err, datastoreV2.ErrRelatedSyncNotRecorded):
		if !w.relatedSyncUnavailableLogged {
			w.relatedSyncUnavailableLogged = true
			w.logger.Info("related data tail sync unavailable: related data was copied by an older version",
				logger.String("operation", operation))
		}
	default:
		w.logger.Warn("related data tail sync failed",
			logger.String("operation", operation),
			logger.Error(err))
	}
}

// syncRelatedTail runs one related data sync of a tail sync cycle. Comments and
// predictions are synced every cycle; reviews and locks on the first cycle after
// the worker starts and then every relatedFullScanInterval. The pass stops
// promptly when the worker is asked to stop; the final drain then continues it.
func (w *Worker) syncRelatedTail(ctx context.Context) {
	if w.relatedMigrator == nil {
		return
	}
	syncCtx, cancel := w.stopAwareContext(ctx)
	defer cancel()

	fullScan := w.lastRelatedFullScan.IsZero() || time.Since(w.lastRelatedFullScan) >= relatedFullScanInterval
	scanStart := time.Now()
	result, err := w.relatedMigrator.SyncTail(syncCtx, fullScan)
	if result.FullScanCompleted {
		w.lastRelatedFullScan = scanStart
	}
	w.logRelatedTailSync(&result, err, operationTailSyncRelated)
}

// stopAwareContext returns a context that ends when ctx ends or the worker is
// asked to stop. The caller must call the returned cancel function.
func (w *Worker) stopAwareContext(ctx context.Context) (context.Context, context.CancelFunc) {
	w.mu.RLock()
	stopCh := w.stopCh
	w.mu.RUnlock()

	stopCtx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-stopCh:
			cancel()
		case <-stopCtx.Done():
		}
	}()
	return stopCtx, cancel
}

// runTailSync runs a single tail sync iteration after migration has completed.
// It checks for legacy records added after the last migrated ID and syncs them
// to v2. This prevents data loss between migration completion and system restart
// (issue #2442).
//
// The method sleeps for tailSyncInterval between checks, responding to stop
// signals during the wait. After the detections it syncs the related data
// (comments, predictions, and periodically reviews and locks). It returns
// runActionReturn on shutdown without draining: run drains once it sees the
// worker was in tail sync mode, except after Abandon. Returns runActionContinue
// to keep the worker loop alive.
func (w *Worker) runTailSync(ctx context.Context) runAction {
	// If legacy repository is not available, nothing to sync
	if w.legacy == nil {
		w.logger.Debug("tail sync: no legacy repository, stopping")
		return runActionReturn
	}

	// Sleep with responsive cancellation. An exit drains (see run), unless the
	// migration is being abandoned (cancel, rollback).
	select {
	case <-ctx.Done():
		return runActionReturn
	case <-w.stopCh:
		return runActionReturn
	case <-time.After(tailSyncInterval):
	}

	// Drain any backlog by processing batches until fewer than batchSize
	// records are returned, then return to the polling loop.
	for {
		synced, done := w.tailSyncBatch(ctx)
		if synced > 0 {
			w.logger.Info("tail sync: migrated post-completion detections",
				logger.Int64("count", synced))
		}
		if done {
			break
		}
		// If no records were synced in a non-empty batch, all records failed.
		// Break to avoid a tight retry loop: failed records are tracked as
		// dirty IDs and will be retried on the next tail sync cycle.
		if synced == 0 {
			w.logger.Warn("tail sync: all records in batch failed, backing off")
			break
		}
		// Check for shutdown between batches
		select {
		case <-ctx.Done():
			return runActionReturn
		case <-w.stopCh:
			return runActionReturn
		default:
		}
	}

	// Retry any dirty IDs accumulated during tail sync. processDirtyIDs is
	// a no-op when no dirty IDs exist (empty query returns immediately).
	if caught, err := w.processDirtyIDs(ctx); err != nil {
		w.logger.Warn("tail sync: dirty ID retry interrupted",
			logger.String("operation", "tail_sync_dirty_id_retry"),
			logger.Int64("recovered_before_error", caught),
			logger.Error(err))
	} else if caught > 0 {
		w.logger.Info("tail sync: recovered dirty IDs",
			logger.String("operation", "tail_sync_dirty_id_retry"),
			logger.Int64("count", caught))
	}

	// Related data goes last: it needs the detections above in v2.
	w.syncRelatedTail(ctx)

	return runActionContinue
}

// tailSyncBatch processes a single batch of post-completion records.
// Returns the number of records synced and whether we've reached the end
// (fewer than batchSize records found, or an error occurred). An interrupt of the
// final drain ends the batch after the row in progress. The rows up to there are
// recorded like those of a complete batch, and the last of them is also marked
// dirty, whether or not it was copied.
func (w *Worker) tailSyncBatch(ctx context.Context) (synced int64, done bool) {
	// Get current migration state to find the watermark
	state, err := w.stateManager.GetState()
	if err != nil {
		w.logger.Warn("tail sync: failed to get migration state", logger.Error(err))
		return 0, true
	}

	// Query legacy for records beyond the last migrated ID
	filters := datastore.NewDetectionFilters().
		WithMinID(state.LastMigratedID).
		WithLimit(w.batchSize)

	results, _, err := w.legacy.Search(ctx, filters)
	if err != nil {
		w.logger.Warn("tail sync: failed to query legacy records", logger.Error(err))
		return 0, true
	}

	if len(results) == 0 {
		return 0, true
	}

	// Migrate each new record to v2. Track lastID for all records (not just
	// successful ones) so LastMigratedID advances past failures. Failed records
	// are tracked as dirty IDs for retry via processDirtyIDs.
	var lastID uint
	for _, result := range results {
		if w.isDrainInterrupted() {
			break
		}
		if result.ID > lastID {
			lastID = result.ID
		}
		if err := w.migrateRecord(ctx, result); err != nil {
			w.logger.Warn("tail sync: failed to migrate record",
				logger.Uint64("id", uint64(result.ID)),
				logger.Error(err))
			// Track as dirty for retry
			if addErr := w.stateManager.AddDirtyID(result.ID); addErr != nil {
				w.logger.Error("tail sync: failed to track dirty ID",
					logger.Uint64("id", uint64(result.ID)),
					logger.Error(addErr))
			}
			continue
		}
		synced++
	}

	// With every detection in v2 and none dirty, the next boot switches to v2 and
	// hides the related rows that the interrupted drain no longer copies. A dirty id
	// keeps that boot on the legacy schema, where the worker can catch up with both.
	if lastID > 0 && w.isDrainInterrupted() {
		if err := w.stateManager.AddDirtyID(lastID); err != nil {
			w.logger.Error("tail sync: failed to mark the last detection of the interrupted drain",
				logger.Uint64("id", uint64(lastID)),
				logger.Error(err))
		}
	}

	// Update the watermark so we don't re-process these records
	if lastID > 0 {
		if err := w.stateManager.IncrementProgress(lastID, synced); err != nil {
			w.logger.Warn("tail sync: failed to update progress", logger.Error(err))
		}
	}

	// If we got fewer than batchSize results, we've reached the end
	return synced, len(results) < w.batchSize
}

// drainLegacyRecords performs a best-effort final sync of any remaining
// legacy records before shutdown. This minimizes the data loss window
// between the last periodic sync and the system restart.
func (w *Worker) drainLegacyRecords(ctx context.Context) {
	var totalSynced int64
	for !w.isDrainInterrupted() {
		synced, done := w.tailSyncBatch(ctx)
		totalSynced += synced
		if done || synced == 0 {
			break
		}
	}
	if totalSynced > 0 {
		w.logger.Info("tail sync: final drain migrated records",
			logger.Int64("count", totalSynced))
	}
}

// handleMigratingState processes a batch of records.
func (w *Worker) handleMigratingState(ctx context.Context) runAction {
	batchStart := time.Now()
	batch, err := w.processBatch(ctx)
	batchDuration := time.Since(batchStart)

	if err != nil {
		return w.handleBatchError(ctx, err, batch)
	}

	w.resetConsecutiveErrors()

	if batch.migrated == 0 && batch.lastID == 0 {
		w.transitionToValidation(ctx)
		return runActionContinue
	}

	w.updateBatchProgress(batch, batchDuration)
	time.Sleep(w.sleepBetween)
	return runActionContinue
}

// handleBatchError handles errors from batch processing.
func (w *Worker) handleBatchError(ctx context.Context, err error, batch batchResult) runAction {
	if errors.Is(err, ErrMigrationPaused) || errors.Is(err, ErrMigrationCancelled) {
		if batch.lastID > 0 {
			if updateErr := w.stateManager.IncrementProgress(batch.lastID, int64(batch.migrated)); updateErr != nil {
				w.logger.Warn("failed to update progress on pause", logger.Error(updateErr))
			}
		}
		return runActionContinue
	}
	if w.handleError(err, "batch processing failed") {
		return runActionReturn
	}
	w.waitErrorBackoff(ctx)
	return runActionContinue
}

// waitErrorBackoff waits before the worker tries again after an error. A stop or
// a cancelled run context ends the wait.
func (w *Worker) waitErrorBackoff(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-w.stopCh:
	case <-time.After(DefaultErrorBackoff):
	}
}

// resetConsecutiveErrors resets the consecutive error counter.
func (w *Worker) resetConsecutiveErrors() {
	w.mu.Lock()
	w.consecutiveErrors = 0
	w.mu.Unlock()
}

// failOnValidation transitions migration to FAILED state after validation fails.
// The worker is paused internally so the goroutine blocks waiting for a retry signal.
func (w *Worker) failOnValidation() {
	if failErr := w.stateManager.Fail(); failErr != nil {
		w.logger.Warn("failed to transition to failed state after validation failure", logger.Error(failErr))
	}
	w.mu.Lock()
	w.paused = true
	w.mu.Unlock()
}

// transitionToValidation transitions to the validating state.
// Handles the case where we're still in dual_write by transitioning through migrating first.
// The ctx parameter is used as the parent context for related data migration, ensuring
// cancellation from Start(ctx) propagates to the migration.
// When an auxiliary migrator is configured, its outcome is recorded in the same
// UPDATE as the transition; it never changes whether the transition happens.
func (w *Worker) transitionToValidation(ctx context.Context) {
	w.logger.Info("migration complete, starting validation")

	// Get current state to handle dual_write → migrating → validating transition
	state, err := w.stateManager.GetState()
	if err != nil {
		w.logger.Error("failed to get state for validation transition", logger.Error(err))
		return
	}

	// If still in dual_write, transition to migrating first
	if state.State == entities.MigrationStatusDualWrite {
		if err := w.stateManager.TransitionToMigrating(); err != nil {
			w.logger.Error("failed to transition to migrating", logger.Error(err))
			return
		}
		w.logger.Info("transitioned from dual_write to migrating")
	}

	// Migrate related data (reviews, comments, locks, predictions) before validation
	if w.relatedMigrator != nil {
		// Note: MigrateAll handles phase transitions via SetPhaseWithProgress
		// which properly sets both phase name and phase_number/total_phases

		// Create context that cancels on shutdown OR when caller context is cancelled
		migrateCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			select {
			case <-w.stopCh:
				cancel()
			case <-migrateCtx.Done():
				// Parent context cancelled
			case <-done:
			}
		}()

		migrateErr := w.relatedMigrator.MigrateAll(migrateCtx)
		close(done)
		cancel() // Cleanup context resources

		if migrateErr != nil {
			w.logger.Error("related data migration failed", logger.Error(migrateErr))
			// Persist error in state so operators can see it in API/UI
			if setErr := w.stateManager.SetRelatedDataError(migrateErr.Error()); setErr != nil {
				w.logger.Warn("failed to persist related data error", logger.Error(setErr))
			}
			// Continue to validation - related data is non-fatal but now tracked
		}
	}

	// Migrate auxiliary data (weather, thresholds, image cache, notifications)
	var (
		auxStatus entities.AuxiliaryDataStatus
		auxMsg    string
	)
	if w.auxiliaryMigrator != nil {
		w.logger.Info("starting auxiliary data migration")

		// Create context that cancels on shutdown OR when caller context is cancelled
		auxCtx, auxCancel := context.WithCancel(ctx)
		auxDone := make(chan struct{})
		go func() {
			select {
			case <-w.stopCh:
				auxCancel()
			case <-auxCtx.Done():
				// Parent context cancelled
			case <-auxDone:
			}
		}()

		auxResult, auxErr := w.auxiliaryMigrator.MigrateAll(auxCtx)
		close(auxDone)
		auxCancel() // Cleanup context resources

		if auxErr != nil {
			w.logger.Error("auxiliary data migration failed", logger.Error(auxErr))
		} else if auxResult != nil {
			w.logger.Info("auxiliary data migration completed",
				logger.Int("image_caches_migrated", auxResult.ImageCaches.Migrated),
				logger.Int("thresholds_migrated", auxResult.Thresholds.Migrated),
				logger.Int("weather_daily_migrated", auxResult.Weather.DailyEventsMigrated),
				logger.Int("weather_hourly_migrated", auxResult.Weather.HourlyWeatherMigrated),
				logger.Int("notifications_migrated", auxResult.Notifications.Migrated))

			if auxResult.HasErrors() {
				auxResult.LogErrors(w.logger)
			}
		}

		auxStatus, auxMsg = auxiliaryOutcome(auxResult, auxErr)
		w.logger.Info("auxiliary data outcome", logger.String("status", string(auxStatus)))
	}

	// Clear the phase after related data migration (also resets phase_number/total_phases)
	if err := w.stateManager.SetPhaseWithProgress(entities.MigrationPhaseNone, 0, 0, 0); err != nil {
		w.logger.Warn("failed to clear migration phase", logger.Error(err))
	}

	// Now transition to validating, recording the auxiliary outcome in the same
	// UPDATE so it exists only if this transition happened after the run above.
	var transitionErr error
	if w.auxiliaryMigrator != nil {
		transitionErr = w.stateManager.TransitionToValidatingWithAuxiliaryOutcome(auxStatus, auxMsg)
	} else {
		transitionErr = w.stateManager.TransitionToValidating()
	}
	if transitionErr != nil {
		w.logger.Error("failed to transition to validating", logger.Error(transitionErr))
	}
}

// auxRunFailedSummary is the persisted summary when the auxiliary migration returned
// an error instead of a result.
const auxRunFailedSummary = "auxiliary migration could not run"

// auxiliaryOutcome maps the auxiliary migration result to the status and error
// summary persisted with the validating transition. A MigrateAll error means the
// run did not copy anything reliably and is recorded as failed. The persisted
// summary is a fixed message because it is shown in the status API and the support
// dump, and an error text can carry paths or credentials; the caller logs the error.
func auxiliaryOutcome(result *AuxiliaryMigrationResult, err error) (status entities.AuxiliaryDataStatus, summary string) {
	if err != nil {
		return entities.AuxiliaryDataStatusFailed, auxRunFailedSummary
	}
	if result == nil {
		return entities.AuxiliaryDataStatusFailed, "auxiliary migration returned no result"
	}
	return result.Outcome()
}

// updateBatchProgress records rate sample and updates progress.
func (w *Worker) updateBatchProgress(batch batchResult, duration time.Duration) {
	if batch.migrated > 0 {
		w.recordRateSample(int64(batch.migrated), duration)
	}
	if batch.lastID > 0 {
		if err := w.stateManager.IncrementProgress(batch.lastID, int64(batch.migrated)); err != nil {
			w.logger.Warn("failed to update progress", logger.Error(err))
		}
	}

	// Track records for periodic progress logging
	w.recordsSinceLastLog += int64(batch.migrated)

	// Log progress periodically (every 10 seconds or 1000 records)
	shouldLog := time.Since(w.lastProgressLog) >= ProgressLogInterval ||
		w.recordsSinceLastLog >= ProgressLogRecordThreshold

	if shouldLog && batch.migrated > 0 {
		state, err := w.stateManager.GetState()
		if err == nil {
			percent := float64(0)
			if state.TotalRecords > 0 {
				percent = float64(state.MigratedRecords) / float64(state.TotalRecords) * 100
			}
			rate := w.GetMigrationRate()
			w.logger.Info("migration progress",
				logger.Int64("migrated_records", state.MigratedRecords),
				logger.Int64("total_records", state.TotalRecords),
				logger.Float64("percent", percent),
				logger.Float64("records_per_second", rate))
		}
		w.lastProgressLog = time.Now()
		w.recordsSinceLastLog = 0
	}
}

// handleError increments the consecutive error counter and auto-pauses if threshold exceeded.
// Returns true if migration was auto-paused.
func (w *Worker) handleError(err error, msg string) bool {
	w.mu.Lock()
	w.consecutiveErrors++
	count := w.consecutiveErrors
	maxErrors := w.maxConsecErrors
	w.lastError = err
	w.mu.Unlock()

	w.logger.Error(msg, logger.Error(err), logger.Int("consecutive_errors", count))

	if count >= maxErrors {
		w.logger.Error("too many consecutive errors, auto-pausing migration",
			logger.Int("count", count), logger.Int("threshold", maxErrors))

		// Record the error in state
		errMsg := fmt.Sprintf("auto-paused after %d consecutive errors: %v", count, err)
		if setErr := w.stateManager.SetError(errMsg); setErr != nil {
			w.logger.Warn("failed to set error in state", logger.Error(setErr))
		}

		// Pause via state manager
		if pauseErr := w.stateManager.Pause(); pauseErr != nil {
			w.logger.Warn("failed to pause via state manager", logger.Error(pauseErr))
		}

		// Send notification about the error
		if notifService := notification.GetService(); notifService != nil {
			// Build notification fully before broadcast to ensure SSE subscribers see translation keys
			notif := notification.NewNotification(
				notification.TypeWarning,
				notification.PriorityHigh,
				"Database Migration Error",
				fmt.Sprintf("Migration paused due to errors. Check logs and try resuming. Error: %v", err),
			).WithComponent("database").
				WithTitleKey(notification.MsgMigrationErrorTitle, nil).
				WithMessageKey(notification.MsgMigrationErrorMessage, nil)

			if notifErr := notifService.CreateWithMetadata(notif); notifErr != nil {
				w.logger.Warn("failed to send migration error notification", logger.Error(notifErr))
			}
		}

		// Report auto-pause to telemetry
		if state, stateErr := w.stateManager.GetState(); stateErr == nil {
			w.telemetry.ReportAutoPaused(count, err, state.MigratedRecords, state.TotalRecords)
		}

		// Set local paused state
		w.mu.Lock()
		w.paused = true
		w.mu.Unlock()

		return true
	}
	return false
}

// validateWithCounts performs validation and returns the counts for recovery logic.
// Returns legacy count, v2 count, and error if validation fails.
func (w *Worker) validateWithCounts(ctx context.Context) (legacyCount, v2Count int64, err error) {
	w.logger.Info("starting migration validation")

	// Count legacy records
	legacyCount, err = w.countLegacyRecords(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to count legacy records: %w", err)
	}

	// Count V2 records
	v2Count, err = w.v2Detection.CountAll(ctx)
	if err != nil {
		return legacyCount, 0, fmt.Errorf("failed to count v2 records: %w", err)
	}

	w.logger.Info("validation record counts",
		logger.Int64("legacy", legacyCount),
		logger.Int64("v2", v2Count))

	// V2 should have at least as many records as legacy (it can have more, for example a locked v2 row kept after its legacy row was deleted)
	if v2Count < legacyCount {
		return legacyCount, v2Count, fmt.Errorf("v2 count (%d) is less than legacy count (%d)", v2Count, legacyCount)
	}

	// Check for dirty IDs
	dirtyCount, err := w.stateManager.GetDirtyIDCount()
	if err != nil {
		return legacyCount, v2Count, fmt.Errorf("failed to get dirty ID count: %w", err)
	}

	if dirtyCount > 0 {
		return legacyCount, v2Count, fmt.Errorf("%d records failed to migrate (dirty IDs)", dirtyCount)
	}

	w.logger.Info("validation passed",
		logger.Int64("legacy_count", legacyCount),
		logger.Int64("v2_count", v2Count),
		logger.Int64("dirty_count", dirtyCount))

	return legacyCount, v2Count, nil
}

// countLegacyRecords returns the total number of records in the legacy database.
func (w *Worker) countLegacyRecords(ctx context.Context) (int64, error) {
	// Use CountAll for a lightweight count that doesn't trigger preloads
	return w.legacy.CountAll(ctx)
}

// recordRateSample records a batch timing for rate calculation.
func (w *Worker) recordRateSample(records int64, duration time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.rateSamples[w.rateIndex] = rateSample{
		records:  records,
		duration: duration,
	}
	w.rateIndex = (w.rateIndex + 1) % len(w.rateSamples)
}

// GetMigrationRate returns the current migration rate in records per second.
// Uses a sliding window for accurate estimates that ignore past pauses.
func (w *Worker) GetMigrationRate() float64 {
	w.mu.RLock()
	defer w.mu.RUnlock()

	var totalRecords int64
	var totalDuration time.Duration

	for _, sample := range w.rateSamples {
		if sample.duration > 0 {
			totalRecords += sample.records
			totalDuration += sample.duration
		}
	}

	if totalDuration == 0 {
		return 0
	}

	return float64(totalRecords) / totalDuration.Seconds()
}

// EstimateRemainingTime returns the estimated remaining time based on current rate.
// Returns nil if rate cannot be calculated.
func (w *Worker) EstimateRemainingTime() *time.Duration {
	rate := w.GetMigrationRate()
	if rate <= 0 {
		return nil
	}

	state, err := w.stateManager.GetState()
	if err != nil {
		return nil
	}

	remaining := state.TotalRecords - state.MigratedRecords
	if remaining <= 0 {
		zero := time.Duration(0)
		return &zero
	}

	seconds := float64(remaining) / rate
	duration := time.Duration(seconds * float64(time.Second))
	return &duration
}

// batchResult contains the results of a migration batch.
type batchResult struct {
	migrated   int
	lastID     uint
	incomplete bool // true if batch was interrupted by pause/stop
}

// processBatch migrates a batch of records from legacy to v2.
// Returns the number of records migrated and the highest ID processed.
func (w *Worker) processBatch(ctx context.Context) (batchResult, error) {
	// Get the last migrated ID from the state manager (NOT from V2 table).
	// CRITICAL: We must use state.LastMigratedID because V2 can hold
	// rows above the watermark (for example from catch-up or tail sync). Querying
	// MAX(legacy_id) from V2 would then run ahead of the watermark, causing the
	// worker to incorrectly believe all historical records have been migrated.
	state, err := w.stateManager.GetState()
	if err != nil {
		return batchResult{}, fmt.Errorf("failed to get migration state: %w", err)
	}
	lastID := state.LastMigratedID

	// Use cursor-based pagination with MinID to fetch records after lastID
	// This ensures we get the next batch of records ordered by ID ascending
	filters := datastore.NewDetectionFilters().
		WithMinID(lastID).
		WithLimit(w.batchSize)

	results, _, err := w.legacy.Search(ctx, filters)
	if err != nil {
		return batchResult{}, fmt.Errorf("failed to fetch legacy records: %w", err)
	}

	if len(results) == 0 {
		return batchResult{}, nil
	}

	// Use batch mode for MySQL (much more efficient with network latency)
	if w.useBatchMode {
		return w.processBatchEfficient(ctx, results)
	}

	// Default: process each record individually (works well for SQLite)
	return w.processBatchSequential(ctx, results)
}

// processBatchSequential processes records one at a time (efficient for SQLite).
func (w *Worker) processBatchSequential(ctx context.Context, results []*detection.Result) (batchResult, error) {
	var result batchResult
	var batchFailures int
	var firstError error

	for _, r := range results {
		// Check for pause/stop
		select {
		case <-ctx.Done():
			result.incomplete = true
			return result, ctx.Err()
		case <-w.stopCh:
			result.incomplete = true
			return result, ErrMigrationCancelled
		default:
		}

		w.mu.RLock()
		paused := w.paused
		w.mu.RUnlock()
		if paused {
			result.incomplete = true
			return result, ErrMigrationPaused
		}

		if err := w.migrateRecord(ctx, r); err != nil {
			batchFailures++
			if firstError == nil {
				firstError = err
			}
			w.logger.Warn("failed to migrate record", logger.Uint64("id", uint64(r.ID)), logger.Error(err))
			if addErr := w.stateManager.AddDirtyID(r.ID); addErr != nil {
				w.logger.Error("failed to track dirty ID", logger.Uint64("id", uint64(r.ID)), logger.Error(addErr))
			}
			result.lastID = r.ID
			continue
		}
		result.migrated++
		result.lastID = r.ID
	}

	if batchFailures == len(results) && len(results) > 0 {
		return result, fmt.Errorf("systemic failure: all %d records in batch failed: %w", len(results), firstError)
	}

	return result, nil
}

// processBatchEfficient uses bulk operations to minimize database round-trips.
// This is much faster for MySQL where network latency dominates.
func (w *Worker) processBatchEfficient(ctx context.Context, results []*detection.Result) (batchResult, error) {
	var result batchResult

	// Check for pause/stop before processing
	if interrupted, err := w.checkBatchInterruption(ctx); interrupted {
		result.incomplete = true
		return result, err
	}

	// Collect all IDs and set last ID
	ids := make([]uint, len(results))
	for i, r := range results {
		ids[i] = r.ID
		result.lastID = r.ID
	}

	// Query which IDs exist and which are locked (2 queries vs N*2)
	existingIDs, lockedIDs, err := w.v2Detection.GetExistingAndLockedIDs(ctx, ids)
	if err != nil {
		return result, fmt.Errorf("failed to check existing IDs: %w", err)
	}

	// Categorize records
	newRecords, updateRecords, skippedLocked := w.categorizeRecords(results, existingIDs, lockedIDs)
	result.migrated += skippedLocked // Locked records count as migrated

	// Batch insert new records
	if len(newRecords) > 0 {
		migrated, err := w.batchInsertNewRecords(ctx, newRecords)
		result.migrated += migrated
		if err != nil {
			return result, err
		}
	}

	// Update existing unlocked records
	result.migrated += w.updateExistingRecords(ctx, updateRecords)

	if skippedLocked > 0 {
		w.logger.Debug("skipped locked detections in batch", logger.Int("count", skippedLocked))
	}

	return result, nil
}

// checkBatchInterruption checks if batch should be interrupted due to pause/stop/cancel.
func (w *Worker) checkBatchInterruption(ctx context.Context) (bool, error) {
	select {
	case <-ctx.Done():
		return true, ctx.Err()
	case <-w.stopCh:
		return true, ErrMigrationCancelled
	default:
	}

	w.mu.RLock()
	paused := w.paused
	w.mu.RUnlock()
	if paused {
		return true, ErrMigrationPaused
	}
	return false, nil
}

// categorizeRecords separates records into new, existing-unlocked, and locked categories.
func (w *Worker) categorizeRecords(results []*detection.Result, existingIDs, lockedIDs map[uint]bool) (
	newRecords, updateRecords []*detection.Result, skippedLocked int,
) {
	for _, r := range results {
		if lockedIDs[r.ID] {
			skippedLocked++
			continue
		}
		if existingIDs[r.ID] {
			updateRecords = append(updateRecords, r)
		} else {
			newRecords = append(newRecords, r)
		}
	}
	return
}

// batchInsertNewRecords converts and inserts new records in batch.
// Returns number migrated and any systemic error.
func (w *Worker) batchInsertNewRecords(ctx context.Context, records []*detection.Result) (int, error) {
	newDets := make([]*entities.Detection, 0, len(records))
	var conversionErrors int
	var firstConvErr error

	for _, r := range records {
		det, convErr := w.convertToV2Detection(ctx, r)
		if convErr != nil {
			conversionErrors++
			if firstConvErr == nil {
				firstConvErr = convErr
			}
			w.logger.Warn("failed to convert record", logger.Uint64("id", uint64(r.ID)), logger.Error(convErr))
			w.trackDirtyID(r.ID)
			continue
		}
		newDets = append(newDets, det)
	}

	// Batch insert all new detections
	migrated := 0
	if len(newDets) > 0 {
		if insertErr := w.v2Detection.SaveBatchWithIDs(ctx, newDets); insertErr != nil {
			// Fall back to individual inserts to identify which ones fail
			w.logger.Warn("batch insert failed, falling back to individual inserts", logger.Error(insertErr))
			migrated = w.insertRecordsIndividually(ctx, newDets)
		} else {
			migrated = len(newDets)
		}
	}

	// Handle systemic conversion failures
	if conversionErrors == len(records) && len(records) > 0 {
		return migrated, fmt.Errorf("systemic failure: all %d new records failed conversion: %w", len(records), firstConvErr)
	}

	return migrated, nil
}

// insertRecordsIndividually saves records one at a time when batch insert fails.
func (w *Worker) insertRecordsIndividually(ctx context.Context, dets []*entities.Detection) int {
	migrated := 0
	for _, det := range dets {
		if saveErr := w.v2Detection.SaveWithID(ctx, det); saveErr != nil {
			w.logger.Warn("failed to save record", logger.Uint64("id", uint64(det.ID)), logger.Error(saveErr))
			w.trackDirtyID(det.ID)
		} else {
			migrated++
		}
	}
	return migrated
}

// updateExistingRecords updates existing unlocked records. Returns count migrated.
func (w *Worker) updateExistingRecords(ctx context.Context, records []*detection.Result) int {
	migrated := 0
	for _, r := range records {
		det, convErr := w.convertToV2Detection(ctx, r)
		if convErr != nil {
			w.logger.Warn("failed to convert record for update", logger.Uint64("id", uint64(r.ID)), logger.Error(convErr))
			w.trackDirtyID(r.ID)
			continue
		}

		updates := map[string]any{
			"label_id":   det.LabelID,
			"model_id":   det.ModelID,
			"confidence": det.Confidence,
		}
		if det.SourceID != nil {
			updates["source_id"] = *det.SourceID
		}
		if det.ClipName != nil {
			updates["clip_name"] = *det.ClipName
			// Keep clip_name and spectrogram_clip_name mutually exclusive.
			updates["spectrogram_clip_name"] = nil
		}
		// clip_sample_rate is deliberately not touched: the legacy table has no such
		// column, so the migration has nothing to copy and must not clear a stored value.

		if updateErr := w.v2Detection.Update(ctx, r.ID, updates); updateErr != nil {
			w.logger.Warn("failed to update record", logger.Uint64("id", uint64(r.ID)), logger.Error(updateErr))
			w.trackDirtyID(r.ID)
			continue
		}
		migrated++
	}
	return migrated
}

// trackDirtyID adds an ID to the dirty ID list for later reconciliation.
func (w *Worker) trackDirtyID(id uint) {
	if addErr := w.stateManager.AddDirtyID(id); addErr != nil {
		w.logger.Error("failed to track dirty ID", logger.Uint64("id", uint64(id)), logger.Error(addErr))
	}
}

// migrateRecord converts and saves a single legacy record to v2.
func (w *Worker) migrateRecord(ctx context.Context, result *detection.Result) error {
	// Convert to v2 entity
	det, err := w.convertToV2Detection(ctx, result)
	if err != nil {
		return fmt.Errorf("conversion failed: %w", err)
	}

	// Check if record already exists in V2 (from an earlier pass)
	existing, err := w.v2Detection.Get(ctx, result.ID)
	if err == nil && existing != nil {
		// Record already exists - check if it's locked
		locked, lockErr := w.v2Detection.IsLocked(ctx, result.ID)
		if lockErr == nil && locked {
			// Locked detections are user-verified; skip update and consider migrated
			w.logger.Debug("skipping update for locked detection",
				logger.Uint64("id", uint64(result.ID)))
			return nil
		}

		// Update existing unlocked record - legacy is source of truth during migration
		updates := map[string]any{
			"label_id":   det.LabelID,
			"model_id":   det.ModelID,
			"confidence": det.Confidence,
		}
		if det.SourceID != nil {
			updates["source_id"] = *det.SourceID
		}
		if det.ClipName != nil {
			updates["clip_name"] = *det.ClipName
			// Keep clip_name and spectrogram_clip_name mutually exclusive.
			updates["spectrogram_clip_name"] = nil
		}
		// clip_sample_rate is left untouched here too (see the update above).
		return w.v2Detection.Update(ctx, result.ID, updates)
	}

	// Create new record with specific ID
	return w.v2Detection.SaveWithID(ctx, det)
}

// conversionDeps returns the dependencies for shared conversion functions.
func (w *Worker) conversionDeps() *repository.ConversionDeps {
	deps := &repository.ConversionDeps{
		LabelRepo:          w.labelRepo,
		ModelRepo:          w.modelRepo,
		SourceRepo:         w.sourceRepo,
		Logger:             w.logger,
		SpeciesLabelTypeID: w.speciesLabelTypeID,
	}
	if w.avesClassID != nil {
		deps.AvesClassID = *w.avesClassID
	}
	if w.chiropteraClassID != nil {
		deps.ChiropteraClassID = *w.chiropteraClassID
	}
	return deps
}

// convertToV2Detection converts a domain Result to a v2 Detection entity.
func (w *Worker) convertToV2Detection(ctx context.Context, result *detection.Result) (*entities.Detection, error) {
	return repository.ConvertToV2Detection(ctx, result, w.conversionDeps())
}
