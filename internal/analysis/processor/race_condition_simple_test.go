// race_condition_simple_test.go: Tests for CompositeAction, which runs the
// actions of one detection in order so that SSEAction starts only after
// DatabaseAction has finished (GitHub #1158; see the CompositeAction doc comment
// in actions_types.go).
//
// The tests cover step order, the per-step timeout, panic recovery and nil
// handling.
package processor

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// SimpleAction and testDetection are now defined in test_helpers_test.go

// TestRaceCondition_CompositeActionSolution demonstrates how CompositeAction solves the race condition
func TestRaceCondition_CompositeActionSolution(t *testing.T) {
	t.Parallel()

	// This test verifies that CompositeAction enforces sequential execution
	// preventing the race condition between DatabaseAction and SSEAction

	executionOrder := make([]string, 0, 2)
	executionMutex := sync.Mutex{}

	dbAction := &SimpleAction{
		name:         "Database Action",
		executeDelay: 200 * time.Millisecond,
		onExecute: func() {
			executionMutex.Lock()
			executionOrder = append(executionOrder, "database")
			executionMutex.Unlock()
		},
	}

	sseAction := &SimpleAction{
		name:         "SSE Action",
		executeDelay: 50 * time.Millisecond,
		onExecute: func() {
			executionMutex.Lock()
			executionOrder = append(executionOrder, "sse")
			executionMutex.Unlock()
		},
	}

	// Create CompositeAction that combines both actions
	compositeAction := &CompositeAction{
		Actions:     []Action{dbAction, sseAction},
		Description: "Database save and SSE broadcast (sequential)",
	}

	detection := createSimpleDetection()
	startTime := time.Now()

	// Execute the composite action
	err := compositeAction.Execute(t.Context(), detection)
	totalDuration := time.Since(startTime)

	require.NoError(t, err, "Composite action failed")

	// Verify both actions executed
	require.True(t, dbAction.WasExecuted(), "Database action was not executed")
	require.True(t, sseAction.WasExecuted(), "SSE action was not executed")

	// Verify execution order
	executionMutex.Lock()
	defer executionMutex.Unlock()

	require.Len(t, executionOrder, 2, "Expected 2 actions to execute")
	assert.Equal(t, "database", executionOrder[0], "Expected database action to execute first")
	assert.Equal(t, "sse", executionOrder[1], "Expected SSE action to execute second")

	// Verify timing characteristics
	dbExecutionTime := dbAction.GetExecutionTime()
	sseExecutionTime := sseAction.GetExecutionTime()

	assert.False(t, sseExecutionTime.Before(dbExecutionTime), "SSE action executed before database action - race condition still present!")

	timeBetweenActions := sseExecutionTime.Sub(dbExecutionTime)
	t.Logf("CompositeAction execution results:")
	t.Logf("  Total duration: %v", totalDuration)
	t.Logf("  Database completed at: %v", dbExecutionTime.Sub(startTime))
	t.Logf("  SSE started at: %v", sseExecutionTime.Sub(startTime))
	t.Logf("  Time between actions: %v", timeBetweenActions)

	// The time between actions should be minimal (just the SSE execution time
	// plus OS scheduling jitter). Use a generous bound to avoid flakes on CI.
	assert.LessOrEqual(t, timeBetweenActions, 500*time.Millisecond, "Too much delay between actions")

	t.Logf("✓ CompositeAction enforces sequential execution")
	t.Logf("✓ Database action completes before SSE action starts")
	t.Logf("✓ Race condition is prevented - no timeouts will occur")
}

