package jobqueue

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/privacy"
)

// Configuration constants
const (
	// defaultExecutionCapacity bounds concurrent actions, including timed-out
	// attempts that have not returned. It applies across stop/start cycles.
	defaultExecutionCapacity = 2

	// DefaultJobExecutionTimeout is the default timeout for job execution
	DefaultJobExecutionTimeout = 30 * time.Second

	// abandonedAttemptCeiling is how long a job waits for an attempt that
	// overran its timeout before it fails without starting another attempt.
	// It is well above the slowest bounded action (BirdWeather: a 60s encode
	// plus two 45s requests).
	abandonedAttemptCeiling = 10 * time.Minute

	// MaxActionStatsEntries is the maximum number of action stats to keep in memory
	// Older entries will be removed to prevent unbounded memory growth
	MaxActionStatsEntries = 1000

	// ActionStatsTargetSize is the target size after cleanup (with hysteresis margin)
	// Set to 80% of max to avoid repeated cleanup triggers
	ActionStatsTargetSize = int(MaxActionStatsEntries * 0.8)

	// MinStopTimeout is the minimum grace period enforced inside
	// StopWithTimeout when a caller passes a zero or negative timeout. The
	// canonical caller (processor shutdown) already floors the timeout at
	// its own MinJobQueueGracePeriod, but this constant provides a safety
	// net for any future caller and prevents a 0s select-case fallthrough
	// that would report "timed out waiting for jobs to complete after 0s"
	// to telemetry even though the shutdown is behaving correctly.
	MinStopTimeout = 500 * time.Millisecond
)

// JobQueue manages a queue of jobs that can be retried
type JobQueue struct {
	jobs               []*Job
	mu                 sync.Mutex
	stats              JobStats
	stopCh             chan struct{}
	runningJobs        sync.WaitGroup // Track running jobs for graceful shutdown
	executionSlots     chan struct{}  // Reservations stay occupied until the action returns
	slotFreed          chan struct{}  // Wakes processJobs when a slot is released; survives stop/start
	isRunning          bool
	maxJobs            int  // Maximum number of pending jobs in the queue
	droppedJobs        int  // Counter for jobs dropped due to queue full
	logAllSuccesses    bool // Whether to log all successful jobs, not just retries
	allowJobDropping   bool // Whether dropping oldest job is allowed when queue is full
	processCancel      context.CancelFunc
	processingInterval time.Duration // Interval for the processing ticker (for testing)
	clock              Clock         // Clock interface for time-related operations
}

// NewJobQueue creates a new job queue with default settings
func NewJobQueue() *JobQueue {
	return NewJobQueueWithOptions(1000, false)
}

// NewJobQueueWithOptions creates a new job queue with custom settings.
// A non-positive maxJobs is clamped to 1 so callers cannot silently produce
// a queue that rejects every Enqueue with ErrQueueFull.
func NewJobQueueWithOptions(maxJobs int, logAllSuccesses bool) *JobQueue {
	if maxJobs < 1 {
		maxJobs = 1
	}
	return &JobQueue{
		jobs:               make([]*Job, 0),
		stopCh:             make(chan struct{}),
		executionSlots:     make(chan struct{}, defaultExecutionCapacity),
		slotFreed:          make(chan struct{}, 1),
		maxJobs:            maxJobs,
		logAllSuccesses:    logAllSuccesses,
		allowJobDropping:   true,            // Default to allowing job dropping when queue is full
		processingInterval: 1 * time.Second, // Default processing interval
		clock:              &RealClock{},    // Use the real clock by default
		stats: JobStats{
			ActionStats: make(map[string]ActionStats),
		},
	}
}

// SetProcessingInterval sets the processing interval for testing purposes
func (q *JobQueue) SetProcessingInterval(interval time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.processingInterval = interval
}

// SetClock sets a custom clock implementation for testing purposes
func (q *JobQueue) SetClock(clock Clock) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.clock = clock
}

// SetAllowJobDropping sets whether jobs can be dropped when queue is full.
// Primarily used for testing scenarios.
func (q *JobQueue) SetAllowJobDropping(allow bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.allowJobDropping = allow
}

// Start starts the job queue processing
func (q *JobQueue) Start() {
	q.StartWithContext(context.Background())
}

// StartWithContext starts the job queue processing with a context
func (q *JobQueue) StartWithContext(ctx context.Context) {
	q.mu.Lock()
	if q.isRunning {
		q.mu.Unlock()
		return
	}
	q.isRunning = true
	q.stopCh = make(chan struct{}) // Ensure we have a fresh stop channel
	q.mu.Unlock()

	// Create a derived context that we can cancel when stopping
	processCtx, cancel := context.WithCancel(ctx)

	// Store the cancel function to be called during shutdown
	q.mu.Lock()
	q.processCancel = cancel
	q.mu.Unlock()

	go q.processJobs(processCtx)
}

// Stop stops the job queue processing
func (q *JobQueue) Stop() error {
	return q.StopWithTimeout(10 * time.Second)
}

