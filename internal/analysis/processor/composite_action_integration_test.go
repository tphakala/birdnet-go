// composite_action_integration_test.go - Full integration tests for CompositeAction
//
// These tests verify the complete data flow from DatabaseAction through
// MQTT and SSE actions, ensuring DetectionContext properly propagates IDs.
package processor

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
)

// TestCompositeAction_RepoPath_DatabaseToMQTT_IDPropagation verifies that the
// detection ID flows correctly when using the DetectionRepository path (production).
// It sets the Repo field on DatabaseAction, which is how the Processor configures
// it in production. TestCompositeAction_FullPipeline_DatabaseMQTTSSE exercises the
// Ds (legacy) path; this test ensures the Repo path also propagates the ID through
// DetectionContext to MQTT.
func TestCompositeAction_RepoPath_DatabaseToMQTT_IDPropagation(t *testing.T) {
	t.Parallel()

	// Setup shared components
	mockDs := NewActionMockDatastore()
	mockMqtt := NewMockMQTTClient()
	settings := &conf.Settings{Debug: true}
	settings.Realtime.MQTT.Enabled = true
	settings.Realtime.MQTT.Topic = testMQTTTopic
	eventTracker := NewEventTracker(testEventTrackerInterval)

	// Create a real DetectionRepository wrapping the mock datastore,
	// matching the production setup in processor.go line 381
	repo := datastore.NewDetectionRepository(mockDs, nil)

	// Create shared DetectionContext
	detectionCtx := &DetectionContext{}

	det := testDetection()

	// Create DatabaseAction with BOTH Ds and Repo set (production configuration).
	// When Repo is non-nil, the Repo path is taken (lines 89-103 of actions_database.go).
	dbAction := &DatabaseAction{
		Settings:     settings,
		Ds:           mockDs, // Legacy fallback (not used when Repo is set)
		Repo:         repo,   // Production path — DetectionRepository
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
		DetectionCtx: detectionCtx,
	}

	mqttAction := &MqttAction{
		Settings:     settings,
		Result:       det.Result,
		MqttClient:   mockMqtt,
		EventTracker: eventTracker,
		DetectionCtx: detectionCtx,
	}

	// Create CompositeAction: Database first, then MQTT
	composite := &CompositeAction{
		Actions:     []Action{dbAction, mqttAction},
		Description: "Repo path: Database save then MQTT publish",
	}

	// Execute
	err := composite.Execute(t.Context(), det)
	require.NoError(t, err)

	// Verify database saved with assigned ID
	savedNote := mockDs.GetLastSavedNote()
	require.NotNil(t, savedNote)
	assert.Equal(t, uint(1), savedNote.ID, "First save should get ID 1")

	// Verify DetectionContext was updated with the database ID
	assert.Equal(t, uint64(1), detectionCtx.NoteID.Load(),
		"DetectionContext should contain database ID from Repo path")

	// Verify MQTT payload contains the database ID
	payload := mockMqtt.GetPublishedPayload()
	require.NotEmpty(t, payload)

	var jsonMap map[string]any
	err = json.Unmarshal([]byte(payload), &jsonMap)
	require.NoError(t, err)

	detectionID, ok := jsonMap["detectionId"].(float64)
	require.True(t, ok, "detectionId should be present in MQTT payload")
	assert.InDelta(t, float64(1), detectionID, 0.001,
		"MQTT payload should contain database ID from Repo path")

	// Verify that the redundant embedded Note.ID is NOT in the payload (GitHub #109).
	// The canonical field is "detectionId" — "ID" was a redundant leak from the embedded Note.
	_, hasNoteID := jsonMap["ID"]
	assert.False(t, hasNoteID,
		"Redundant 'ID' field must not appear in MQTT payload — use 'detectionId' (GitHub #109)")
}

// TestCompositeAction_FullPipeline_DatabaseMQTTSSE verifies the complete
// detection pipeline with all three actions.
func TestCompositeAction_FullPipeline_DatabaseMQTTSSE(t *testing.T) {
	t.Parallel()

	// Setup shared components
	mockDs := NewActionMockDatastore()
	mockMqtt := NewMockMQTTClient()
	mockSSE := NewMockSSEBroadcaster()
	settings := &conf.Settings{Debug: true}
	settings.Realtime.MQTT.Enabled = true
	settings.Realtime.MQTT.Topic = testMQTTTopic
	eventTracker := NewEventTracker(testEventTrackerInterval)

	// Create shared DetectionContext
	detectionCtx := &DetectionContext{}

	// Create detection with specific species
	det := testDetectionWithSpecies("Great Tit", "Parus major", 0.92)

	// Create all actions with shared context
	dbAction := &DatabaseAction{
		Settings:     settings,
		Ds:           mockDs,
		Result:       det.Result,
		Results:      det.Results,
		EventTracker: eventTracker,
		DetectionCtx: detectionCtx,
	}

	mqttAction := &MqttAction{
		Settings:     settings,
		Result:       det.Result,
		MqttClient:   mockMqtt,
		EventTracker: eventTracker,
		DetectionCtx: detectionCtx,
	}

	sseAction := &SSEAction{
		Settings:       settings,
		Result:         det.Result,
		EventTracker:   eventTracker,
		DetectionCtx:   detectionCtx,
		SSEBroadcaster: mockSSE.BroadcastFunc(),
	}

	// Create CompositeAction: Database -> MQTT -> SSE
	composite := &CompositeAction{
		Actions:     []Action{dbAction, mqttAction, sseAction},
		Description: "Full detection pipeline",
	}

	// Execute
	err := composite.Execute(t.Context(), det)
	require.NoError(t, err)

	// Verify all actions executed
	savedNote := mockDs.GetLastSavedNote()
	require.NotNil(t, savedNote, "Database should have saved note")
	assert.Equal(t, "Great Tit", savedNote.CommonName)

	require.NotEmpty(t, mockMqtt.GetPublishedPayload(), "MQTT should have published")

	sseNote := mockSSE.GetLastNote()
	require.NotNil(t, sseNote, "SSE should have broadcasted")

	// Verify all actions received the same ID
	expectedID := uint(1)
	assert.Equal(t, expectedID, savedNote.ID, "Database note ID")
	assert.Equal(t, uint64(expectedID), detectionCtx.NoteID.Load(),
		"DetectionContext should contain database ID")

	var mqttPayload map[string]any
	err = json.Unmarshal([]byte(mockMqtt.GetPublishedPayload()), &mqttPayload)
	require.NoError(t, err)
	detectionID, ok := mqttPayload["detectionId"].(float64)
	require.True(t, ok, "detectionId should be float64")
	assert.InDelta(t, float64(expectedID), detectionID, 0.001,
		"MQTT payload detection ID")

	assert.Equal(t, expectedID, sseNote.ID, "SSE note ID")
}