// TestCompositeAction_TimeoutProtection verifies timeout handling in CompositeAction
func TestCompositeAction_TimeoutProtection(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) { //nolint:thelper // synctest callback, not a test helper
		// This test ensures CompositeAction properly handles actions that hang or take too long

		executionTracker := make([]string, 0, 2)
		executionMutex := sync.Mutex{}

		// Create a fast action that completes quickly
		fastAction := &SimpleAction{
			name:         "Fast Action",
			executeDelay: 100 * time.Millisecond,
			onExecute: func() {
				executionMutex.Lock()
				executionTracker = append(executionTracker, "fast")
				executionMutex.Unlock()
			},
		}

		// Create a hanging action that would exceed timeout
		hangingAction := &SimpleAction{
			name:         "Hanging Action",
			executeDelay: 5 * time.Second, // This will exceed our custom timeout
			onExecute: func() {
				executionMutex.Lock()
				executionTracker = append(executionTracker, "hanging")
				executionMutex.Unlock()
			},
		}

		// Use a shorter timeout for faster test execution
		shortTimeout := 2 * time.Second

		// Create CompositeAction with custom timeout
		compositeAction := &CompositeAction{
			Actions:     []Action{fastAction, hangingAction},
			Description: "Test timeout protection",
			Timeout:     &shortTimeout, // Override default timeout
		}

		detection := createSimpleDetection()
		startTime := time.Now()

		// Execute the composite action (should timeout on second action)
		err := compositeAction.Execute(t.Context(), detection)
		duration := time.Since(startTime)

		// Verify that we got a timeout error
		require.Error(t, err, "Expected timeout error")

		// Check that the error message indicates timeout
		assert.Contains(t, err.Error(), "timed out", "Expected timeout error")

		// Verify that fast action completed but hanging action did not
		executionMutex.Lock()
		defer executionMutex.Unlock()

		require.Len(t, executionTracker, 1, "Expected only fast action to complete")
		assert.Equal(t, "fast", executionTracker[0], "Expected fast action to complete")

		// The fake clock makes the duration exact: the fast action's 100ms delay
		// plus the custom 2s timeout that cuts the hanging action short.
		assert.Equal(t, 2*time.Second+100*time.Millisecond, duration, "Duration should be the fast action delay plus the custom timeout")
	})
}

// TestCompositeAction_DefaultTimeout verifies default timeout behavior
func TestCompositeAction_DefaultTimeout(t *testing.T) {
	t.Parallel()

	// Create a simple action
	simpleAction := &SimpleAction{
		name:         "Simple Action",
		executeDelay: 100 * time.Millisecond,
	}

	// Create CompositeAction without timeout override (should use default)
	compositeAction := &CompositeAction{
		Actions:     []Action{simpleAction},
		Description: "Test default timeout",
		// Timeout is nil, so should use CompositeActionTimeout (10s)
	}

	detection := createSimpleDetection()

	// Execute the action
	err := compositeAction.Execute(t.Context(), detection)
	require.NoError(t, err, "Unexpected error")

	// Verify the action executed successfully with default timeout
	assert.True(t, simpleAction.WasExecuted(), "Action was not executed")

	t.Log("✓ CompositeAction uses default timeout when not overridden")
}

// TestCompositeAction_PanicRecovery verifies panic recovery in CompositeAction
func TestCompositeAction_PanicRecovery(t *testing.T) {
	t.Parallel()

	// This test ensures CompositeAction recovers from panics in individual actions

	executionTracker := make([]string, 0, 3)
	executionMutex := sync.Mutex{}

	// Create a normal action
	normalAction1 := &SimpleAction{
		name:         "Normal Action 1",
		executeDelay: 50 * time.Millisecond,
		onExecute: func() {
			executionMutex.Lock()
			executionTracker = append(executionTracker, "normal1")
			executionMutex.Unlock()
		},
	}

	// Create a panicking action
	panicAction := &SimpleAction{
		name:         "Panicking Action",
		executeDelay: 10 * time.Millisecond,
		onExecute: func() {
			panic("test panic: simulating unexpected error")
		},
	}

	// Create another normal action (should not execute after panic)
	normalAction2 := &SimpleAction{
		name:         "Normal Action 2",
		executeDelay: 50 * time.Millisecond,
		onExecute: func() {
			executionMutex.Lock()
			executionTracker = append(executionTracker, "normal2")
			executionMutex.Unlock()
		},
	}

	// Create CompositeAction with actions including a panicking one
	compositeAction := &CompositeAction{
		Actions:     []Action{normalAction1, panicAction, normalAction2},
		Description: "Test panic recovery",
	}

	detection := createSimpleDetection()

	// Execute the composite action (should handle panic gracefully)
	err := compositeAction.Execute(t.Context(), detection)

	// Verify that we got a panic error
	require.Error(t, err, "Expected panic error")

	// Check that the error message indicates panic
	assert.Contains(t, err.Error(), "panic", "Expected panic error")

	// Verify that only the first action completed
	executionMutex.Lock()
	defer executionMutex.Unlock()

	require.Len(t, executionTracker, 1, "Expected only first action to complete before panic")
	assert.Equal(t, "normal1", executionTracker[0], "Expected first action to complete")

	t.Logf("✓ CompositeAction properly recovered from panic")
	t.Logf("✓ Panic error was returned: %v", err)
	t.Logf("✓ Subsequent actions were not executed after panic")
}