// StopWithTimeout stops the job queue processing with a timeout.
//
// If the supplied timeout is zero or negative, it is silently floored to
// MinStopTimeout. This matters during shutdown: callers commonly derive the
// timeout from context.Deadline()-time.Now(), which can already be
// non-positive by the time Stop runs. Without a floor, the select below
// returns immediately with a "timed out waiting for jobs to complete after
// 0s" error that gets reported to telemetry even though the shutdown is
// behaving correctly.
func (q *JobQueue) StopWithTimeout(timeout time.Duration) error {
	if timeout <= 0 {
		timeout = MinStopTimeout
	}

	q.mu.Lock()
	if !q.isRunning {
		q.mu.Unlock()
		return nil
	}
	q.isRunning = false

	// Cancel the processing context if available
	if q.processCancel != nil {
		q.processCancel()
		q.processCancel = nil
	}

	// Signal the processor to stop via channel as well (for backward compatibility)
	close(q.stopCh)
	q.mu.Unlock()

	// Wait for all running jobs to complete with timeout
	c := make(chan struct{})
	go func() {
		q.runningJobs.Wait()
		close(c)
	}()

	select {
	case <-c:
		return nil
	case <-q.clock.After(timeout):
		return errors.Newf("timed out waiting for jobs to complete after %v", timeout).
			Component("analysis.jobqueue").
			Category(errors.CategoryTimeout).
			Context("operation", "stop_with_timeout").
			Context("timeout", timeout).
			Build()
	}
}

// getActionKey returns a unique key for an action based on its type and description
func getActionKey(action Action) string {
	typeName := fmt.Sprintf("%T", action)
	description := action.GetDescription()

	// Escape any colons in the description to avoid ambiguity when splitting
	escapedDescription := strings.ReplaceAll(description, ":", "\\:")

	// Combine type name and description to create a unique key
	// This ensures different actions with the same type but different descriptions
	// get separate statistics entries
	return fmt.Sprintf("%s:%s", typeName, escapedDescription)
}

// Enqueue adds a job to the queue
func (q *JobQueue) Enqueue(ctx context.Context, action Action, data any, config RetryConfig) (*Job, error) {
	if action == nil {
		return nil, ErrNilAction
	}

	// Registered before the lock so it runs after the deferred unlock: the
	// handler may take the lock again or do slow work.
	var dropped *Job
	defer func() {
		if dropped == nil {
			return
		}
		if h, ok := dropped.Action.(DropHandler); ok {
			h.OnDropped()
		}
	}()

	q.mu.Lock()
	defer q.mu.Unlock()

	// Check if queue is running
	if !q.isRunning {
		return nil, ErrQueueStopped
	}

	// Check if queue is full and handle accordingly
	if len(q.jobs) >= q.maxJobs {
		// If DropOldestOnFull is enabled, try to make room
		if dropped = q.dropOldestPendingJob(ctx); dropped == nil {
			// Could not drop any job, queue is full
			q.droppedJobs++
			q.stats.DroppedJobs++

			// Update action-specific stats for dropped job
			actionKey, stats := q.getOrInitActionStatsLocked(action, action.GetDescription())
			stats.Dropped++
			q.stats.ActionStats[actionKey] = stats

			return nil, errors.New(ErrQueueFull).
				Context("operation", "enqueue").
				Context("max_jobs", q.maxJobs).
				Context("current_jobs", len(q.jobs)).
				Context("action_type", action.GetDescription()).
				Build()
		}
	}

	// Generate a UUID v4 for the job ID, truncated to 8 characters
	uuidStr := uuid.New().String()
	shortUUID := uuidStr[:8] // Take first 8 characters of the UUID

	// Pre-allocate ID string to reduce memory allocations
	now := q.clock.Now()

	// A disabled retry config means one attempt, whatever MaxRetries holds.
	maxAttempts := 1
	if config.Enabled {
		maxAttempts = config.MaxRetries + 1
	}

	job := &Job{
		ID:          shortUUID,
		Action:      action,
		Data:        data,
		MaxAttempts: maxAttempts,
		CreatedAt:   now,
		NextRetryAt: now, // Ready to run immediately
		Status:      JobStatusPending,
		Config:      config,
	}

	q.jobs = append(q.jobs, job)
	q.stats.TotalJobs++

	// Update action-specific stats
	actionKey, stats := q.getOrInitActionStatsLocked(action, action.GetDescription())
	stats.Attempted++
	q.stats.ActionStats[actionKey] = stats

	return job, nil
}

