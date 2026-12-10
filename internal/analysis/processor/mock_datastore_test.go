// mock_datastore_test.go - Mock datastore and detection repository for action execution tests
//
// ActionMockDatastore and MockDetectionRepository back DatabaseAction, MqttAction
// and SSEAction tests. They simulate database ID assignment and capture saved
// detections for verification.
package processor

import (
	"context"
	"slices"
	"sync"

	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/detection"
)

// ActionMockDatastore is a datastore.Interface for testing action execution.
// It captures saved notes and simulates ID assignment.
//
// The interface is embedded and left nil, so a method that is not defined here
// panics with a nil pointer dereference instead of silently returning zero
// values. Production code reaches this mock through DatabaseAction.Ds and
// through the repository built by datastore.NewDetectionRepository. Besides the
// test accessors, the methods defined here are the ones it calls there: Save
// (DatabaseAction.Ds, and the repository's Save), SaveNoteComment (the
// repository's AddComment) and RecordClipSampleRate (the repository's
// RecordClipSampleRate, which SaveAudioAction calls through a processor's Repo).
type ActionMockDatastore struct {
	datastore.Interface

	mu           sync.Mutex
	nextID       uint // Simple counter, mutex provides synchronization
	savedNotes   []*datastore.Note
	savedResults [][]datastore.Results
	saveErr      error
	failSaves    int   // number of upcoming Save calls that fail with failSavesErr
	failSavesErr error // error returned by those calls
	saveCalls    int   // number of Save calls, failed or not
}

// NewActionMockDatastore creates a new mock datastore starting with ID 1.
func NewActionMockDatastore() *ActionMockDatastore {
	return &ActionMockDatastore{
		nextID: 1,
	}
}

// Save implements datastore.Interface.Save.
// Assigns an auto-incrementing ID and stores the note.
func (m *ActionMockDatastore) Save(note *datastore.Note, results []datastore.Results) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.saveCalls++
	if m.failSaves > 0 {
		m.failSaves--
		return m.failSavesErr
	}
	if m.saveErr != nil {
		return m.saveErr
	}

	// Simulate database ID assignment
	note.ID = m.nextID
	m.nextID++

	// Store copies for verification (prevent mutation of internal state)
	noteCopy := *note
	m.savedNotes = append(m.savedNotes, &noteCopy)
	var resultsCopy []datastore.Results
	if results != nil {
		resultsCopy = slices.Clone(results)
	}
	m.savedResults = append(m.savedResults, resultsCopy)

	return nil
}

// FailNextSaves makes the next n Save calls return err; later calls behave as usual.
func (m *ActionMockDatastore) FailNextSaves(n int, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failSaves = n
	m.failSavesErr = err
}

// GetSaveCalls returns the number of Save calls, failed or not.
func (m *ActionMockDatastore) GetSaveCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.saveCalls
}

// GetSavedNotes returns deep copies of all notes that were saved.
// Returns copies to prevent callers from mutating internal state.
func (m *ActionMockDatastore) GetSavedNotes() []*datastore.Note {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]*datastore.Note, len(m.savedNotes))
	for i, n := range m.savedNotes {
		if n == nil {
			continue
		}
		noteCopy := *n
		result[i] = &noteCopy
	}
	return result
}

// GetLastSavedNote returns a copy of the most recently saved note.
func (m *ActionMockDatastore) GetLastSavedNote() *datastore.Note {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.savedNotes) == 0 {
		return nil
	}
	n := m.savedNotes[len(m.savedNotes)-1]
	if n == nil {
		return nil
	}
	noteCopy := *n
	return &noteCopy
}

// GetLastSavedResults returns a copy of the most recently saved results.
func (m *ActionMockDatastore) GetLastSavedResults() []datastore.Results {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.savedResults) == 0 {
		return nil
	}
	last := m.savedResults[len(m.savedResults)-1]
	return slices.Clone(last)
}

// SetSaveError sets an error to be returned on next Save call.
func (m *ActionMockDatastore) SetSaveError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saveErr = err
}

// SaveNoteComment is a no-op: the detection repository wrapping this mock calls
// it from AddComment.
func (m *ActionMockDatastore) SaveNoteComment(_ *datastore.NoteComment) error {
	return nil
}

// RecordClipSampleRate is a no-op: the detection repository wrapping this mock
// calls it from its RecordClipSampleRate.
func (m *ActionMockDatastore) RecordClipSampleRate(_ context.Context, _ uint, _ string, _ int) error {
	return nil
}

// MockDetectionRepository is a datastore.DetectionRepository for testing.
// It simulates database ID assignment and captures saved detections for verification.
//
// The interface is embedded and left nil, so a method that is not defined here
// panics with a nil pointer dereference instead of silently returning zero
// values. AddComment (DatabaseAction, for unlikely detections) and
// RecordClipSampleRate (SaveAudioAction, through a processor's Repo) are called
// by production code on a Repo that is or embeds this mock, so they stay as no-ops.
type MockDetectionRepository struct {
	datastore.DetectionRepository

	mu                     sync.Mutex
	nextID                 uint
	savedCount             int
	saveErr                error
	savedResult            *detection.Result
	savedAdditionalResults []detection.AdditionalResult // Captures additional results for verification
}

// NewMockDetectionRepository creates a new mock repository starting with ID 1.
func NewMockDetectionRepository() *MockDetectionRepository {
	return &MockDetectionRepository{
		nextID: 1,
	}
}

// Save implements datastore.DetectionRepository.Save.
func (m *MockDetectionRepository) Save(_ context.Context, result *detection.Result, additionalResults []detection.AdditionalResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.saveErr != nil {
		return m.saveErr
	}

	// Simulate database ID assignment
	result.ID = m.nextID
	m.nextID++
	m.savedCount++
	m.savedResult = result
	m.savedAdditionalResults = additionalResults // Capture for verification

	return nil
}

// SetSaveError sets an error to be returned on next Save call.
func (m *MockDetectionRepository) SetSaveError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saveErr = err
}

// GetSavedCount returns the number of times Save was called successfully.
func (m *MockDetectionRepository) GetSavedCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.savedCount
}

// GetLastSavedResult returns the last saved detection result.
func (m *MockDetectionRepository) GetLastSavedResult() *detection.Result {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.savedResult
}

// GetLastSavedAdditionalResults returns the additional results from the last Save call.
func (m *MockDetectionRepository) GetLastSavedAdditionalResults() []detection.AdditionalResult {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.savedAdditionalResults
}

// CountAll returns the number of successful Save calls.
func (m *MockDetectionRepository) CountAll(_ context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return int64(m.savedCount), nil
}

// AddComment is a no-op.
func (m *MockDetectionRepository) AddComment(_ context.Context, _, _ string) error { return nil }

// RecordClipSampleRate is a no-op.
func (m *MockDetectionRepository) RecordClipSampleRate(_ context.Context, _ uint, _ string, _ int) error {
	return nil
}
