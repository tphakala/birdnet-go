package alerting

import (
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/notification"
)

type mockNotifCreator struct {
	calls []struct {
		target         string
		notifType      notification.Type
		title, message string
		eventProps     map[string]any
	}
	keyCalls []struct {
		target                   string
		notifType                notification.Type
		title, message, titleKey string
		titleParams              map[string]any
		messageKey               string
		messageParams            map[string]any
		eventProps               map[string]any
	}
	testCalls []struct {
		target         string
		notifType      notification.Type
		title, message string
		eventProps     map[string]any
	}
	testKeyCalls []struct {
		target                   string
		notifType                notification.Type
		title, message, titleKey string
		titleParams              map[string]any
		messageKey               string
		messageParams            map[string]any
		eventProps               map[string]any
	}
}

func (m *mockNotifCreator) CreateAndBroadcast(target string, notifType notification.Type, title, message string, eventProps map[string]any) error {
	m.calls = append(m.calls, struct {
		target         string
		notifType      notification.Type
		title, message string
		eventProps     map[string]any
	}{target, notifType, title, message, eventProps})
	return nil
}

func (m *mockNotifCreator) CreateAndBroadcastWithKeys(
	target string, notifType notification.Type, title, message, titleKey string, titleParams map[string]any,
	messageKey string, messageParams map[string]any, eventProps map[string]any,
) error {
	m.keyCalls = append(m.keyCalls, struct {
		target                   string
		notifType                notification.Type
		title, message, titleKey string
		titleParams              map[string]any
		messageKey               string
		messageParams            map[string]any
		eventProps               map[string]any
	}{target, notifType, title, message, titleKey, titleParams, messageKey, messageParams, eventProps})
	return nil
}

func (m *mockNotifCreator) CreateAndBroadcastTest(target string, notifType notification.Type, title, message string, eventProps map[string]any) error {
	m.testCalls = append(m.testCalls, struct {
		target         string
		notifType      notification.Type
		title, message string
		eventProps     map[string]any
	}{target, notifType, title, message, eventProps})
	return nil
}

func (m *mockNotifCreator) CreateAndBroadcastTestWithKeys(
	target string, notifType notification.Type, title, message, titleKey string, titleParams map[string]any,
	messageKey string, messageParams map[string]any, eventProps map[string]any,
) error {
	m.testKeyCalls = append(m.testKeyCalls, struct {
		target                   string
		notifType                notification.Type
		title, message, titleKey string
		titleParams              map[string]any
		messageKey               string
		messageParams            map[string]any
		eventProps               map[string]any
	}{target, notifType, title, message, titleKey, titleParams, messageKey, messageParams, eventProps})
	return nil
}

func dispatchTestLogger() logger.Logger {
	return logger.NewSlogLogger(io.Discard, logger.LogLevelError, nil)
}