// dropOldestPendingJob removes the oldest pending job from the queue
// to make room for a new job. It returns the dropped job, or nil when no job
// could be dropped. A pending job has never started an attempt.
//
// Performance: O(N) scan through jobs. Acceptable for default maxJobs=1000.
// If maxJobs is set significantly higher and queue-full scenarios are common,
// consider using a min-heap ordered by CreatedAt for O(log N) removal.
//
// IMPORTANT: This method must be called with q.mu already locked.
func (q *JobQueue) dropOldestPendingJob(ctx context.Context) *Job {
	// For testing queue overflow, respect the allowJobDropping setting
	if !q.allowJobDropping {
		return nil
	}

	// Find the oldest pending job
	oldestIdx := -1
	var oldestTime time.Time

	for i, job := range q.jobs {
		// Skip jobs that are exempt from dropping
		if job.TestExemptFromDropping {
			continue
		}

		if job.Status == JobStatusPending {
			if oldestIdx == -1 || job.CreatedAt.Before(oldestTime) {
				oldestIdx = i
				oldestTime = job.CreatedAt
			}
		}
	}

	if oldestIdx == -1 {
		// No pending jobs found
		return nil
	}

	// Remove the oldest job
	oldestJob := q.jobs[oldestIdx]
	q.jobs = append(q.jobs[:oldestIdx], q.jobs[oldestIdx+1:]...)

	// Update stats
	q.droppedJobs++
	q.stats.DroppedJobs++

	// Update action-specific stats
	actionKey, stats := q.getOrInitActionStatsLocked(oldestJob.Action, oldestJob.Action.GetDescription())
	stats.Dropped++
	q.stats.ActionStats[actionKey] = stats

	LogJobDropped(ctx, oldestJob.ID, oldestJob.Action.GetDescription())
	return oldestJob
}

// processJobs is the main job processing loop
func (q *JobQueue) processJobs(ctx context.Context) {
	// Use the custom processing interval
	q.mu.Lock()
	interval := q.processingInterval
	q.mu.Unlock()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Check context immediately and periodically
	checkCtx := func() bool {
		if ctx.Err() != nil {
			LogQueueStopped(ctx, "context_cancelled", "error", ctx.Err())
			return true
		}
		return false
	}

	// Exit immediately if context is already canceled
	if checkCtx() {
		return
	}

	for {
		select {
		case <-q.stopCh:
			LogQueueStopped(ctx, "stop_channel")
			return
		case <-ctx.Done():
			LogQueueStopped(ctx, "context_done", "error", ctx.Err())
			return
		case <-ticker.C:
			// Check context again before processing
			if checkCtx() {
				return
			}

			// Pass the context to cleanup and processing functions
			q.cleanupStaleJobs(ctx)
			q.processDueJobs(ctx)
		case <-q.slotFreed:
			// A finished action freed a slot; dispatch waiting work now
			// instead of on the next tick.
			if checkCtx() {
				return
			}
			q.processDueJobs(ctx)
		}
	}
}

// releaseExecutionSlot frees one execution slot and wakes processJobs so a
// waiting job can start before the next tick. The send never blocks: one
// pending wake is enough, because processDueJobs fills every free slot.
func (q *JobQueue) releaseExecutionSlot() {
	<-q.executionSlots
	select {
	case q.slotFreed <- struct{}{}:
	default:
	}
}

// cleanupStaleJobs drops terminal-state jobs (completed, failed, or cancelled)
// from the active queue so the Job struct, its Action, and any buffers it holds
// become eligible for garbage collection on the next GC cycle. The per-action
// stats and queue-wide counters (StaleJobs, FailedJobs, SuccessfulJobs) already
// record every outcome, so no per-job state is preserved after completion.
func (q *JobQueue) cleanupStaleJobs(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	// Compact in place: keep only jobs still pending, running, or retrying.
	// Completed, failed, and cancelled jobs are dropped entirely; leaving
	// cancelled jobs in the active slice would otherwise pin their payloads
	// and, because maxJobs caps the active queue, eventually cause legitimate
	// Enqueue calls to fail with ErrQueueFull.
	var staleCount int
	kept := 0
	for _, job := range q.jobs {
		if job.Status == JobStatusCompleted ||
			job.Status == JobStatusFailed ||
			job.Status == JobStatusCancelled {
			staleCount++
			continue
		}
		q.jobs[kept] = job
		kept++
	}
	// Null out the tail so the discarded *Job pointers (and the Action plus
	// any payload they reference) become eligible for garbage collection.
	for i := kept; i < len(q.jobs); i++ {
		q.jobs[i] = nil
	}
	q.jobs = q.jobs[:kept]
	q.stats.StaleJobs += staleCount
}

// calculateBackoffDelay returns the wait before the retry that follows the
// failedAttempt-th attempt (1-based): InitialDelay * Multiplier^(failedAttempt-1)
// with +-10% jitter, capped at MaxDelay. The first retry therefore waits
// InitialDelay.
func calculateBackoffDelay(config RetryConfig, failedAttempt int, clock Clock) time.Duration {
	// Calculate exponential backoff, starting at InitialDelay for the first retry
	exponent := max(failedAttempt-1, 0)
	backoff := float64(config.InitialDelay) * math.Pow(config.Multiplier, float64(exponent))

	// Add some jitter (±10%)
	jitterFactor := 0.9 + 0.2*float64(clock.Now().Nanosecond())/1e9
	backoff *= jitterFactor

	// Cap at max delay
	if backoff > float64(config.MaxDelay) {
		backoff = float64(config.MaxDelay)
	}

	return time.Duration(backoff)
}

