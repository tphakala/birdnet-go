// mqtt_action_test.go - Tests for MqttAction.Execute()
//
// These tests verify that MqttAction correctly:
// - Reads detection ID from DetectionContext
// - Generates correct JSON payload with all fields
// - Includes sourceId (the audio source ID) in the payload
package processor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/detection"
	"github.com/tphakala/birdnet-go/internal/mqtt"
)

// MockMQTTClient captures published messages for testing.
type MockMQTTClient struct {
	mu               sync.Mutex
	connected        bool
	publishedTopic   string
	publishedPayload string
	publishErr       error
	// failNextPublishes fails that many publishes with failNextErr, then succeeds.
	failNextPublishes int
	failNextErr       error
	connectErr        error
	publishCalls      int
	reconnectLoops    int
	disconnectCalls   int
	// messages records every successful publish in order.
	messages []publishedMessage
	// topicErrs fails publishes to specific topics only.
	topicErrs map[string]error
	// onConnectHandler stores the last handler registered via RegisterOnConnectHandler.
	onConnectHandler mqtt.OnConnectHandler
}

// publishedMessage is one publish captured by MockMQTTClient.
type publishedMessage struct {
	topic   string
	payload string
	retain  bool // true only for PublishWithRetain(..., true)
}

// NewMockMQTTClient creates a new mock MQTT client.
func NewMockMQTTClient() *MockMQTTClient {
	return &MockMQTTClient{connected: true}
}

func (m *MockMQTTClient) Connect(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.connectErr != nil {
		return m.connectErr
	}
	m.connected = true
	return nil
}

func (m *MockMQTTClient) Publish(ctx context.Context, topic, payload string) error {
	return m.publish(ctx, topic, payload, false)
}

func (m *MockMQTTClient) publish(ctx context.Context, topic, payload string, retain bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.publishCalls++
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.failNextPublishes > 0 {
		m.failNextPublishes--
		return m.failNextErr
	}
	if m.publishErr != nil {
		return m.publishErr
	}
	if err := m.topicErrs[topic]; err != nil {
		return err
	}
	m.publishedTopic = topic
	m.publishedPayload = payload
	m.messages = append(m.messages, publishedMessage{topic: topic, payload: payload, retain: retain})
	return nil
}

func (m *MockMQTTClient) PublishWithRetain(ctx context.Context, topic, payload string, retain bool) error {
	return m.publish(ctx, topic, payload, retain)
}

func (m *MockMQTTClient) IsConnected() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connected
}

func (m *MockMQTTClient) Disconnect() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.disconnectCalls++
	m.connected = false
}

func (m *MockMQTTClient) StartReconnectLoop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reconnectLoops++
}

func (m *MockMQTTClient) TestConnection(_ context.Context, _ chan<- mqtt.TestResult) {}
func (m *MockMQTTClient) SetControlChannel(_ chan string)                            {}

// RegisterOnConnectHandler stores the handler so tests can invoke it directly.
func (m *MockMQTTClient) RegisterOnConnectHandler(h mqtt.OnConnectHandler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onConnectHandler = h
}

// OnConnectHandler returns the last handler registered, or nil.
func (m *MockMQTTClient) OnConnectHandler() mqtt.OnConnectHandler {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.onConnectHandler
}

// ReconnectLoopStarts returns how many times StartReconnectLoop was called.
func (m *MockMQTTClient) ReconnectLoopStarts() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reconnectLoops
}

// DisconnectCalls returns how many times Disconnect was called.
func (m *MockMQTTClient) DisconnectCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.disconnectCalls
}

// GetPublishedPayload returns the last published payload.
func (m *MockMQTTClient) GetPublishedPayload() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.publishedPayload
}

// GetPublishedTopic returns the last published topic.
func (m *MockMQTTClient) GetPublishedTopic() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.publishedTopic
}

// SetConnected sets the connection state.
func (m *MockMQTTClient) SetConnected(connected bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connected = connected
}

// SetPublishError sets an error to be returned on Publish.
func (m *MockMQTTClient) SetPublishError(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.publishErr = err
}

