package processor

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
)

// TestMqttAction_Execute_Occurrence verifies that Result.Occurrence reaches the
// published payload as "occurrence" when it is non-zero and is left out of the
// payload when it is zero.
func TestMqttAction_Execute_Occurrence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		occurrence  float64
		wantPresent bool
	}{
		{name: "non-zero occurrence is published", occurrence: 0.75, wantPresent: true},
		{name: "zero occurrence is omitted", occurrence: 0, wantPresent: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mockClient := NewMockMQTTClient()
			settings := &conf.Settings{}
			settings.Realtime.MQTT.Enabled = true
			settings.Realtime.MQTT.Topic = testMQTTTopic

			det := testDetection()
			det.Result.Occurrence = tt.occurrence

			action := &MqttAction{
				Settings:     settings,
				Result:       det.Result,
				MqttClient:   mockClient,
				EventTracker: NewEventTracker(testEventTrackerInterval),
			}

			require.NoError(t, action.Execute(t.Context(), nil))

			var jsonMap map[string]any
			require.NoError(t, json.Unmarshal([]byte(mockClient.GetPublishedPayload()), &jsonMap),
				"Failed to parse published JSON")

			if !tt.wantPresent {
				assert.NotContains(t, jsonMap, "occurrence", "occurrence must be omitted when zero")
				return
			}
			occurrence, ok := jsonMap["occurrence"].(float64)
			require.True(t, ok, "occurrence must be present as a number")
			assert.InDelta(t, tt.occurrence, occurrence, 0.001, "occurrence value should match")
		})
	}
}