// revertRunningJobsToPending restores unspawned jobs and releases their reservations.
// Called when context is cancelled during job processing, before slot ownership
// has transferred to the action goroutines.
func (q *JobQueue) revertRunningJobsToPending(jobs []*Job) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, j := range jobs {
		<-q.executionSlots
		if j.Status == JobStatusRunning {
			if j.Attempts > 0 {
				j.Status = JobStatusRetrying
			} else {
				j.Status = JobStatusPending
			}
		}
	}
}

// processDueJobs processes jobs that are due for execution
func (q *JobQueue) processDueJobs(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}

	q.mu.Lock()
	var dueJobs []*Job
	now := q.clock.Now()

	for _, job := range q.jobs {
		if job.Status != JobStatusPending && job.Status != JobStatusRetrying {
			continue
		}
		// Checked before the due test so the ceiling applies even while a
		// long backoff delay is still running.
		if q.holdForAbandonedAttemptLocked(ctx, job, now) {
			continue
		}
		if !job.NextRetryAt.After(now) {
			select {
			case q.executionSlots <- struct{}{}:
				dueJobs = append(dueJobs, job)
				job.Status = JobStatusRunning
			default:
				// Leave excess work untouched until a later processing tick.
			}
		}
	}

	// Add to WaitGroup while holding lock to prevent shutdown race.
	// This ensures StopWithTimeout sees the correct count before Wait().
	if len(dueJobs) > 0 {
		q.runningJobs.Add(len(dueJobs))
	}
	q.mu.Unlock()

	for i, job := range dueJobs {
		if ctx.Err() != nil {
			// Revert unspawned jobs and adjust WaitGroup count
			unspawnedCount := len(dueJobs) - i
			q.revertRunningJobsToPending(dueJobs[i:])
			q.runningJobs.Add(-unspawnedCount) // Decrement for jobs we won't spawn
			return
		}

		go func(j *Job) {
			defer q.runningJobs.Done()
			q.executeJob(ctx, j)
		}(job)
	}
}

// holdForAbandonedAttemptLocked reports whether a pending or retrying job must
// not start a new attempt because an earlier attempt that overran its timeout
// is still running. Once the attempt has been abandoned for abandonedAttemptCeiling the
// job is failed instead, without starting another attempt.
// IMPORTANT: Caller must hold q.mu lock.
func (q *JobQueue) holdForAbandonedAttemptLocked(ctx context.Context, job *Job, now time.Time) bool {
	if job.abandonedAt.IsZero() {
		return false
	}
	if now.Sub(job.abandonedAt) < abandonedAttemptCeiling {
		return true
	}

	err := errors.Newf("job attempt did not return within %s after its timeout", abandonedAttemptCeiling).
		Component("analysis.jobqueue").
		Category(errors.CategoryTimeout).
		Context("operation", "wait_abandoned_attempt").
		Context("job_id", job.ID).
		Context("action_type", fmt.Sprintf("%T", job.Action)).
		Context("attempt", job.Attempts).
		Build()
	actionDesc := job.Action.GetDescription()
	actionKey, stats := q.getOrInitActionStatsLocked(job.Action, actionDesc)

	job.Status = JobStatusFailed
	job.LastError = err
	q.stats.FailedJobs++
	stats.Failed++
	stats.LastFailedTime = now
	stats.LastErrorMessage = sanitizeErrorMessage(err)
	q.stats.ActionStats[actionKey] = stats
	LogJobFailed(ctx, job.ID, actionDesc, job.Attempts, job.MaxAttempts, err)
	return true
}

// sanitizeErrorMessage returns a sanitized version of the error message
// for safe storage in statistics. This function:
// 1. Handles nil errors
// 2. Scrubs sensitive data (credentials, tokens, emails, IPs) using privacy package
// 3. Bounds the message length to prevent memory bloat
// 4. Removes control characters and potentially unsafe characters
// 5. Handles non-ASCII characters and escape sequences
func sanitizeErrorMessage(err error) string {
	if err == nil {
		return ""
	}

	// First, apply privacy scrubbing to remove sensitive data
	// This handles URLs with credentials, API tokens, emails, IPs, etc.
	errMsg := privacy.ScrubMessage(err.Error())

	// Bound message length to prevent memory bloat (use rune count for UTF-8 safety)
	if utf8.RuneCountInString(errMsg) > MaxMessageLength {
		runes := []rune(errMsg)
		errMsg = string(runes[:MaxMessageLength]) + "... [truncated]"
	}

	// Enhanced sanitization to handle control characters, escape sequences, and non-ASCII
	errMsg = strings.Map(func(r rune) rune {
		// Remove ASCII control characters
		if r < 32 || r == 127 {
			return -1
		}

		// Remove potentially problematic Unicode characters
		if r >= 0xFFF0 && r <= 0xFFFF { // Unicode specials
			return -1
		}

		return r
	}, errMsg)

	// Replace common escape sequences that might have survived
	replacer := strings.NewReplacer(
		"\\n", " ",
		"\\r", " ",
		"\\t", " ",
		"\\\"", "\"",
		"\\\\", "\\",
	)
	errMsg = replacer.Replace(errMsg)

	return errMsg
}