// FailNextPublishes makes the next n publishes return err, after which publishes succeed.
func (m *MockMQTTClient) FailNextPublishes(n int, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failNextPublishes = n
	m.failNextErr = err
}

// SetTopicError makes publishes to topic fail with err; other topics succeed.
func (m *MockMQTTClient) SetTopicError(topic string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.topicErrs == nil {
		m.topicErrs = make(map[string]error)
	}
	m.topicErrs[topic] = err
}

// GetPublishedMessages returns a copy of every successful publish, in order.
func (m *MockMQTTClient) GetPublishedMessages() []publishedMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.messages)
}

// GetPublishCalls returns the number of Publish calls.
func (m *MockMQTTClient) GetPublishCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.publishCalls
}

// Compile-time check that MockMQTTClient implements mqtt.Client
var _ mqtt.Client = (*MockMQTTClient)(nil)

// testMQTTTopic is the default topic used in MQTT tests.
const testMQTTTopic = "birdnet/detections"

// TestMqttAction_Execute_PayloadContainsAllFields verifies that the MQTT
// payload contains all expected fields from the Result.
func TestMqttAction_Execute_PayloadContainsAllFields(t *testing.T) {
	t.Parallel()

	mockClient := NewMockMQTTClient()
	settings := &conf.Settings{
		Debug: true,
	}
	settings.Realtime.MQTT.Enabled = true
	settings.Realtime.MQTT.Topic = testMQTTTopic

	eventTracker := NewEventTracker(testEventTrackerInterval)

	// Create detection with all fields populated
	now := time.Now()
	det := Detections{
		Result: detection.Result{
			Timestamp:  now,
			SourceNode: "test-node",
			AudioSource: detection.AudioSource{
				ID:          "rtsp://camera1",
				SafeString:  "camera1",
				DisplayName: "Camera 1",
			},
			BeginTime: now,
			EndTime:   now.Add(15 * time.Second),
			Species: detection.Species{
				ScientificName: "Turdus migratorius",
				CommonName:     "American Robin",
				Code:           "amerob",
			},
			Confidence:     0.95,
			Latitude:       42.0,
			Longitude:      -71.0,
			ClipName:       "test_clip.wav",
			ProcessingTime: 100 * time.Millisecond,
			Occurrence:     0.85,
			Model:          detection.DefaultModelInfo(),
		},
	}

	detectionCtx := &DetectionContext{}
	detectionCtx.NoteID.Store(123)
	detectionCtx.ClipSaved.Store(true) // Simulate successful audio export

	action := &MqttAction{
		Settings:       settings,
		Result:         det.Result,
		MqttClient:     mockClient,
		EventTracker:   eventTracker,
		DetectionCtx:   detectionCtx,
		BirdImageCache: nil, // Not needed for this test
	}

	err := action.Execute(t.Context(), nil)
	require.NoError(t, err)

	// Parse payload
	var jsonMap map[string]any
	err = json.Unmarshal([]byte(mockClient.GetPublishedPayload()), &jsonMap)
	require.NoError(t, err)

	// Verify critical fields are present (matches contract test expectations)
	assert.Equal(t, "American Robin", jsonMap["CommonName"])
	assert.Equal(t, "Turdus migratorius", jsonMap["ScientificName"])
	confidence, ok := jsonMap["Confidence"].(float64)
	require.True(t, ok, "Confidence should be float64")
	assert.InDelta(t, 0.95, confidence, 0.001)
	assert.Equal(t, "test_clip.wav", jsonMap["ClipName"])
	detectionID, ok := jsonMap["detectionId"].(float64)
	require.True(t, ok, "detectionId should be float64")
	assert.InDelta(t, float64(123), detectionID, 0.001)
	assert.Equal(t, "rtsp://camera1", jsonMap["sourceId"])

	// Verify Date and Time format
	assert.Regexp(t, `^\d{4}-\d{2}-\d{2}$`, jsonMap["Date"], "Date should be YYYY-MM-DD")
	assert.Regexp(t, `^\d{2}:\d{2}:\d{2}$`, jsonMap["Time"], "Time should be HH:MM:SS")
}

// opaqueError wraps cause under a message that carries no transient connection
// marker, so a classifier can only recognize it through errors.Is.
type opaqueError struct{ cause error }