// TestCompositeAction_SequentialExecution verifies that actions execute
// in order, not concurrently.
func TestCompositeAction_SequentialExecution(t *testing.T) {
	t.Parallel()

	executionOrder := make([]string, 0, 3)
	executionMu := sync.Mutex{}

	action1 := &SimpleAction{
		name:         "First Action",
		executeDelay: 50 * time.Millisecond,
		onExecute: func() {
			executionMu.Lock()
			executionOrder = append(executionOrder, "first")
			executionMu.Unlock()
		},
	}

	action2 := &SimpleAction{
		name:         "Second Action",
		executeDelay: 50 * time.Millisecond,
		onExecute: func() {
			executionMu.Lock()
			executionOrder = append(executionOrder, "second")
			executionMu.Unlock()
		},
	}

	action3 := &SimpleAction{
		name:         "Third Action",
		executeDelay: 50 * time.Millisecond,
		onExecute: func() {
			executionMu.Lock()
			executionOrder = append(executionOrder, "third")
			executionMu.Unlock()
		},
	}

	composite := &CompositeAction{
		Actions:     []Action{action1, action2, action3},
		Description: "Sequential execution test",
	}

	err := composite.Execute(t.Context(), nil)
	require.NoError(t, err)

	executionMu.Lock()
	defer executionMu.Unlock()

	require.Len(t, executionOrder, 3)
	assert.Equal(t, "first", executionOrder[0])
	assert.Equal(t, "second", executionOrder[1])
	assert.Equal(t, "third", executionOrder[2])
}

// TestCompositeAction_MultipleDetections verifies that multiple detections get
// unique sequential IDs, through the legacy datastore path and through the
// DetectionRepository path (production).
func TestCompositeAction_MultipleDetections(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		useRepo bool
	}{
		{"legacy datastore", false},
		{"repository", true},
	}

	species := []struct {
		common     string
		scientific string
	}{
		{"American Robin", "Turdus migratorius"},
		{"Great Tit", "Parus major"},
		{"Blue Jay", "Cyanocitta cristata"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mockDs := NewActionMockDatastore()
			mockMqtt := NewMockMQTTClient()
			settings := &conf.Settings{Debug: true}
			settings.Realtime.MQTT.Enabled = true
			settings.Realtime.MQTT.Topic = testMQTTTopic
			eventTracker := NewEventTracker(testEventTrackerInterval)

			// The repository wraps the same mock datastore, so the saved notes
			// are visible on both paths.
			var repo datastore.DetectionRepository
			if tt.useRepo {
				repo = datastore.NewDetectionRepository(mockDs, nil)
			}

			for i, s := range species {
				detectionCtx := &DetectionContext{} // Fresh context per detection
				det := testDetectionWithSpecies(s.common, s.scientific, 0.9)

				dbAction := &DatabaseAction{
					Settings:     settings,
					Ds:           mockDs,
					Repo:         repo,
					Result:       det.Result,
					Results:      det.Results,
					EventTracker: eventTracker,
					DetectionCtx: detectionCtx,
				}

				mqttAction := &MqttAction{
					Settings:     settings,
					Result:       det.Result,
					MqttClient:   mockMqtt,
					EventTracker: eventTracker,
					DetectionCtx: detectionCtx,
				}

				composite := &CompositeAction{
					Actions:     []Action{dbAction, mqttAction},
					Description: "Multi-detection test",
				}

				err := composite.Execute(t.Context(), det)
				require.NoError(t, err, "Detection %d (%s) should succeed", i, s.common)

				// Verify DetectionContext has the correct ID
				expectedID := uint64(i + 1)
				assert.Equal(t, expectedID, detectionCtx.NoteID.Load(),
					"Detection %d should have ID %d", i, expectedID)

				// Verify MQTT payload
				payload := mockMqtt.GetPublishedPayload()
				require.NotEmpty(t, payload)

				var jsonMap map[string]any
				err = json.Unmarshal([]byte(payload), &jsonMap)
				require.NoError(t, err)

				detectionID, ok := jsonMap["detectionId"].(float64)
				require.True(t, ok)
				assert.InDelta(t, float64(expectedID), detectionID, 0.001,
					"MQTT detection %d should have ID %d", i, expectedID)
			}

			// Verify all detections saved with unique IDs, in order
			savedNotes := mockDs.GetSavedNotes()
			require.Len(t, savedNotes, len(species))

			for i, s := range species {
				assert.Equal(t, uint(i+1), savedNotes[i].ID)
				assert.Equal(t, s.common, savedNotes[i].CommonName)
			}
		})
	}
}