// getOrInitActionStatsLocked returns existing action stats or initializes new ones.
// IMPORTANT: Caller must hold q.mu lock.
// Takes description as argument to avoid redundant GetDescription() calls.
func (q *JobQueue) getOrInitActionStatsLocked(action Action, description string) (string, ActionStats) {
	actionKey := getActionKey(action)
	stats, exists := q.stats.ActionStats[actionKey]
	if !exists {
		stats = ActionStats{
			TypeName:    fmt.Sprintf("%T", action),
			Description: description,
		}
	}
	return actionKey, stats
}

// handleExecutionTimeout creates an appropriate error for timeout/cancellation.
func handleExecutionTimeout(ctxErr error, job *Job) error {
	if errors.Is(ctxErr, context.DeadlineExceeded) {
		return errors.New(ctxErr).
			Component("analysis.jobqueue").
			Category(errors.CategoryTimeout).
			Context("operation", "execute_job").
			Context("job_id", job.ID).
			Context("action_type", fmt.Sprintf("%T", job.Action)).
			Context("timeout", DefaultJobExecutionTimeout.String()).
			Context("attempt", job.Attempts).
			Build()
	}
	return errors.Newf("job execution cancelled: %w", ctxErr).
		Component("analysis.jobqueue").
		Category(errors.CategoryCancellation).
		Context("operation", "execute_job").
		Context("job_id", job.ID).
		Context("action_type", fmt.Sprintf("%T", job.Action)).
		Context("attempt", job.Attempts).
		Build()
}

// updateDurationStats updates min/max/average duration statistics.
func (stats *ActionStats) updateDurationStats(duration time.Duration) {
	stats.TotalDuration += duration
	if stats.MinDuration == 0 || duration < stats.MinDuration {
		stats.MinDuration = duration
	}
	if duration > stats.MaxDuration {
		stats.MaxDuration = duration
	}
	totalAttempts := stats.Successful + stats.Failed + stats.Retried
	if totalAttempts > 0 {
		stats.AverageDuration = time.Duration(int64(stats.TotalDuration) / int64(totalAttempts))
	}
}

// executeJob executes a job and handles retries if needed
func (q *JobQueue) executeJob(ctx context.Context, job *Job) {
	// Get action description for logging (safe to call without lock)
	actionDesc := job.Action.GetDescription()

	// Update stats at start - increment attempt counter under lock
	q.mu.Lock()
	job.Attempts++ // Protected by mutex to avoid race with revertRunningJobsToPending
	if job.Attempts > 1 {
		q.stats.RetryAttempts++
	}
	actionKey, stats := q.getOrInitActionStatsLocked(job.Action, actionDesc)
	stats.Attempted++
	if job.Attempts > 1 {
		stats.Retried++
	}
	executionStartTime := q.clock.Now()
	stats.LastExecutionTime = executionStartTime
	q.stats.ActionStats[actionKey] = stats
	q.mu.Unlock()

	if job.Attempts > 1 {
		LogJobRetrying(ctx, job.ID, actionDesc, job.Attempts, job.MaxAttempts)
	}

	// Execute with timeout
	abandoned, err := q.executeJobWithTimeout(ctx, job)

	// Calculate execution duration
	executionEndTime := q.clock.Now()
	executionDuration := executionEndTime.Sub(executionStartTime)

	// Handle the result
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.stats.ActionStats) >= MaxActionStatsEntries {
		q.cleanupOldActionStats()
	}

	stats = q.stats.ActionStats[actionKey]
	stats.updateDurationStats(executionDuration)

	if err != nil {
		q.handleJobFailure(ctx, job, &stats, actionKey, actionDesc, executionEndTime, err)
		// Set up the guard in the same critical section as handleJobFailure so
		// the waiter observes the post-failure status. A terminal job has no
		// next attempt to guard.
		if abandoned != nil && job.Status == JobStatusRetrying {
			job.abandonedAt = executionEndTime
			go q.awaitAbandonedAttempt(ctx, job, abandoned, actionDesc)
		}
	} else {
		q.handleJobSuccess(ctx, job, &stats, actionKey, actionDesc, executionEndTime)
	}
}

// attemptResult is the outcome of one execution of a job's action.
type attemptResult struct {
	err error
}