func (opaqueError) Error() string { return "broker closed the stream" }

func (e opaqueError) Unwrap() error { return e.cause }

// TestMqttAction_Execute_TransientError_NonFatal verifies that transient connection
// errors (not connected, connection lost, EOF as text, a wrapped io.EOF) are
// absorbed by MqttAction and do NOT fail the action.
// This is the key behavioral change for GitHub #2397: the detection is safe in the
// database, so a missed MQTT notification is not data loss.
func TestMqttAction_Execute_TransientError_NonFatal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
	}{
		{name: "not connected", err: fmt.Errorf("not connected to MQTT broker")},
		{name: "connection lost", err: fmt.Errorf("connection lost")},
		{name: "EOF in the message", err: fmt.Errorf("read: EOF")},
		// The message has no transient marker, so only the wrapped io.EOF can classify it.
		{name: "wrapped io.EOF", err: opaqueError{cause: io.EOF}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mockClient := NewMockMQTTClient()
			mockClient.SetPublishError(tt.err)

			settings := &conf.Settings{
				Debug: true,
			}
			settings.Realtime.MQTT.Enabled = true
			settings.Realtime.MQTT.Topic = testMQTTTopic

			eventTracker := NewEventTracker(testEventTrackerInterval)

			det := testDetection()
			detectionCtx := &DetectionContext{}
			detectionCtx.NoteID.Store(1)

			action := &MqttAction{
				Settings:     settings,
				Result:       det.Result,
				MqttClient:   mockClient,
				EventTracker: eventTracker,
				DetectionCtx: detectionCtx,
			}

			// Transient connection errors should return nil (non-fatal)
			err := action.Execute(t.Context(), nil)
			require.NoError(t, err, "Transient connection error should be non-fatal (detection is safe in DB)")
		})
	}
}

// TestMqttAction_Execute_PublishesToConfiguredTopic verifies that the message
// is published to the configured topic.
func TestMqttAction_Execute_PublishesToConfiguredTopic(t *testing.T) {
	t.Parallel()

	mockClient := NewMockMQTTClient()
	settings := &conf.Settings{
		Debug: true,
	}
	settings.Realtime.MQTT.Enabled = true
	settings.Realtime.MQTT.Topic = "homeassistant/sensor/birdnet/state"

	eventTracker := NewEventTracker(testEventTrackerInterval)

	det := testDetection()
	detectionCtx := &DetectionContext{}
	detectionCtx.NoteID.Store(1)

	action := &MqttAction{
		Settings:     settings,
		Result:       det.Result,
		MqttClient:   mockClient,
		EventTracker: eventTracker,
		DetectionCtx: detectionCtx,
	}

	err := action.Execute(t.Context(), nil)
	require.NoError(t, err)

	assert.Equal(t, "homeassistant/sensor/birdnet/state", mockClient.GetPublishedTopic(),
		"Should publish to configured topic")
}

// TestMqttAction_Execute_WithoutDetectionContext verifies that MqttAction works
// even without DetectionContext (detectionId will be 0).
func TestMqttAction_Execute_WithoutDetectionContext(t *testing.T) {
	t.Parallel()

	mockClient := NewMockMQTTClient()
	settings := &conf.Settings{
		Debug: true,
	}
	settings.Realtime.MQTT.Enabled = true
	settings.Realtime.MQTT.Topic = testMQTTTopic

	eventTracker := NewEventTracker(testEventTrackerInterval)

	det := testDetection()

	action := &MqttAction{
		Settings:     settings,
		Result:       det.Result,
		MqttClient:   mockClient,
		EventTracker: eventTracker,
		DetectionCtx: nil, // No DetectionContext
	}

	err := action.Execute(t.Context(), nil)
	require.NoError(t, err, "Should succeed without DetectionContext")

	var jsonMap map[string]any
	err = json.Unmarshal([]byte(mockClient.GetPublishedPayload()), &jsonMap)
	require.NoError(t, err)

	// detectionId should be 0 when no DetectionContext
	detectionID, ok := jsonMap["detectionId"].(float64)
	require.True(t, ok, "detectionId should be float64")
	assert.InDelta(t, float64(0), detectionID, 0.001,
		"detectionId should be 0 without DetectionContext")
}