func TestDispatcher_BellAction(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Stream Down",
		Actions: []entities.AlertAction{
			{Target: TargetBell, TemplateTitle: "Stream lost", TemplateMessage: "A stream disconnected"},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeStream,
		EventName:  EventStreamDisconnected,
		Timestamp:  time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	require.Len(t, mock.calls, 1)
	assert.Equal(t, TargetBell, mock.calls[0].target)
	assert.Equal(t, notification.TypeWarning, mock.calls[0].notifType, "stream disconnect should use TypeWarning")
	assert.Equal(t, "Stream lost", mock.calls[0].title)
	assert.Equal(t, "A stream disconnected", mock.calls[0].message)
	assert.Empty(t, mock.keyCalls, "custom template should use CreateAndBroadcast, not WithKeys")
}

func TestDispatcher_DefaultTemplate_UsesKeys(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:      1,
		Name:    "CPU High",
		NameKey: RuleKeyHighCPUName,
		Actions: []entities.AlertAction{
			{Target: TargetBell}, // empty templates → defaults with keys
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeSystem,
		MetricName: MetricCPUUsage,
		Timestamp:  time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	assert.Empty(t, mock.calls, "default template should use CreateAndBroadcastWithKeys")
	require.Len(t, mock.keyCalls, 1)
	assert.Equal(t, TargetBell, mock.keyCalls[0].target)
	assert.Equal(t, MsgAlertFiredTitle, mock.keyCalls[0].titleKey)
	assert.Equal(t, "CPU High", mock.keyCalls[0].titleParams["rule_name"])
	assert.Equal(t, RuleKeyHighCPUName, mock.keyCalls[0].titleParams["rule_name_key"])
	assert.Equal(t, "CPU High", mock.keyCalls[0].title)
	assert.Empty(t, mock.keyCalls[0].message, "default message should be empty, not duplicate the title")
}

func TestDispatcher_DefaultTemplate_EventKey(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:      1,
		Name:    "Species Alert",
		NameKey: RuleKeyNewSpeciesName,
		Actions: []entities.AlertAction{
			{Target: TargetBell},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeDetection,
		EventName:  EventDetectionNewSpecies,
		Timestamp:  time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	require.Len(t, mock.keyCalls, 1)
	assert.Equal(t, notification.TypeDetection, mock.keyCalls[0].notifType, "detection event should use TypeDetection")
	assert.Equal(t, MsgAlertFiredTitle, mock.keyCalls[0].titleKey)
	assert.Equal(t, "Species Alert", mock.keyCalls[0].titleParams["rule_name"])
	assert.Equal(t, RuleKeyNewSpeciesName, mock.keyCalls[0].titleParams["rule_name_key"])
	assert.Equal(t, "Species Alert", mock.keyCalls[0].title)
	assert.Empty(t, mock.keyCalls[0].message, "default message should be empty, not duplicate the title")
}

func TestDispatcher_DefaultTemplate_FallbackKey(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Generic",
		Actions: []entities.AlertAction{
			{Target: TargetBell},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeSystem,
		Timestamp:  time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	require.Len(t, mock.keyCalls, 1)
	assert.Equal(t, MsgAlertFiredTitle, mock.keyCalls[0].titleKey)
	assert.Equal(t, "Generic", mock.keyCalls[0].titleParams["rule_name"])
	assert.NotContains(t, mock.keyCalls[0].titleParams, "rule_name_key", "custom rule without NameKey should not have rule_name_key")
	assert.Empty(t, mock.keyCalls[0].message, "default message should be empty, not duplicate the title")
}

func TestDispatcher_MultipleActions(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Test",
		Actions: []entities.AlertAction{
			{Target: TargetBell, TemplateTitle: "Bell 1"},
			{Target: TargetBell, TemplateTitle: "Bell 2"},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeStream,
		EventName:  EventStreamDisconnected,
		Timestamp:  time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	assert.Len(t, mock.calls, 2)
}

func TestDispatcher_PushAction(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Pigeon Alert",
		Actions: []entities.AlertAction{
			{Target: TargetPush, TemplateTitle: "Pigeon detected", TemplateMessage: "A pigeon was seen"},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeDetection,
		EventName:  EventDetectionOccurred,
		Properties: map[string]any{
			PropertySpeciesName: "Rock Pigeon",
			PropertyConfidence:  0.85,
		},
		Timestamp: time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	require.Len(t, mock.calls, 1, "push target should create a notification")
	assert.Equal(t, TargetPush, mock.calls[0].target)
	assert.Equal(t, notification.TypeDetection, mock.calls[0].notifType)
	assert.Equal(t, "Pigeon detected", mock.calls[0].title)
	assert.Equal(t, "A pigeon was seen", mock.calls[0].message)
}

func TestDispatcher_PushAction_DefaultTemplate(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Pigeon Alert",
		Actions: []entities.AlertAction{
			{Target: TargetPush},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeDetection,
		EventName:  EventDetectionOccurred,
		Properties: map[string]any{
			PropertySpeciesName: "Rock Pigeon",
			PropertyConfidence:  0.85,
		},
		Timestamp: time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	assert.Empty(t, mock.calls, "push with default template should use keyed variant")
	require.Len(t, mock.keyCalls, 1)
	assert.Equal(t, TargetPush, mock.keyCalls[0].target)
	assert.Equal(t, notification.TypeDetection, mock.keyCalls[0].notifType)
	assert.Equal(t, MsgAlertDetectionOccurred, mock.keyCalls[0].messageKey)
}

func TestDispatcher_BellAndPush_DefaultTemplates_Deduplicated(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Full Alert",
		Actions: []entities.AlertAction{
			{Target: TargetBell},
			{Target: TargetPush},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeDetection,
		EventName:  EventDetectionOccurred,
		Properties: map[string]any{
			PropertySpeciesName: "Rock Pigeon",
			PropertyConfidence:  0.85,
		},
		Timestamp: time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	assert.Empty(t, mock.calls, "deduplicated actions should not produce non-keyed calls")
	require.Len(t, mock.keyCalls, 2, "bell+push with default templates should dispatch once per target")
	assert.Equal(t, TargetBell, mock.keyCalls[0].target)
	assert.Equal(t, TargetPush, mock.keyCalls[1].target)
}

func TestDispatcher_BellCustom_PushDefault(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Mixed Templates",
		Actions: []entities.AlertAction{
			{Target: TargetBell, TemplateTitle: "Custom bell title"},
			{Target: TargetPush},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeDetection,
		EventName:  EventDetectionOccurred,
		Properties: map[string]any{
			PropertySpeciesName: "Rock Pigeon",
			PropertyConfidence:  0.85,
		},
		Timestamp: time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	require.Len(t, mock.calls, 1, "bell with custom template should dispatch")
	assert.Equal(t, TargetBell, mock.calls[0].target)
	require.Len(t, mock.keyCalls, 1, "push with default template should also dispatch")
	assert.Equal(t, TargetPush, mock.keyCalls[0].target)
}

func TestDispatcher_BellDefault_PushCustom(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Mixed Templates",
		Actions: []entities.AlertAction{
			{Target: TargetBell},
			{Target: TargetPush, TemplateTitle: "Push: {{species_name}}"},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeDetection,
		EventName:  EventDetectionOccurred,
		Properties: map[string]any{
			PropertySpeciesName: "Rock Pigeon",
			PropertyConfidence:  0.85,
		},
		Timestamp: time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	require.Len(t, mock.keyCalls, 1, "bell with default template should dispatch")
	assert.Equal(t, TargetBell, mock.keyCalls[0].target)
	require.Len(t, mock.calls, 1, "push with custom template should also dispatch")
	assert.Equal(t, TargetPush, mock.calls[0].target)
}

func TestDispatcher_BellAndPush_DifferentTemplates(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Full Alert",
		Actions: []entities.AlertAction{
			{Target: TargetBell, TemplateTitle: "Bell: new bird"},
			{Target: TargetPush, TemplateTitle: "Push: {{species_name}}"},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeDetection,
		EventName:  EventDetectionOccurred,
		Properties: map[string]any{
			PropertySpeciesName: "Rock Pigeon",
			PropertyConfidence:  0.85,
		},
		Timestamp: time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	assert.Len(t, mock.calls, 2, "bell+push with different custom templates should create two notifications")
}

func TestDispatcher_UnknownTargetSkipped(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Test",
		Actions: []entities.AlertAction{
			{Target: "nonexistent"},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeStream,
		EventName:  EventStreamDisconnected,
		Timestamp:  time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	assert.Empty(t, mock.calls, "unknown target should not produce a notification")
	assert.Empty(t, mock.keyCalls, "unknown target should not produce a keyed notification")
}

func TestDispatcher_NilNotifCreator(t *testing.T) {
	dispatcher := NewActionDispatcher(nil, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Test",
		Actions: []entities.AlertAction{
			{Target: TargetBell},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeStream,
		EventName:  EventStreamDisconnected,
		Timestamp:  time.Now(),
	}

	// Should not panic
	dispatcher.Dispatch(rule, event)
}

func TestRenderTemplate_WithVariables(t *testing.T) {
	rule := &entities.AlertRule{Name: "My Rule"}
	event := &AlertEvent{EventName: "stream.disconnected"}

	result := renderTemplate("Rule {{rule_name}} fired on {{event_name}}", rule, event)
	assert.Equal(t, "Rule My Rule fired on stream.disconnected", result)
}

func TestRenderTemplate_WithProperties(t *testing.T) {
	rule := &entities.AlertRule{Name: "Stream Alert"}
	event := &AlertEvent{
		EventName: "stream.disconnected",
		Properties: map[string]any{
			"stream_name": "backyard",
			"stream_url":  "rtsp://cam.local/feed",
		},
	}

	result := renderTemplate(
		"{{rule_name}}: {{stream_name}} ({{stream_url}}) - {{event_name}}",
		rule, event,
	)
	assert.Equal(t, "Stream Alert: backyard (rtsp://cam.local/feed) - stream.disconnected", result)
}

func TestDispatcher_DefaultTemplate_MetricMessage(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:      1,
		Name:    "High CPU usage",
		NameKey: RuleKeyHighCPUName,
		Conditions: []entities.AlertCondition{
			{Property: PropertyValue, Operator: OperatorGreaterThan, Value: "90", DurationSec: 300},
		},
		Actions: []entities.AlertAction{
			{Target: TargetBell},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeSystem,
		MetricName: MetricCPUUsage,
		Properties: map[string]any{PropertyValue: 95.3},
		Timestamp:  time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	require.Len(t, mock.keyCalls, 1)
	call := mock.keyCalls[0]
	// Title unchanged
	assert.Equal(t, MsgAlertFiredTitle, call.titleKey)
	// Message should now have key and params
	assert.Equal(t, MsgAlertMetricExceeded, call.messageKey)
	assert.Equal(t, "95.3", call.messageParams["value"])
	assert.Equal(t, "90", call.messageParams["threshold"])
	// English fallback message should be populated
	assert.Contains(t, call.message, "95.3")
	assert.Contains(t, call.message, "90")
}

func TestDispatcher_DefaultTemplate_DetectionMessage(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:      1,
		Name:    "New species detected",
		NameKey: RuleKeyNewSpeciesName,
		Actions: []entities.AlertAction{
			{Target: TargetBell},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeDetection,
		EventName:  EventDetectionNewSpecies,
		Properties: map[string]any{
			PropertySpeciesName:    "Eurasian Blue Tit",
			PropertyScientificName: "Cyanistes caeruleus",
			PropertyConfidence:     0.923,
		},
		Timestamp: time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	require.Len(t, mock.keyCalls, 1)
	call := mock.keyCalls[0]
	assert.Equal(t, notification.TypeDetection, call.notifType, "detection event should use TypeDetection")
	assert.Equal(t, MsgAlertDetectionOccurred, call.messageKey)
	assert.Equal(t, "Eurasian Blue Tit", call.messageParams["species_name"])
	assert.Equal(t, "92", call.messageParams["confidence"])
	assert.Contains(t, call.message, "Eurasian Blue Tit")
	assert.Contains(t, call.message, "92")
}

// TestDispatcher_DefaultTemplate_ErrorMessage covers how an error event picks
// its message key. An event that names the failing stream or device renders
// through the MsgAlertErrorWithSource wrapper, carrying any classified
// explanation as the nested error_key param the frontend resolves into the
// {error} placeholder. An event that cannot name a source keeps the bare
// classified key, or the generic one, so the message never renders with an
// empty "{source_name}: " prefix.
func TestDispatcher_DefaultTemplate_ErrorMessage(t *testing.T) {
	tests := []struct {
		name             string
		ruleName         string
		ruleNameKey      string
		objectType       string
		eventName        string
		properties       map[string]any
		wantMessageKey   string
		wantParams       map[string]any
		wantParamsAbsent []string
		wantInMessage    []string
		wantNotInMessage []string
	}{
		{
			name:        "classified error with source",
			ruleName:    "Audio stream error",
			ruleNameKey: RuleKeyStreamErrorName,
			objectType:  ObjectTypeStream,
			eventName:   EventStreamError,
			properties: map[string]any{
				PropertyStreamName: "backyard-cam",
				PropertyError:      "connection timeout",
			},
			// "connection timeout" classifies as "timeout", carried as the nested
			// error_key rather than as the message key itself.
			wantMessageKey: MsgAlertErrorWithSource,
			wantParams: map[string]any{
				"error_key":   MsgAlertErrorPrefix + ".timeout",
				"source_name": "backyard-cam",
				"error":       "connection timeout",
			},
			wantInMessage: []string{"backyard-cam"},
			// Fallback uses the friendly message, not the raw error.
			wantNotInMessage: []string{"connection timeout"},
		},
		{
			name:        "classified error without source",
			ruleName:    "BirdWeather upload failed",
			ruleNameKey: RuleKeyBirdWeatherName,
			objectType:  ObjectTypeIntegration,
			eventName:   EventBirdWeatherFailed,
			properties: map[string]any{
				PropertyError: "connection timeout",
			},
			wantMessageKey:   MsgAlertErrorPrefix + ".timeout",
			wantParams:       map[string]any{"source_name": ""},
			wantParamsAbsent: []string{"error_key"},
		},
		{
			// The raw FFmpeg read errors from #3953 fall into this case.
			name:        "unclassified error with source",
			ruleName:    "Audio stream error",
			ruleNameKey: RuleKeyStreamErrorName,
			objectType:  ObjectTypeStream,
			eventName:   EventStreamError,
			properties: map[string]any{
				PropertyStreamName: "Backyard feeder",
				PropertyError:      "error reading from FFmpeg: stream ended without producing data",
			},
			wantMessageKey:   MsgAlertErrorWithSource,
			wantParams:       map[string]any{"source_name": "Backyard feeder"},
			wantParamsAbsent: []string{"error_key"},
			wantInMessage:    []string{"Backyard feeder", "stream ended without producing data"},
		},
		{
			// A source with no error text must not render the wrapper, which
			// would leave the dangling colon of "Backyard feeder: ".
			name:        "source without error text",
			ruleName:    "Audio stream error",
			ruleNameKey: RuleKeyStreamErrorName,
			objectType:  ObjectTypeStream,
			eventName:   EventStreamError,
			properties: map[string]any{
				PropertyStreamName: "Backyard feeder",
				PropertyError:      "",
			},
			wantMessageKey:   MsgAlertErrorOccurred,
			wantParams:       map[string]any{"source_name": "Backyard feeder", "error": ""},
			wantParamsAbsent: []string{"error_key"},
			wantInMessage:    []string{"Backyard feeder"},
			wantNotInMessage: []string{"Backyard feeder: "},
		},
		{
			name:        "unclassified error without source",
			ruleName:    "BirdWeather upload failed",
			ruleNameKey: RuleKeyBirdWeatherName,
			objectType:  ObjectTypeIntegration,
			eventName:   EventBirdWeatherFailed,
			properties: map[string]any{
				PropertyError: "species not in taxonomy",
			},
			wantMessageKey: MsgAlertErrorOccurred,
			wantParams:     map[string]any{"error": "species not in taxonomy"},
			wantInMessage:  []string{"species not in taxonomy"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := &mockNotifCreator{}
			dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

			rule := &entities.AlertRule{
				ID:      1,
				Name:    tt.ruleName,
				NameKey: tt.ruleNameKey,
				Actions: []entities.AlertAction{
					{Target: TargetBell},
				},
			}
			event := &AlertEvent{
				ObjectType: tt.objectType,
				EventName:  tt.eventName,
				Properties: tt.properties,
				Timestamp:  time.Now(),
			}

			dispatcher.Dispatch(rule, event)

			require.Len(t, mock.keyCalls, 1)
			call := mock.keyCalls[0]
			assert.Equal(t, tt.wantMessageKey, call.messageKey)
			for param, want := range tt.wantParams {
				assert.Equal(t, want, call.messageParams[param], "message param %q", param)
			}
			for _, param := range tt.wantParamsAbsent {
				assert.NotContains(t, call.messageParams, param,
					"message param %q must not be set", param)
			}
			for _, want := range tt.wantInMessage {
				assert.Contains(t, call.message, want)
			}
			for _, notWant := range tt.wantNotInMessage {
				assert.NotContains(t, call.message, notWant)
			}
		})
	}
}

func TestDispatcher_DefaultTemplate_DisconnectMessage(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:      1,
		Name:    "Audio stream disconnected",
		NameKey: RuleKeyStreamDiscName,
		Actions: []entities.AlertAction{
			{Target: TargetBell},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeStream,
		EventName:  EventStreamDisconnected,
		Properties: map[string]any{
			PropertyStreamName: "front-yard",
		},
		Timestamp: time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	require.Len(t, mock.keyCalls, 1)
	call := mock.keyCalls[0]
	assert.Equal(t, MsgAlertDisconnected, call.messageKey)
	assert.Equal(t, "front-yard", call.messageParams["source_name"])
	assert.Contains(t, call.message, "front-yard")
}

func TestDispatcher_DefaultTemplate_NoProperties_GracefulFallback(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "High CPU usage",
		Conditions: []entities.AlertCondition{
			{Property: PropertyValue, Operator: OperatorGreaterThan, Value: "90"},
		},
		Actions: []entities.AlertAction{
			{Target: TargetBell},
		},
	}
	// Event with no properties (e.g., TestFireRule path)
	event := &AlertEvent{
		ObjectType: ObjectTypeSystem,
		MetricName: MetricCPUUsage,
		Properties: map[string]any{"test": true},
		Timestamp:  time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	require.Len(t, mock.keyCalls, 1)
	call := mock.keyCalls[0]
	// Should still work, just without a message (no value property)
	assert.Empty(t, call.messageKey, "should not set message key when required properties are missing")
	assert.Empty(t, call.message)
}

func TestDispatchTest_CustomTemplate_UsesTestMethod(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Stream Down",
		Actions: []entities.AlertAction{
			{Target: TargetBell, TemplateTitle: "Stream lost", TemplateMessage: "A stream disconnected"},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeStream,
		EventName:  EventStreamDisconnected,
		Timestamp:  time.Now(),
	}

	dispatcher.DispatchTest(rule, event)

	// DispatchTest should use the test methods, not the normal ones
	assert.Empty(t, mock.calls, "DispatchTest should not use CreateAndBroadcast")
	assert.Empty(t, mock.keyCalls, "DispatchTest should not use CreateAndBroadcastWithKeys")
	require.Len(t, mock.testCalls, 1)
	assert.Equal(t, TargetBell, mock.testCalls[0].target)
	assert.Equal(t, notification.TypeWarning, mock.testCalls[0].notifType, "stream disconnect test should use TypeWarning")
	assert.Equal(t, "Stream lost", mock.testCalls[0].title)
	assert.Equal(t, "A stream disconnected", mock.testCalls[0].message)
}

func TestMetricMessage_UsesThresholdStep(t *testing.T) {
	rule := &entities.AlertRule{
		Conditions: []entities.AlertCondition{
			{Property: PropertyValue, Operator: OperatorGreaterThan, Value: "85", SortOrder: 0},
		},
	}
	event := &AlertEvent{
		MetricName: MetricDiskUsage,
		Properties: map[string]any{
			PropertyValue:         float64(91.2),
			PropertyThresholdStep: float64(90),
		},
	}

	key, params, fallback := metricMessage(rule, event)
	assert.Equal(t, MsgAlertMetricExceeded, key)
	assert.Equal(t, "90", params["threshold"])
	assert.Equal(t, "91.2", params["value"])
	assert.Equal(t, "Current value: 91.2% (threshold: 90%)", fallback)
}

func TestMetricMessage_NoThresholdStep_UsesCondition(t *testing.T) {
	rule := &entities.AlertRule{
		Conditions: []entities.AlertCondition{
			{Property: PropertyValue, Operator: OperatorGreaterThan, Value: "85", SortOrder: 0},
		},
	}
	event := &AlertEvent{
		MetricName: MetricDiskUsage,
		Properties: map[string]any{
			PropertyValue: float64(87),
		},
	}

	key, params, fallback := metricMessage(rule, event)
	assert.Equal(t, MsgAlertMetricExceeded, key)
	assert.Equal(t, "85", params["threshold"])
	assert.Equal(t, "Current value: 87% (threshold: 85%)", fallback)
}

func TestDispatcher_DetectionEvent_PassesEventProps(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:   1,
		Name: "Bird Alert",
		Actions: []entities.AlertAction{
			{Target: TargetBell, TemplateTitle: "New bird!", TemplateMessage: "{{species_name}} detected"},
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeDetection,
		EventName:  EventDetectionNewSpecies,
		Properties: map[string]any{
			PropertySpeciesName:        "Eurasian Blue Tit",
			PropertyScientificName:     "Cyanistes caeruleus",
			PropertyConfidence:         0.95,
			PropertyLocation:           "backyard",
			PropertyEventTimestamp:     time.Date(2026, 3, 21, 10, 30, 0, 0, time.UTC),
			PropertyDaysSinceFirstSeen: 0,
			PropertyIsNewSpecies:       true,
			PropertyEventMetadata: map[string]any{
				"note_id":   uint(42),
				"latitude":  60.1699,
				"longitude": 24.9384,
				"image_url": "https://example.com/bird.jpg",
			},
		},
		Timestamp: time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	require.Len(t, mock.calls, 1)
	call := mock.calls[0]
	assert.Equal(t, notification.TypeDetection, call.notifType)
	// Verify event properties are passed through
	assert.Equal(t, "Eurasian Blue Tit", call.eventProps[PropertySpeciesName])
	assert.InDelta(t, 0.95, call.eventProps[PropertyConfidence], 1e-9)
	assert.Equal(t, "backyard", call.eventProps[PropertyLocation])
	// Verify raw metadata is included
	rawMeta, ok := call.eventProps[PropertyEventMetadata].(map[string]any)
	require.True(t, ok, "event_metadata should be present in event props")
	assert.Equal(t, uint(42), rawMeta["note_id"])
	assert.Equal(t, "https://example.com/bird.jpg", rawMeta["image_url"])
}

func TestDispatcher_DefaultTemplate_PassesEventProps(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:      1,
		Name:    "Species Alert",
		NameKey: RuleKeyNewSpeciesName,
		Actions: []entities.AlertAction{
			{Target: TargetBell}, // no custom template
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeDetection,
		EventName:  EventDetectionNewSpecies,
		Properties: map[string]any{
			PropertySpeciesName:    "Eurasian Blue Tit",
			PropertyScientificName: "Cyanistes caeruleus",
			PropertyConfidence:     0.92,
		},
		Timestamp: time.Now(),
	}

	dispatcher.Dispatch(rule, event)

	require.Len(t, mock.keyCalls, 1)
	call := mock.keyCalls[0]
	// Verify event properties are passed through for default template path too
	assert.Equal(t, "Eurasian Blue Tit", call.eventProps[PropertySpeciesName])
	assert.InDelta(t, 0.92, call.eventProps[PropertyConfidence], 1e-9)
}

func TestDispatchTest_DefaultTemplate_UsesTestKeysMethod(t *testing.T) {
	mock := &mockNotifCreator{}
	dispatcher := NewActionDispatcher(mock, dispatchTestLogger(), nil)

	rule := &entities.AlertRule{
		ID:      1,
		Name:    "New species detected",
		NameKey: RuleKeyNewSpeciesName,
		Actions: []entities.AlertAction{
			{Target: TargetBell}, // empty templates → defaults with keys
		},
	}
	event := &AlertEvent{
		ObjectType: ObjectTypeDetection,
		EventName:  EventDetectionNewSpecies,
		Properties: map[string]any{
			PropertySpeciesName: "Eurasian Blue Tit",
			PropertyConfidence:  0.923,
		},
		Timestamp: time.Now(),
	}

	dispatcher.DispatchTest(rule, event)

	// DispatchTest should use the test key methods, not the normal ones
	assert.Empty(t, mock.calls, "DispatchTest should not use CreateAndBroadcast")
	assert.Empty(t, mock.keyCalls, "DispatchTest should not use CreateAndBroadcastWithKeys")
	require.Len(t, mock.testKeyCalls, 1)
	call := mock.testKeyCalls[0]
	assert.Equal(t, TargetBell, call.target)
	assert.Equal(t, notification.TypeDetection, call.notifType, "detection test event should use TypeDetection")
	assert.Equal(t, MsgAlertFiredTitle, call.titleKey)
	assert.Equal(t, "New species detected", call.titleParams["rule_name"])
	assert.Equal(t, MsgAlertDetectionOccurred, call.messageKey)
}
