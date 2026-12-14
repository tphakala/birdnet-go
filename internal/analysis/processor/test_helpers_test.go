// test_helpers_test.go - Shared test helpers for processor package
// These helpers reduce duplication across test files and ensure consistent test setup.
package processor

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/detection"
)

// --- Audio Source Helpers ---

// testAudioSource returns a standard test audio source to avoid duplication.
func testAudioSource() datastore.AudioSource {
	return datastore.AudioSource{
		ID:          "test-source",
		SafeString:  "test-source",
		DisplayName: "test-source",
	}
}

// --- Detection Helpers ---

// testDetection creates a basic detection with sensible defaults for testing.
func testDetection() Detections {
	now := time.Now()
	return Detections{
		Result: detection.Result{
			Timestamp:  now,
			SourceNode: "test-node",
			AudioSource: detection.AudioSource{
				ID:          "test-source",
				SafeString:  "test-source",
				DisplayName: "test-source",
			},
			BeginTime: now,
			EndTime:   now.Add(15 * time.Second),
			Species: detection.Species{
				ScientificName: "Testus birdus",
				CommonName:     "Test Bird",
			},
			Confidence: 0.95,
			Model:      detection.DefaultModelInfo(),
		},
		Results: []detection.AdditionalResult{
			{Species: detection.Species{ScientificName: "Testus birdus", CommonName: "Test Bird"}, Confidence: 0.95},
		},
	}
}

// createSimpleDetection is an alias for testDetection for backward compatibility.
func createSimpleDetection() Detections {
	return testDetection()
}

// testDetectionWithSpecies creates a detection for a specific species.
func testDetectionWithSpecies(commonName, scientificName string, confidence float64) Detections {
	now := time.Now()
	return Detections{
		Result: detection.Result{
			Timestamp:  now,
			SourceNode: "test-node",
			AudioSource: detection.AudioSource{
				ID:          "test-source",
				SafeString:  "test-source",
				DisplayName: "test-source",
			},
			BeginTime: now,
			EndTime:   now.Add(15 * time.Second),
			Species: detection.Species{
				ScientificName: scientificName,
				CommonName:     commonName,
			},
			Confidence: confidence,
			Model:      detection.DefaultModelInfo(),
		},
		Results: []detection.AdditionalResult{
			{Species: detection.Species{ScientificName: scientificName, CommonName: commonName}, Confidence: confidence},
		},
	}
}

// --- Mock Action ---

// MockAction is a mock implementation of the Action interface for testing.
type MockAction struct {
	mu           sync.Mutex
	ExecuteFunc  func(data any) error // Legacy callback without context
	ExecuteCount int
}

func (m *MockAction) Execute(ctx context.Context, data any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ExecuteCount++
	if m.ExecuteFunc != nil {
		return m.ExecuteFunc(data)
	}
	return nil
}

// GetExecuteCount returns the execution count under the mock's lock so tests
// can read it without racing the job-queue worker goroutine that calls Execute.
func (m *MockAction) GetExecuteCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ExecuteCount
}

// GetDescription implements the Action interface.
func (m *MockAction) GetDescription() string {
	return "Mock Action for testing"
}

// --- Simple Action (for composite action tests) ---

// SimpleAction is a composite action step for tests: it waits executeDelay and then runs
// onExecute, unless the context ends during the wait.
type SimpleAction struct {
	name         string
	executeDelay time.Duration
	executeMutex sync.Mutex
	onExecute    func() // Callback for additional behavior
}

func (a *SimpleAction) Execute(ctx context.Context, data any) error {
	return a.ExecuteContext(ctx, data)
}

// ExecuteContext implements the ContextAction interface for proper context propagation.
func (a *SimpleAction) ExecuteContext(ctx context.Context, data any) error {
	a.executeMutex.Lock()
	defer a.executeMutex.Unlock()

	if a.executeDelay > 0 {
		if err := a.interruptibleSleep(ctx, a.executeDelay); err != nil {
			return err
		}
	}

	if a.onExecute != nil {
		a.onExecute()
	}

	return nil
}

// interruptibleSleep performs a sleep that can be interrupted by context cancellation.
func (a *SimpleAction) interruptibleSleep(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *SimpleAction) GetDescription() string {
	return a.name
}

// actionOfType returns the first action of type T that p builds for det.
func actionOfType[T Action](t *testing.T, p *Processor, det *Detections, settings *conf.Settings) T {
	t.Helper()
	for _, a := range p.getDefaultActions(det, settings) {
		if typed, ok := a.(T); ok {
			return typed
		}
	}
	var zero T
	require.Failf(t, "action not built", "no %T in the default actions", zero)
	return zero
}