// TestMqttAction_Execute_EmptyTopic verifies that MqttAction returns error
// when topic is not configured.
func TestMqttAction_Execute_EmptyTopic(t *testing.T) {
	t.Parallel()

	mockClient := NewMockMQTTClient()
	settings := &conf.Settings{
		Debug: true,
	}
	settings.Realtime.MQTT.Enabled = true
	settings.Realtime.MQTT.Topic = "" // Empty topic

	eventTracker := NewEventTracker(testEventTrackerInterval)

	det := testDetection()
	detectionCtx := &DetectionContext{}
	detectionCtx.NoteID.Store(1)

	action := &MqttAction{
		Settings:     settings,
		Result:       det.Result,
		MqttClient:   mockClient,
		EventTracker: eventTracker,
		DetectionCtx: detectionCtx,
	}

	err := action.Execute(t.Context(), nil)
	require.Error(t, err, "Should return error for empty topic")
	assert.Contains(t, err.Error(), "MQTT topic is not specified", "Error should mention topic")
}

// TestMqttAction_Execute_FollowsReconfigureAfterBuild verifies that an action
// built before a settings change or a client reconfigure uses the settings and
// client in effect when it executes, the way a queued retry does. Settings are
// replaced, never mutated, and a reconfigure swaps the client, so the action
// must not keep the snapshot and client it was built with.
// Not parallel: it publishes global settings.
func TestMqttAction_Execute_FollowsReconfigureAfterBuild(t *testing.T) {
	const (
		changedTopic = "birdnet/changed"
		// testSourceID is the audio source ID testDetection carries; with HA
		// discovery enabled the detection is also republished to its topic.
		testSourceID = "test-source"
	)

	tests := []struct {
		name   string
		change func(p *Processor, initial *conf.Settings, newClient *MockMQTTClient)
		// wantOld and wantNew are the topics expected on the old and the new client.
		wantOld, wantNew []string
	}{
		{
			name: "mqtt disabled",
			change: func(_ *Processor, initial *conf.Settings, _ *MockMQTTClient) {
				updated := conf.CloneSettings(initial)
				updated.Realtime.MQTT.Enabled = false
				conf.StoreSettings(updated)
			},
		},
		{
			name: "topic changed",
			change: func(_ *Processor, initial *conf.Settings, _ *MockMQTTClient) {
				updated := conf.CloneSettings(initial)
				updated.Realtime.MQTT.Topic = changedTopic
				conf.StoreSettings(updated)
			},
			wantOld: []string{changedTopic, mqtt.SourceDetectionTopic(changedTopic, testSourceID)},
		},
		{
			name: "home assistant discovery disabled",
			change: func(_ *Processor, initial *conf.Settings, _ *MockMQTTClient) {
				updated := conf.CloneSettings(initial)
				updated.Realtime.MQTT.HomeAssistant.Enabled = false
				conf.StoreSettings(updated)
			},
			wantOld: []string{testMQTTTopic},
		},
		{
			name: "client replaced",
			change: func(p *Processor, _ *conf.Settings, newClient *MockMQTTClient) {
				p.SetMQTTClient(newClient)
			},
			wantNew: []string{testMQTTTopic, mqtt.SourceDetectionTopic(testMQTTTopic, testSourceID)},
		},
		{
			name: "client removed",
			change: func(p *Processor, _ *conf.Settings, _ *MockMQTTClient) {
				p.DisconnectMQTTClient()
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prev := conf.GetSettings()
			t.Cleanup(func() { conf.StoreSettings(prev) })

			initial := &conf.Settings{}
			initial.Realtime.MQTT.Enabled = true
			initial.Realtime.MQTT.Topic = testMQTTTopic
			initial.Realtime.MQTT.HomeAssistant.Enabled = true
			// Keep the once-per-day range filter gate closed so getDefaultActions
			// does not publish a settings snapshot of its own.
			initial.BirdNET.RangeFilter.LastUpdated = time.Now()
			conf.StoreSettings(initial)

			oldClient := NewMockMQTTClient()
			newClient := NewMockMQTTClient()
			p := &Processor{Settings: initial, EventTracker: NewEventTracker(time.Hour), MqttClient: oldClient}

			action := defaultActionOfType[*MqttAction](t, p, initial)

			tt.change(p, initial, newClient)

			require.NoError(t, action.Execute(t.Context(), nil))

			topics := func(c *MockMQTTClient) []string {
				msgs := c.GetPublishedMessages()
				out := make([]string, 0, len(msgs))
				for _, m := range msgs {
					out = append(out, m.topic)
				}
				return out
			}
			assert.ElementsMatch(t, tt.wantOld, topics(oldClient), "messages on the client the action was built with")
			assert.ElementsMatch(t, tt.wantNew, topics(newClient), "messages on the replacement client")
			if tt.wantOld == nil {
				assert.Zero(t, oldClient.GetPublishCalls(), "no publish attempt on the old client")
			}
		})
	}
}