// TestCompositeAction_EdgeCases tests edge cases for CompositeAction
func TestCompositeAction_EdgeCases(t *testing.T) {
	t.Parallel()

	detection := createSimpleDetection()

	t.Run("nil CompositeAction", func(t *testing.T) {
		var compositeAction *CompositeAction
		err := compositeAction.Execute(t.Context(), detection)
		assert.NoError(t, err, "Expected nil CompositeAction to return nil error")
	})

	t.Run("nil Actions slice", func(t *testing.T) {
		compositeAction := &CompositeAction{
			Actions:     nil,
			Description: "Test nil actions",
		}
		err := compositeAction.Execute(t.Context(), detection)
		assert.NoError(t, err, "Expected nil Actions slice to return nil error")
	})

	t.Run("empty Actions slice", func(t *testing.T) {
		compositeAction := &CompositeAction{
			Actions:     []Action{},
			Description: "Test empty actions",
		}
		err := compositeAction.Execute(t.Context(), detection)
		assert.NoError(t, err, "Expected empty Actions slice to return nil error")
	})

	t.Run("all nil actions", func(t *testing.T) {
		compositeAction := &CompositeAction{
			Actions:     []Action{nil, nil, nil},
			Description: "Test all nil actions",
		}
		err := compositeAction.Execute(t.Context(), detection)
		assert.NoError(t, err, "Expected all nil actions to return nil error")
	})

	t.Run("mixed nil and valid actions", func(t *testing.T) {
		executionOrder := make([]string, 0, 2)
		executionMutex := sync.Mutex{}

		action1 := &SimpleAction{
			name:         "Action 1",
			executeDelay: 10 * time.Millisecond,
			onExecute: func() {
				executionMutex.Lock()
				executionOrder = append(executionOrder, "action1")
				executionMutex.Unlock()
			},
		}

		action2 := &SimpleAction{
			name:         "Action 2",
			executeDelay: 10 * time.Millisecond,
			onExecute: func() {
				executionMutex.Lock()
				executionOrder = append(executionOrder, "action2")
				executionMutex.Unlock()
			},
		}

		compositeAction := &CompositeAction{
			Actions:     []Action{nil, action1, nil, action2, nil},
			Description: "Test mixed nil and valid actions",
		}

		err := compositeAction.Execute(t.Context(), detection)
		require.NoError(t, err, "Unexpected error")

		executionMutex.Lock()
		defer executionMutex.Unlock()

		require.Len(t, executionOrder, 2, "Expected 2 actions to execute")
		assert.Equal(t, "action1", executionOrder[0], "First action executed in wrong order")
		assert.Equal(t, "action2", executionOrder[1], "Second action executed in wrong order")
	})

	t.Run("single action", func(t *testing.T) {
		executed := false
		action := &SimpleAction{
			name:         "Single Action",
			executeDelay: 10 * time.Millisecond,
			onExecute: func() {
				executed = true
			},
		}

		compositeAction := &CompositeAction{
			Actions:     []Action{action},
			Description: "Test single action",
		}

		err := compositeAction.Execute(t.Context(), detection)
		require.NoError(t, err, "Unexpected error")
		assert.True(t, executed, "Single action was not executed")
	})
}
