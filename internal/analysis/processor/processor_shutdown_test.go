package processor

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/analysis/jobqueue"
	"github.com/tphakala/birdnet-go/internal/conf"
)

// shutdownTestDeadline is the shutdown context of the deadline tests.
const shutdownTestDeadline = 5 * time.Second

// TestProcessor_ShutdownWithContext_RespectsDeadline pins that shutdown returns
// by its context deadline, with no error, while the dynamic threshold flush is
// still blocked in the datastore, and that a bare processor with every optional
// component nil shuts down at once. An expired deadline is not reported to the
// caller: ShutdownWithContext logs it and returns nil.
//
// Not parallel: currentSettings() reads the global settings snapshot that other
// non-parallel tests publish.
func TestProcessor_ShutdownWithContext_RespectsDeadline(t *testing.T) {
	t.Run("hung threshold flush is abandoned at the deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, mockDs := newShutdownFlushProcessor(t)

			release := make(chan struct{})
			releaseFlush := sync.OnceFunc(func() { close(release) })
			defer releaseFlush()
			mockDs.batchSaveHook = func(int) error {
				<-release
				return nil
			}

			ctx, cancel := context.WithTimeout(t.Context(), shutdownTestDeadline)
			defer cancel()

			var (
				shutdownErr error
				elapsed     time.Duration
			)
			done := make(chan struct{})
			start := time.Now()
			go func() {
				defer close(done)
				shutdownErr = p.ShutdownWithContext(ctx)
				elapsed = time.Since(start)
			}()

			time.Sleep(shutdownTestDeadline)
			synctest.Wait()
			returned := false
			select {
			case <-done:
				returned = true
			default:
			}

			// Let the blocked flush finish so the bubble can end.
			releaseFlush()
			<-done

			require.True(t, returned, "shutdown must return at its deadline while the flush is still blocked")
			require.NoError(t, shutdownErr, "an expired deadline is logged, not returned")
			assert.Equal(t, shutdownTestDeadline, elapsed)
		})
	})

	t.Run("bare processor shuts down at once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			queue := jobqueue.NewJobQueue()
			queue.Start()
			t.Cleanup(func() { _ = queue.Stop() })

			// Nothing optional is set: the lifecycle cancel funcs, pipeline stats, VAD
			// gate, discovery debounce timer, MQTT and BirdWeather clients, species
			// tracker and pre-renderer are all nil.
			p := &Processor{
				Settings: &conf.Settings{},
				JobQueue: queue,
			}

			ctx, cancel := context.WithTimeout(t.Context(), shutdownTestDeadline)
			defer cancel()

			start := time.Now()
			require.NoError(t, p.ShutdownWithContext(ctx))
			assert.Zero(t, time.Since(start), "an idle shutdown must not wait")
		})
	})
}

// newShutdownFlushProcessor builds a processor in the state ShutdownWithContext
// sees at shutdown: one learned threshold and a threshold lifecycle context that
// is still set (as after StartDynamicThresholds). ShutdownWithContext cancels it
// before flushing, which is the state that used to abort the flush retry.
func newShutdownFlushProcessor(t *testing.T) (*Processor, *MockDatastore) {
	t.Helper()

	p := createTestProcessor()
	p.JobQueue = jobqueue.NewJobQueue() // not started: stopping it returns at once
	p.DynamicThresholds["american crow"] = &DynamicThreshold{
		Level:         1,
		BaseThreshold: 0.75,
		Timer:         time.Now().Add(24 * time.Hour),
		ValidHours:    48,
	}

	lifeCtx, lifeCancel := context.WithCancel(t.Context())
	t.Cleanup(lifeCancel)
	p.thresholdsCtx = lifeCtx
	p.thresholdsCancel = lifeCancel

	return p, p.Ds.(*MockDatastore)
}