// TestMqttAction_Execute_IncludesClipName verifies that MqttAction puts ClipName in
// the MQTT payload whether or not audio export has finished: audio export runs
// independently of the publish, so the name is never withheld (GitHub #107).
func TestMqttAction_Execute_IncludesClipName(t *testing.T) {
	t.Parallel()

	const clipName = "2024/01/parus_major_95p_20240115T120000Z.wav"

	tests := []struct {
		name string
		// clipSaved is the export state in the DetectionContext: false before
		// audio export has run, true once it succeeded.
		clipSaved bool
	}{
		{name: "export not yet run", clipSaved: false},
		{name: "export succeeded", clipSaved: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mockClient := NewMockMQTTClient()
			settings := &conf.Settings{}
			settings.Realtime.MQTT.Enabled = true
			settings.Realtime.MQTT.Topic = testMQTTTopic

			eventTracker := NewEventTracker(testEventTrackerInterval)

			det := testDetection()
			det.Result.ClipName = clipName

			detectionCtx := &DetectionContext{}
			detectionCtx.NoteID.Store(1)
			detectionCtx.ClipSaved.Store(tt.clipSaved)

			action := &MqttAction{
				Settings:     settings,
				Result:       det.Result,
				MqttClient:   mockClient,
				EventTracker: eventTracker,
				DetectionCtx: detectionCtx,
			}

			err := action.Execute(t.Context(), nil)
			require.NoError(t, err)

			var jsonMap map[string]any
			err = json.Unmarshal([]byte(mockClient.GetPublishedPayload()), &jsonMap)
			require.NoError(t, err)

			assert.Equal(t, clipName, jsonMap["ClipName"],
				"ClipName should always be included; audio export runs independently")
		})
	}
}

// mockSpeciesTimeSource is a controllable speciesDetectionTimeSource for tests.
type mockSpeciesTimeSource struct {
	first    *time.Time
	last     *time.Time
	err      error
	honorCtx bool // when set, block until the query context is done and return ctx.Err() (models a slow query hitting the timeout/cancellation)

	calls       int
	gotName     string
	gotBefore   time.Time
	gotDeadline bool // whether the received context carried the per-query timeout deadline
}