// awaitAbandonedAttempt waits for an attempt that overran its timeout and then
// releases the job's guard. A late success completes the job; a late failure
// leaves the scheduled retry to run. The goroutine lives exactly as long as the
// abandoned attempt and is deliberately not tracked in runningJobs, so a hung
// action cannot block shutdown.
func (q *JobQueue) awaitAbandonedAttempt(ctx context.Context, job *Job, abandoned <-chan attemptResult, actionDesc string) {
	res := <-abandoned

	q.mu.Lock()
	defer q.mu.Unlock()

	job.abandonedAt = time.Time{}
	if res.err != nil || job.Status != JobStatusRetrying {
		LogAbandonedAttemptReturned(ctx, job.ID, actionDesc, job.Attempts, res.err)
		return
	}
	actionKey, stats := q.getOrInitActionStatsLocked(job.Action, actionDesc)
	q.handleJobSuccess(ctx, job, &stats, actionKey, actionDesc, q.clock.Now())
}

// executeJobWithTimeout runs the job action with timeout and panic recovery.
//
// When the timeout expires the attempt is abandoned, not stopped: Go cannot
// terminate a goroutine, and an action that ignores context cancellation keeps
// running. In that case the returned channel delivers the attempt's eventual
// result (it is nil when the attempt returned within the timeout). The caller
// must not start the job's next attempt until that result arrives, so a job
// never has two attempts running at once.
func (q *JobQueue) executeJobWithTimeout(ctx context.Context, job *Job) (abandoned <-chan attemptResult, err error) {
	execCtx, cancel := context.WithTimeout(ctx, DefaultJobExecutionTimeout)
	defer cancel()

	resultChan := make(chan attemptResult, 1)

	go func() {
		// The action owns the dispatch reservation, even after the outer
		// timeout handler returns. Panic recovery also releases it exactly once.
		defer q.releaseExecutionSlot()
		defer func() {
			if r := recover(); r != nil {
				panicErr := errors.Newf("job execution panicked: %v", r).
					Component("analysis.jobqueue").
					Category(errors.CategoryProcessing).
					Context("operation", "execute_job").
					Context("job_id", job.ID).
					Context("action_type", fmt.Sprintf("%T", job.Action)).
					Context("panic_value", fmt.Sprintf("%v", r)).
					Build()
				resultChan <- attemptResult{err: panicErr}
			}
		}()

		err := job.Action.Execute(execCtx, job.Data)
		resultChan <- attemptResult{err: err}
	}()

	select {
	case res := <-resultChan:
		return nil, res.err
	case <-execCtx.Done():
		return resultChan, handleExecutionTimeout(execCtx.Err(), job)
	}
}

// handleJobFailure processes a failed job execution. The job fails for good
// once its attempts are used up, or when its RetryConfig.Retryable check refuses
// the error; otherwise a retry is scheduled.
// IMPORTANT: Caller must hold q.mu lock.
func (q *JobQueue) handleJobFailure(ctx context.Context, job *Job, stats *ActionStats, actionKey, actionDesc string, endTime time.Time, err error) {
	job.LastError = err
	stats.LastErrorMessage = sanitizeErrorMessage(err)
	stats.LastFailedTime = endTime

	if job.Attempts >= job.MaxAttempts || (job.Config.Retryable != nil && !job.Config.Retryable(err)) {
		job.Status = JobStatusFailed
		q.stats.FailedJobs++
		stats.Failed++
		q.stats.ActionStats[actionKey] = *stats
		LogJobFailed(ctx, job.ID, actionDesc, job.Attempts, job.MaxAttempts, err)
	} else {
		job.Status = JobStatusRetrying
		delay := calculateBackoffDelay(job.Config, job.Attempts, q.clock)
		job.NextRetryAt = q.clock.Now().Add(delay)
		q.stats.ActionStats[actionKey] = *stats
		LogJobRetryScheduled(ctx, job.ID, actionDesc, job.Attempts, job.MaxAttempts, delay, job.NextRetryAt, err)
	}
}

// handleJobSuccess processes a successful job execution.
// IMPORTANT: Caller must hold q.mu lock.
func (q *JobQueue) handleJobSuccess(ctx context.Context, job *Job, stats *ActionStats, actionKey, actionDesc string, endTime time.Time) {
	job.Status = JobStatusCompleted
	stats.LastSuccessfulTime = endTime
	q.stats.SuccessfulJobs++
	stats.Successful++
	q.stats.ActionStats[actionKey] = *stats

	if job.Attempts > 1 || q.logAllSuccesses {
		LogJobSuccess(ctx, job.ID, actionDesc, job.Attempts)
	}
}

// extractTypeNameFromKey extracts the type name from an action key.
// Key format is "TypeName:Description" where Description may contain escaped colons.
func extractTypeNameFromKey(key string) string {
	for i := range len(key) {
		if key[i] == ':' && (i == 0 || key[i-1] != '\\') {
			return key[:i]
		}
	}
	return key // Fallback if no unescaped colon found
}

// updateAggregatedDurations updates min/max durations during aggregation.
func updateAggregatedDurations(aggregated, s *ActionStats) {
	if s.MinDuration > 0 && (aggregated.MinDuration == 0 || s.MinDuration < aggregated.MinDuration) {
		aggregated.MinDuration = s.MinDuration
	}
	if s.MaxDuration > aggregated.MaxDuration {
		aggregated.MaxDuration = s.MaxDuration
	}
}