// TestShutdownWithContext_DynamicThresholdFlush verifies the shutdown flush keeps
// the connectivity retry working after the threshold lifecycle context is
// cancelled, and that the retry stops at the shutdown deadline.
//
// Not parallel: currentSettings() reads the global settings snapshot that other
// non-parallel tests publish.
func TestShutdownWithContext_DynamicThresholdFlush(t *testing.T) {
	t.Run("retries a connectivity error and persists", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, mockDs := newShutdownFlushProcessor(t)

			var attempts atomic.Int32
			mockDs.batchSaveHook = func(call int) error {
				attempts.Add(1)
				if call == 1 {
					return gormJoinedInvalidConn(mysql.ErrInvalidConn)
				}
				return nil
			}

			ctx, cancel := context.WithTimeout(t.Context(), DefaultFlushTimeout)
			defer cancel()

			require.NoError(t, p.ShutdownWithContext(ctx))

			assert.Equal(t, int32(2), attempts.Load(), "the connectivity error must be retried once")
			assert.Contains(t, mockDs.thresholds, "american crow")
		})
	})

	t.Run("stops retrying at the shutdown deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p, mockDs := newShutdownFlushProcessor(t)

			var (
				mu           sync.Mutex
				attemptTimes []time.Time
			)
			mockDs.batchSaveHook = func(int) error {
				mu.Lock()
				attemptTimes = append(attemptTimes, time.Now())
				mu.Unlock()
				return gormJoinedInvalidConn(mysql.ErrInvalidConn)
			}

			// Between the second attempt (1 x base delay) and the third (3 x base delay).
			shutdownDeadline := thresholdSaveBaseDelay + thresholdSaveBaseDelay/2
			ctx, cancel := context.WithTimeout(t.Context(), shutdownDeadline)
			defer cancel()

			start := time.Now()
			require.NoError(t, p.ShutdownWithContext(ctx))
			assert.LessOrEqual(t, time.Since(start), shutdownDeadline)

			// Fake clock: run past where a third attempt would have fired.
			time.Sleep(4 * thresholdSaveBaseDelay)
			synctest.Wait()

			mu.Lock()
			defer mu.Unlock()
			assert.Len(t, attemptTimes, 2, "no save attempt may start after the shutdown deadline")
			for _, at := range attemptTimes {
				assert.True(t, at.Before(start.Add(shutdownDeadline)), "attempt at %v is past the deadline", at.Sub(start))
			}
		})
	})
}

const (
	// shutdownMutexTestDeadline is the shutdown context of the mutex wait test.
	shutdownMutexTestDeadline = 100 * time.Millisecond
	// shutdownMutexTestBound bounds each wait of the mutex wait test.
	shutdownMutexTestBound = 10 * time.Second
)

// TestShutdownWithContext_ThresholdsMutexWaitBoundedByContext pins that a
// thresholdsMutex that stays held does not stall shutdown past its context, and
// that the threshold lifecycle is still cancelled once the mutex is free.
//
// Real time: the waiter blocks on a sync mutex, which synctest does not treat as
// durably blocked. Not parallel: currentSettings() reads the global snapshot.
func TestShutdownWithContext_ThresholdsMutexWaitBoundedByContext(t *testing.T) {
	p := createTestProcessor()
	p.Settings = &conf.Settings{}
	p.JobQueue = jobqueue.NewJobQueue() // not started: stopping it returns at once

	lifeCtx, lifeCancel := context.WithCancel(t.Context())
	defer lifeCancel()
	p.thresholdsCtx = lifeCtx
	p.thresholdsCancel = lifeCancel

	p.thresholdsMutex.Lock()
	unlock := sync.OnceFunc(p.thresholdsMutex.Unlock)
	defer unlock()

	ctx, cancel := context.WithTimeout(t.Context(), shutdownMutexTestDeadline)
	defer cancel()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		_ = p.ShutdownWithContext(ctx)
	}()

	select {
	case <-shutdownDone:
	case <-time.After(shutdownMutexTestBound):
		require.Fail(t, "ShutdownWithContext stalled behind thresholdsMutex past its context")
	}

	unlock()
	select {
	case <-lifeCtx.Done():
	case <-time.After(shutdownMutexTestBound):
		require.Fail(t, "the threshold lifecycle was not cancelled once thresholdsMutex was free")
	}
}