func (m *mockSpeciesTimeSource) GetSpeciesFirstAndLastDetectionTimeBefore(ctx context.Context, scientificName string, before time.Time) (first, last *time.Time, err error) {
	m.calls++
	m.gotName = scientificName
	m.gotBefore = before
	_, m.gotDeadline = ctx.Deadline()
	if m.honorCtx {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	return m.first, m.last, m.err
}

// TestMqttAction_Execute_SpeciesDetectionTimes_Populated verifies that the
// payload carries the species' first-ever and most-recent previous detection
// times when the datastore provides them.
func TestMqttAction_Execute_SpeciesDetectionTimes_Populated(t *testing.T) {
	t.Parallel()

	mockClient := NewMockMQTTClient()
	settings := &conf.Settings{Debug: true}
	settings.Realtime.MQTT.Enabled = true
	settings.Realtime.MQTT.Topic = testMQTTTopic

	eventTracker := NewEventTracker(testEventTrackerInterval)
	det := testDetection()

	firstSeen := time.Date(2024, 1, 10, 8, 30, 0, 0, time.UTC)
	lastSeen := time.Date(2024, 1, 14, 18, 45, 0, 0, time.UTC)
	source := &mockSpeciesTimeSource{first: &firstSeen, last: &lastSeen}

	detectionCtx := &DetectionContext{}
	detectionCtx.NoteID.Store(1)

	action := &MqttAction{
		Settings:          settings,
		Result:            det.Result,
		MqttClient:        mockClient,
		EventTracker:      eventTracker,
		DetectionCtx:      detectionCtx,
		SpeciesTimeSource: source,
	}

	err := action.Execute(t.Context(), nil)
	require.NoError(t, err)

	assert.Equal(t, 1, source.calls, "species time query should run exactly once")
	assert.True(t, source.gotDeadline,
		"query must run under the per-detection timeout (deadline-bounded context)")
	assert.Equal(t, det.Result.Species.ScientificName, source.gotName,
		"query must use the detection's scientific name")
	assert.Equal(t, det.Result.Timestamp, source.gotBefore,
		"bound must be the current detection timestamp (strict before)")

	var jsonMap map[string]any
	require.NoError(t, json.Unmarshal([]byte(mockClient.GetPublishedPayload()), &jsonMap))

	assert.Equal(t, firstSeen.Format(time.RFC3339), jsonMap["speciesFirstDetectedAt"])
	assert.Equal(t, lastSeen.Format(time.RFC3339), jsonMap["speciesLastDetectedAt"])
}

// TestMqttAction_Execute_SpeciesDetectionTimes_NullFallback verifies that when the
// species' detection times cannot be read (the query fails, the action context is
// already canceled, or no datastore is wired) the action still publishes once and
// the payload carries both time keys as explicit nulls.
func TestMqttAction_Execute_SpeciesDetectionTimes_NullFallback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// source is the species time source; nil means no datastore is wired.
		source *mockSpeciesTimeSource
		// cancelCtx cancels the action context before Execute. The query context
		// derives from it via the per-query timeout, so a source with honorCtx
		// sees it as context.Canceled.
		cancelCtx bool
	}{
		{name: "query error", source: &mockSpeciesTimeSource{err: fmt.Errorf("database unavailable")}},
		{name: "canceled context", source: &mockSpeciesTimeSource{honorCtx: true}, cancelCtx: true},
		{name: "no datastore wired"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mockClient := NewMockMQTTClient()
			settings := &conf.Settings{Debug: true}
			settings.Realtime.MQTT.Enabled = true
			settings.Realtime.MQTT.Topic = testMQTTTopic

			eventTracker := NewEventTracker(testEventTrackerInterval)
			det := testDetection()

			detectionCtx := &DetectionContext{}
			detectionCtx.NoteID.Store(1)

			action := &MqttAction{
				Settings:     settings,
				Result:       det.Result,
				MqttClient:   mockClient,
				EventTracker: eventTracker,
				DetectionCtx: detectionCtx,
			}
			// Assign only a real source: a nil *mockSpeciesTimeSource would make
			// the interface field non-nil.
			if tt.source != nil {
				action.SpeciesTimeSource = tt.source
			}

			ctx := t.Context()
			if tt.cancelCtx {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}

			err := action.Execute(ctx, nil)
			require.NoError(t, err, "a species time failure must not fail the action")
			if tt.source != nil {
				assert.Equal(t, 1, tt.source.calls, "species time query should run exactly once")
				assert.True(t, tt.source.gotDeadline,
					"query must still run under the per-detection timeout deadline")
			}
			assert.Equal(t, 1, mockClient.GetPublishCalls(), "payload must still be published")

			var jsonMap map[string]any
			require.NoError(t, json.Unmarshal([]byte(mockClient.GetPublishedPayload()), &jsonMap))

			_, present := jsonMap["speciesFirstDetectedAt"]
			assert.True(t, present, "speciesFirstDetectedAt key must always be present (no omitempty)")
			assert.Nil(t, jsonMap["speciesFirstDetectedAt"], "speciesFirstDetectedAt must be null")
			_, present = jsonMap["speciesLastDetectedAt"]
			assert.True(t, present, "speciesLastDetectedAt key must always be present (no omitempty)")
			assert.Nil(t, jsonMap["speciesLastDetectedAt"], "speciesLastDetectedAt must be null")
		})
	}
}