// updateAggregatedTimestamps updates timestamps during aggregation.
func updateAggregatedTimestamps(aggregated, s *ActionStats) {
	if s.LastExecutionTime.After(aggregated.LastExecutionTime) {
		aggregated.LastExecutionTime = s.LastExecutionTime
	}
	if s.LastSuccessfulTime.After(aggregated.LastSuccessfulTime) {
		aggregated.LastSuccessfulTime = s.LastSuccessfulTime
	}
	if s.LastFailedTime.After(aggregated.LastFailedTime) {
		aggregated.LastFailedTime = s.LastFailedTime
		aggregated.LastErrorMessage = s.LastErrorMessage
	}
}

// recalculateAverageDuration recalculates average from totals.
func recalculateAverageDuration(stats *ActionStats) {
	totalAttempts := stats.Successful + stats.Failed + stats.Retried
	if totalAttempts > 0 {
		stats.AverageDuration = time.Duration(int64(stats.TotalDuration) / int64(totalAttempts))
	}
}

// aggregateActionStats combines multiple ActionStats into one.
func aggregateActionStats(statsList []ActionStats) ActionStats {
	if len(statsList) == 0 {
		return ActionStats{}
	}

	aggregated := statsList[0]
	for i := 1; i < len(statsList); i++ {
		s := &statsList[i]
		aggregated.Attempted += s.Attempted
		aggregated.Successful += s.Successful
		aggregated.Failed += s.Failed
		aggregated.Retried += s.Retried
		aggregated.Dropped += s.Dropped
		aggregated.TotalDuration += s.TotalDuration

		updateAggregatedDurations(&aggregated, s)
		updateAggregatedTimestamps(&aggregated, s)
	}

	recalculateAverageDuration(&aggregated)
	return aggregated
}

// buildStatsSnapshotMapsLocked builds both the action stats copy and the type grouping map.
// Returns (actionStatsCopy, typeNameMap) to avoid iterating twice.
// IMPORTANT: Caller must hold q.mu lock.
func (q *JobQueue) buildStatsSnapshotMapsLocked() (actionStatsCopy map[string]ActionStats, typeNameMap map[string][]ActionStats) {
	actionStatsCopy = make(map[string]ActionStats, len(q.stats.ActionStats))
	typeNameMap = make(map[string][]ActionStats)

	for k := range q.stats.ActionStats {
		v := q.stats.ActionStats[k]
		typeName := extractTypeNameFromKey(k)

		// Update description from active jobs if available
		for _, job := range q.jobs {
			if getActionKey(job.Action) == k && job.Action != nil {
				v.Description = job.Action.GetDescription()
				break
			}
		}

		actionStatsCopy[k] = v
		typeNameMap[typeName] = append(typeNameMap[typeName], v)
	}
	return actionStatsCopy, typeNameMap
}

// cleanupOldActionStats removes the oldest action stats entries to prevent unbounded memory growth.
//
// Note: If a cleaned-up action type later retries, its stats will reinitialize from zero.
// This is acceptable as it only affects long-inactive action types, and the alternative
// (never cleaning up) risks unbounded memory growth.
//
// This method must be called with q.mu locked.
func (q *JobQueue) cleanupOldActionStats() {
	// Find the oldest entries by last execution time
	type statEntry struct {
		key  string
		time time.Time
	}

	entries := make([]statEntry, 0, len(q.stats.ActionStats))
	for key := range q.stats.ActionStats {
		stat := q.stats.ActionStats[key]
		entries = append(entries, statEntry{
			key:  key,
			time: stat.LastExecutionTime,
		})
	}

	// Sort by time (oldest first) using standard library
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].time.Before(entries[j].time)
	})

	// Calculate exact number to remove to reach target size with hysteresis margin
	currentSize := len(entries)
	toRemove := currentSize - ActionStatsTargetSize
	if toRemove <= 0 {
		toRemove = 1 // Always remove at least one entry to prevent repeated triggers
	}

	for i := 0; i < toRemove && i < len(entries); i++ {
		delete(q.stats.ActionStats, entries[i].key)
	}
}

// GetStats returns a snapshot of the current job statistics
func (q *JobQueue) GetStats() JobStatsSnapshot {
	q.mu.Lock()
	defer q.mu.Unlock()

	// Build both maps in a single pass
	actionStatsCopy, typeNameMap := q.buildStatsSnapshotMapsLocked()

	// Add aggregated stats by type name for backward compatibility
	for typeName, statsList := range typeNameMap {
		if len(statsList) > 0 {
			actionStatsCopy[typeName] = aggregateActionStats(statsList)
		}
	}

	return JobStatsSnapshot{
		// Queue statistics
		TotalJobs:      q.stats.TotalJobs,
		SuccessfulJobs: q.stats.SuccessfulJobs,
		FailedJobs:     q.stats.FailedJobs,
		StaleJobs:      q.stats.StaleJobs,
		DroppedJobs:    q.stats.DroppedJobs,
		RetryAttempts:  q.stats.RetryAttempts,

		// Current queue state
		PendingJobs:  len(q.jobs),
		MaxQueueSize: q.maxJobs,
		QueueUtilization: func() float64 {
			if q.maxJobs == 0 { // Avoid division by zero
				return 0
			}
			return float64(len(q.jobs)) / float64(q.maxJobs) * 100.0
		}(),

		// Action-specific statistics
		ActionStats: actionStatsCopy,
	}
}

