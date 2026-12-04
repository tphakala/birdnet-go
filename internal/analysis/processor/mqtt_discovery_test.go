package processor

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/audiocore"
	"github.com/tphakala/birdnet-go/internal/conf"
)

func TestGetAudioSourcesForDiscovery_NilRegistry(t *testing.T) {
	t.Parallel()
	p := &Processor{}
	sources := p.getAudioSourcesForDiscovery()
	assert.Empty(t, sources, "nil registry should return empty slice, not default fallback")
}

func TestGetAudioSourcesForDiscovery_EmptyRegistry(t *testing.T) {
	t.Parallel()
	reg := audiocore.NewSourceRegistry(audiocore.GetLogger())
	p := &Processor{}
	p.registry = reg
	sources := p.getAudioSourcesForDiscovery()
	assert.Empty(t, sources, "empty registry should return empty slice, not default fallback")
}

func TestGetAudioSourcesForDiscovery_WithSources(t *testing.T) {
	t.Parallel()
	reg := audiocore.NewSourceRegistry(audiocore.GetLogger())
	_, err := reg.Register(&audiocore.SourceConfig{
		Type:             audiocore.SourceTypeRTSP,
		ConnectionString: "rtsp://192.168.1.10/stream",
		DisplayName:      "Backyard",
		SampleRate:       48000,
		BitDepth:         16,
		Channels:         1,
	})
	require.NoError(t, err)

	p := &Processor{}
	p.registry = reg
	sources := p.getAudioSourcesForDiscovery()
	assert.Len(t, sources, 1)
	assert.Equal(t, "Backyard", sources[0].DisplayName)
	assert.Contains(t, sources[0].ID, "rtsp_")
}

func TestGetAudioSourcesForDiscovery_NeverReturnsDefault(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		registry *audiocore.SourceRegistry
	}{
		{"nil registry", nil},
		{"empty registry", audiocore.NewSourceRegistry(audiocore.GetLogger())},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := &Processor{}
			p.registry = tt.registry
			sources := p.getAudioSourcesForDiscovery()
			for _, src := range sources {
				assert.NotEqual(t, "default", src.ID, "must not return hardcoded 'default' source")
			}
		})
	}
}

func TestPublishDiscoveryIfReady_NilSettings(t *testing.T) {
	t.Parallel()
	p := &Processor{}
	p.publishDiscoveryIfReady()
}

func TestPublishDiscoveryIfReady_MQTTDisabled(t *testing.T) {
	t.Parallel()
	settings := &conf.Settings{}
	settings.Realtime.MQTT.Enabled = false
	p := &Processor{Settings: settings}
	p.publishDiscoveryIfReady()
}

func TestScheduleDiscoveryPublish_Debounce(t *testing.T) {
	t.Parallel()
	p := &Processor{}
	p.scheduleDiscoveryPublish()
	p.scheduleDiscoveryPublish()
	// Stop timer to prevent background goroutine from running
	p.discoveryDebounceMu.Lock()
	if p.discoveryDebounce != nil {
		p.discoveryDebounce.Stop()
	}
	p.discoveryDebounceMu.Unlock()
}

// TestScheduleDiscoveryPublish_ResetsTimer pins the debounce: a second
// schedule call moves the publish out to a full debounce period after that
// call, and the first call's timer never publishes. The fake clock lets the test
// stand past the time the first timer was due and count what reached the broker.
// A schedule that keeps the first timer, or replaces it without stopping it,
// publishes at that time and fails.
//
// It publishes through the live settings snapshot, so it must not run in
// parallel.
func TestScheduleDiscoveryPublish_ResetsTimer(t *testing.T) {
	live := newLifecycleSettings(true)
	useLiveSettings(t, live)

	// The bubble keeps every sleep on the fake clock; no t.Parallel inside it.
	synctest.Test(t, func(t *testing.T) {
		p := newLifecycleProcessor(t, "Backyard")
		client := NewMockMQTTClient()
		p.SetMQTTClient(client)

		p.scheduleDiscoveryPublish()

		// Part way through the debounce period, a second source event arrives.
		time.Sleep(discoveryDebounceDuration / 2)
		p.scheduleDiscoveryPublish()

		// Now 1.25 periods after the first call: past the time its timer was due (1
		// period) and before the time the second call's is (1.5 periods).
		time.Sleep(discoveryDebounceDuration * 3 / 4)
		synctest.Wait()
		assert.Zero(t, client.GetPublishCalls(),
			"the second schedule call must push the publish out, not leave the first timer to fire")

		// The second timer was due at 1.5 periods after the first call.
		time.Sleep(discoveryDebounceDuration / 2)
		synctest.Wait()
		assert.Positive(t, client.GetPublishCalls(), "the reset timer must publish discovery when it fires")
	})
}
