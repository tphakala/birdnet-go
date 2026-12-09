package mqtt

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/tphakala/birdnet-go/internal/conf"
)

// TestSourceTopicsEnabled verifies the gate that governs per-source topic
// publishing: both MQTT and HA discovery must be enabled, and a nil settings
// pointer is never enabled.
func TestSourceTopicsEnabled(t *testing.T) {
	t.Parallel()

	newSettings := func(mqttEnabled, haEnabled bool) *conf.Settings {
		s := &conf.Settings{}
		s.Realtime.MQTT.Enabled = mqttEnabled
		s.Realtime.MQTT.HomeAssistant.Enabled = haEnabled
		return s
	}

	tests := []struct {
		name     string
		settings *conf.Settings
		want     bool
	}{
		{name: "nil settings", settings: nil, want: false},
		{name: "both disabled", settings: newSettings(false, false), want: false},
		{name: "mqtt disabled, ha enabled", settings: newSettings(false, true), want: false},
		{name: "mqtt enabled, ha disabled", settings: newSettings(true, false), want: false},
		{name: "both enabled", settings: newSettings(true, true), want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, SourceTopicsEnabled(tt.settings))
		})
	}
}

// TestBaseTopicBuilders verifies that the builders of base-level topics join
// their segment to the base topic and trim trailing slashes from it.
func TestBaseTopicBuilders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		build func(string) string
		base  string
		want  string
	}{
		{name: "SoundLevelTopic plain base", build: SoundLevelTopic, base: "birdnet", want: "birdnet/soundlevel"},
		{name: "SoundLevelTopic repeated trailing slashes", build: SoundLevelTopic, base: "birdnet//", want: "birdnet/soundlevel"},
		{name: "StatusTopic plain base", build: StatusTopic, base: "birdnet", want: "birdnet/status"},
		{name: "StatusTopic repeated trailing slashes", build: StatusTopic, base: "birdnet//", want: "birdnet/status"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.build(tt.base))
		})
	}
}

func TestSourceDetectionTopic(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		baseTopic string
		sourceID  string
		want      string
	}{
		{name: "rtsp source", baseTopic: "birdnet", sourceID: "rtsp_65c31a0b", want: "birdnet/sources/rtsp_65c31a0b"},
		{name: "trailing slash on base", baseTopic: "birdnet/", sourceID: "rtsp_65c31a0b", want: "birdnet/sources/rtsp_65c31a0b"},
		{name: "nested base", baseTopic: "home/birdnet", sourceID: "audiocard_1", want: "home/birdnet/sources/audiocard_1"},
		// A raw ALSA device ID must not add topic levels.
		{name: "slash in source ID", baseTopic: "birdnet", sourceID: "hw:0/0", want: "birdnet/sources/hw_0_0"},
		// MQTT wildcards are illegal in a publish topic and must be removed.
		{name: "wildcards in source ID", baseTopic: "birdnet", sourceID: "mic+#1", want: "birdnet/sources/mic_1"},
		{name: "empty source ID", baseTopic: "birdnet", sourceID: "", want: "birdnet/sources/unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, SourceDetectionTopic(tt.baseTopic, tt.sourceID))
		})
	}
}

func TestSourceSoundLevelTopic(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "birdnet/sources/rtsp_65c31a0b/soundlevel",
		SourceSoundLevelTopic("birdnet/", "rtsp_65c31a0b"))
	assert.Equal(t, "birdnet/sources/hw_0_0/soundlevel",
		SourceSoundLevelTopic("birdnet", "hw:0,0"))
}

// TestSourceTopics_DistinctPerSource guards the core of GitHub #4349: two
// sources must never share a state topic, or one source's messages would reach
// the other source's Home Assistant sensors.
func TestSourceTopics_DistinctPerSource(t *testing.T) {
	t.Parallel()

	const base = "birdnet"
	a, b := "rtsp_aaaa1111", "rtsp_bbbb2222"

	assert.NotEqual(t, SourceDetectionTopic(base, a), SourceDetectionTopic(base, b))
	assert.NotEqual(t, SourceSoundLevelTopic(base, a), SourceSoundLevelTopic(base, b))
	assert.NotEqual(t, base, SourceDetectionTopic(base, a),
		"per-source topic must differ from the shared detection topic")
	assert.NotEqual(t, SoundLevelTopic(base), SourceSoundLevelTopic(base, a),
		"per-source sound level topic must differ from the shared one")
}

// TestSourceDetectionTopic_SanitizeCollision documents a known, accepted
// limitation: two distinct raw IDs that sanitize identically map to the same
// per-source topic. Registry source IDs are "<type>_<hex>" (see
// audiocore.SourceRegistry) and never collide, so this cannot happen for real
// sources; the test pins the behavior so a future change is a deliberate choice.
func TestSourceDetectionTopic_SanitizeCollision(t *testing.T) {
	t.Parallel()

	const base = "birdnet"
	// "hw:0,0" and "hw:0/0" both sanitize to "hw_0_0".
	assert.Equal(t,
		SourceDetectionTopic(base, "hw:0,0"),
		SourceDetectionTopic(base, "hw:0/0"),
		"distinct raw IDs that sanitize alike collide (known limitation; registry IDs never collide)")
}