// TestMqttAction_Execute_RetryReusesEventTrackerDecision verifies that a queue
// retry of the same action reuses the first rate-limit decision: the retry
// publishes (the tracker would otherwise suppress it inside the interval) and
// does not re-stamp the tracker, while a different action for the same species
// inside the interval is still suppressed.
func TestMqttAction_Execute_RetryReusesEventTrackerDecision(t *testing.T) {
	t.Parallel()

	mockClient := NewMockMQTTClient()
	mockClient.FailNextPublishes(1, fmt.Errorf("publish timeout"))

	settings := &conf.Settings{}
	settings.Realtime.MQTT.Enabled = true
	settings.Realtime.MQTT.Topic = testMQTTTopic

	eventTracker := NewEventTracker(time.Hour)
	det := testDetection()

	newAction := func() *MqttAction {
		return &MqttAction{
			Settings:     settings,
			Result:       det.Result,
			MqttClient:   mockClient,
			EventTracker: eventTracker,
			DetectionCtx: &DetectionContext{},
		}
	}

	first := newAction()
	require.Error(t, first.Execute(t.Context(), nil), "first attempt fails")
	require.NoError(t, first.Execute(t.Context(), nil), "retry succeeds")
	assert.Len(t, mockClient.GetPublishedMessages(), 1, "the retry must publish")

	require.NoError(t, newAction().Execute(t.Context(), nil))
	assert.Len(t, mockClient.GetPublishedMessages(), 1,
		"a second detection of the species inside the interval stays rate limited")
}

// defaultActionOfType builds the default actions of a detection with p and
// returns the one of type T, failing the test when none was built.
func defaultActionOfType[T Action](t *testing.T, p *Processor, settings *conf.Settings) T {
	t.Helper()
	det := testDetection()
	return actionOfType[T](t, p, &det, settings)
}

// TestMqttAction_Execute_ResolvesSettingsOncePerAttempt verifies that one
// Execute reads one settings snapshot: the resolver is called once, so the shared
// publish and the per-source republish cannot mix values from two versions.
func TestMqttAction_Execute_ResolvesSettingsOncePerAttempt(t *testing.T) {
	t.Parallel()

	settings := &conf.Settings{}
	settings.Realtime.MQTT.Enabled = true
	settings.Realtime.MQTT.Topic = testMQTTTopic
	settings.Realtime.MQTT.HomeAssistant.Enabled = true

	client := NewMockMQTTClient()
	det := testDetection()
	var settingsCalls int
	action := &MqttAction{
		Result:       det.Result,
		EventTracker: NewEventTracker(testEventTrackerInterval),
		liveSettings: func() *conf.Settings {
			settingsCalls++
			return settings
		},
		liveClient: func() mqtt.Client { return client },
	}

	require.NoError(t, action.Execute(t.Context(), nil))
	assert.Equal(t, 1, settingsCalls, "one settings snapshot per attempt")
	assert.Equal(t, 2, client.GetPublishCalls(), "shared topic and per-source topic")
}

// TestMqttAction_Execute_NilResolverResultUsesCapturedSettings verifies that a
// resolver returning no snapshot falls back to the settings the action was built
// with instead of dereferencing nil.
func TestMqttAction_Execute_NilResolverResultUsesCapturedSettings(t *testing.T) {
	t.Parallel()

	settings := &conf.Settings{}
	settings.Realtime.MQTT.Enabled = true
	settings.Realtime.MQTT.Topic = testMQTTTopic

	client := NewMockMQTTClient()
	det := testDetection()
	action := &MqttAction{
		Settings:     settings,
		Result:       det.Result,
		EventTracker: NewEventTracker(testEventTrackerInterval),
		liveSettings: func() *conf.Settings { return nil },
		liveClient:   func() mqtt.Client { return client },
	}

	require.NoError(t, action.Execute(t.Context(), nil))
	assert.Equal(t, 1, client.GetPublishCalls(), "published with the captured settings")
}