// GetDefaultRetryConfig returns a default retry configuration
func GetDefaultRetryConfig(enabled bool) RetryConfig {
	if !enabled {
		return RetryConfig{Enabled: false}
	}

	return RetryConfig{
		Enabled:      true,
		MaxRetries:   5,
		InitialDelay: 30 * time.Second,
		MaxDelay:     1 * time.Hour,
		Multiplier:   2.0,
	}
}

// TypedJobQueue is a generic version of JobQueue for type-safe operations
type TypedJobQueue[T any] struct {
	*JobQueue // Pointer embedding avoids copying sync primitives
}

// NewTypedJobQueue creates a new typed job queue
func NewTypedJobQueue[T any]() *TypedJobQueue[T] {
	return &TypedJobQueue[T]{
		JobQueue: NewJobQueue(),
	}
}

// EnqueueTypedWithContext adds a typed job to the queue with context support
func (q *TypedJobQueue[T]) EnqueueTypedWithContext(ctx context.Context, action TypedAction[T], data T, config RetryConfig) (*TypedJob[T], error) {
	// Create an adapter that converts the typed action to a regular action
	adapter := &typedActionAdapter[T]{
		action: action,
		data:   data,
	}

	// Enqueue the job using the adapter with provided context
	job, err := q.Enqueue(ctx, adapter, nil, config)
	if err != nil {
		return nil, err
	}

	// Convert the job to a typed job
	typedJob := &TypedJob[T]{
		ID:                     job.ID,
		Action:                 action,
		Data:                   data,
		Attempts:               job.Attempts,
		MaxAttempts:            job.MaxAttempts,
		CreatedAt:              job.CreatedAt,
		NextRetryAt:            job.NextRetryAt,
		Status:                 job.Status,
		LastError:              job.LastError,
		Config:                 job.Config,
		TestExemptFromDropping: job.TestExemptFromDropping,
	}

	return typedJob, nil
}

// EnqueueTyped adds a typed job to the queue (backward compatibility)
func (q *TypedJobQueue[T]) EnqueueTyped(action TypedAction[T], data T, config RetryConfig) (*TypedJob[T], error) {
	return q.EnqueueTypedWithContext(context.Background(), action, data, config)
}

// typedActionAdapter adapts a TypedAction to the Action interface
type typedActionAdapter[T any] struct {
	action TypedAction[T]
	data   T
}

// Execute implements the Action interface
func (a *typedActionAdapter[T]) Execute(ctx context.Context, data any) error {
	// If data is provided, ensure it's the correct type and use it
	if data != nil {
		if typedData, ok := data.(T); ok {
			return a.action.Execute(ctx, typedData)
		}
		return errors.Newf("invalid data type: expected %T, got %T", a.data, data).
			Component("analysis.jobqueue").
			Category(errors.CategoryValidation).
			Context("operation", "execute_typed_action").
			Context("expected_type", fmt.Sprintf("%T", a.data)).
			Context("actual_type", fmt.Sprintf("%T", data)).
			Build()
	}
	return a.action.Execute(ctx, a.data)
}

// GetDescription implements the Action interface
func (a *typedActionAdapter[T]) GetDescription() string {
	return a.action.GetDescription()
}

// OnDropped implements DropHandler: it tells the wrapped action that its job was
// dropped, when that action implements DropHandler.
func (a *typedActionAdapter[T]) OnDropped() {
	if h, ok := a.action.(DropHandler); ok {
		h.OnDropped()
	}
}

// GetMaxJobs returns the maximum number of jobs allowed in the queue
func (q *JobQueue) GetMaxJobs() int {
	return q.maxJobs
}

// ProcessImmediately processes any pending jobs immediately without waiting for the ticker
// This method is intended for testing purposes only
func (q *JobQueue) ProcessImmediately(ctx context.Context) {
	q.cleanupStaleJobs(ctx)
	q.processDueJobs(ctx)
}

// GetPendingJobs returns a slice of all pending jobs in the queue
// This method is primarily intended for testing purposes
func (q *JobQueue) GetPendingJobs() []*Job {
	q.mu.Lock()
	defer q.mu.Unlock()

	pendingJobs := make([]*Job, 0, len(q.jobs))
	for _, job := range q.jobs {
		if job.Status == JobStatusPending {
			pendingJobs = append(pendingJobs, job)
		}
	}

	return pendingJobs
}
