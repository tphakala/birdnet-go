package processor

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/analysis/species"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/datastore/mocks"
	"github.com/tphakala/birdnet-go/internal/events"
)

// Test constants for better readability and maintainability
const (
	testWindowDays       = 14
	testSyncIntervalMins = 60
	testConsumerName     = "test-detection-consumer"
	testSuppressionHours = 168
)

// testDetectionConsumer is a test helper that captures detection events for testing.
// It implements the detection event consumer interface and provides thread-safe
// access to received events for verification in concurrent test scenarios.
type testDetectionConsumer struct {
	mu             sync.Mutex
	receivedEvents []events.DetectionEvent
}

func (c *testDetectionConsumer) Name() string {
	return testConsumerName
}

func (c *testDetectionConsumer) ProcessEvent(event events.ErrorEvent) error {
	return nil
}

func (c *testDetectionConsumer) ProcessBatch(errorEvents []events.ErrorEvent) error {
	return nil
}

func (c *testDetectionConsumer) SupportsBatching() bool {
	return false
}

func (c *testDetectionConsumer) ProcessDetectionEvent(event events.DetectionEvent) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.receivedEvents = append(c.receivedEvents, event)
	return nil
}

// GetReceivedEvents returns a copy of the received events slice for safe concurrent access
func (c *testDetectionConsumer) GetReceivedEvents() []events.DetectionEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Return a copy to prevent race conditions
	eventsCopy := make([]events.DetectionEvent, len(c.receivedEvents))
	copy(eventsCopy, c.receivedEvents)
	return eventsCopy
}

func setupEventBusWithConsumer(t *testing.T) *testDetectionConsumer {
	t.Helper()
	events.ResetForTesting()
	t.Cleanup(events.ResetForTesting)
	eb, err := events.Initialize(&events.Config{BufferSize: 100, Workers: 1, Enabled: true})
	require.NoError(t, err)
	c := &testDetectionConsumer{}
	require.NoError(t, eb.RegisterConsumer(c))
	return c
}

// TestPublishDetectionEvent_OrdinaryDetection verifies that non-new-species
// detections reach the event bus with isNewSpecies=false and that the event
// carries the detection's species, confidence, display location and days
// since first seen.
func TestPublishDetectionEvent_OrdinaryDetection(t *testing.T) {
	const (
		daysSinceFirstSeen = 30
		confidenceDelta    = 0.001
	)

	consumer := setupEventBusWithConsumer(t)

	det := testDetection()
	// A display name that differs from the source ID shows which one the event uses.
	det.Result.AudioSource.DisplayName = "Garden microphone"
	action := &DatabaseAction{
		Settings:      &conf.Settings{Debug: true},
		Result:        det.Result,
		CorrelationID: "test-ordinary-det",
	}

	action.publishDetectionEvent(t.Context(), false, daysSinceFirstSeen, species.NoveltyStatus{})

	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		received := consumer.GetReceivedEvents()
		assert.Len(collect, received, 1)
	}, 2*time.Second, 50*time.Millisecond)

	received := consumer.GetReceivedEvents()
	assert.Equal(t, det.Result.Species.CommonName, received[0].GetSpeciesName())
	assert.Equal(t, det.Result.Species.ScientificName, received[0].GetScientificName())
	assert.InDelta(t, det.Result.Confidence, received[0].GetConfidence(), confidenceDelta)
	assert.Equal(t, "Garden microphone", received[0].GetLocation())
	assert.Equal(t, daysSinceFirstSeen, received[0].GetDaysSinceFirstSeen())
	assert.False(t, received[0].IsNewSpecies())
	metadata := received[0].GetMetadata()
	assert.NotContains(t, metadata, events.DetectionMetadataDaysSinceLastSeen)
	assert.NotContains(t, metadata, events.DetectionMetadataNoveltyEpisodeDays)
}

func TestPublishDetectionEvent_InactiveNoveltyOmitsEpisodeSentinel(t *testing.T) {
	const inactiveNoveltyEpisodeDays = -1

	consumer := setupEventBusWithConsumer(t)

	det := testDetection()
	action := &DatabaseAction{
		Settings:      &conf.Settings{Debug: true},
		Result:        det.Result,
		CorrelationID: "test-inactive-novelty",
	}

	action.publishDetectionEvent(t.Context(), false, 30, species.NoveltyStatus{
		DaysSinceLastSeen:    0,
		NoveltyEpisodeDays:   inactiveNoveltyEpisodeDays,
		NoveltyEpisodeActive: false,
	})

	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		received := consumer.GetReceivedEvents()
		assert.Len(collect, received, 1)
	}, 2*time.Second, 50*time.Millisecond)

	metadata := consumer.GetReceivedEvents()[0].GetMetadata()
	assert.NotContains(t, metadata, events.DetectionMetadataDaysSinceLastSeen)
	assert.NotContains(t, metadata, events.DetectionMetadataNoveltyEpisodeDays)
	assert.NotContains(t, metadata, events.DetectionMetadataNoveltyEpisodeStart)
}

func TestPublishDetectionEvent_ActiveNoveltyIncludesSameDayLastSeen(t *testing.T) {
	consumer := setupEventBusWithConsumer(t)

	det := testDetection()
	action := &DatabaseAction{
		Settings:      &conf.Settings{Debug: true},
		Result:        det.Result,
		CorrelationID: "test-active-novelty-same-day",
	}

	episodeStart := time.Date(2026, 5, 23, 8, 0, 0, 0, time.UTC)
	action.publishDetectionEvent(t.Context(), false, 30, species.NoveltyStatus{
		DaysSinceLastSeen:    0,
		NoveltyEpisodeDays:   12,
		NoveltyEpisodeStart:  episodeStart,
		NoveltyEpisodeActive: true,
	})

	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		received := consumer.GetReceivedEvents()
		assert.Len(collect, received, 1)
	}, 2*time.Second, 50*time.Millisecond)

	metadata := consumer.GetReceivedEvents()[0].GetMetadata()
	assert.Equal(t, 0, metadata[events.DetectionMetadataDaysSinceLastSeen])
	assert.Equal(t, 12, metadata[events.DetectionMetadataNoveltyEpisodeDays])
	assert.Equal(t, episodeStart.Format(time.RFC3339), metadata[events.DetectionMetadataNoveltyEpisodeStart])
}

// TestPublishDetectionEvent_NewSpecies verifies that new-species detections
// still go through suppression and reach the event bus with isNewSpecies=true.
func TestPublishDetectionEvent_NewSpecies(t *testing.T) {
	consumer := setupEventBusWithConsumer(t)

	det := testDetection()
	action := &DatabaseAction{
		Settings:      &conf.Settings{Debug: true},
		Result:        det.Result,
		CorrelationID: "test-new-species-det",
	}

	action.publishDetectionEvent(t.Context(), true, 0, species.NoveltyStatus{})

	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		received := consumer.GetReceivedEvents()
		assert.Len(collect, received, 1)
	}, 2*time.Second, 50*time.Millisecond)

	received := consumer.GetReceivedEvents()
	assert.Equal(t, det.Result.Species.CommonName, received[0].GetSpeciesName())
	assert.True(t, received[0].IsNewSpecies())
}

// TestPublishDetectionEvent_SuppressedNewSpecies verifies that a suppressed
// new species detection still reaches the event bus as an ordinary detection
// (isNewSpecies=false) so detection.occurred alert rules still fire.
func TestPublishDetectionEvent_SuppressedNewSpecies(t *testing.T) {
	consumer := setupEventBusWithConsumer(t)

	mockDS := mocks.NewMockInterface(t)
	mockDS.EXPECT().
		GetActiveNotificationHistory(mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).
		Maybe()
	mockDS.EXPECT().
		SaveNotificationHistory(mock.Anything, mock.AnythingOfType("*datastore.NotificationHistory")).
		Return(nil).
		Maybe()

	tracker := species.NewTrackerFromSettings(mockDS, &conf.SpeciesTrackingSettings{
		Enabled:                      true,
		NewSpeciesWindowDays:         testWindowDays,
		SyncIntervalMinutes:          testSyncIntervalMins,
		NotificationSuppressionHours: testSuppressionHours,
	})

	det := testDetection()
	// Record a notification first so next call is suppressed
	tracker.RecordNotificationSent(det.Result.Species.ScientificName, det.Result.BeginTime)

	action := &DatabaseAction{
		Settings:          &conf.Settings{Debug: true},
		Result:            det.Result,
		CorrelationID:     "test-suppressed",
		NewSpeciesTracker: tracker,
	}

	action.publishDetectionEvent(t.Context(), true, 0, species.NoveltyStatus{})

	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		received := consumer.GetReceivedEvents()
		assert.Len(collect, received, 1)
	}, 2*time.Second, 50*time.Millisecond)

	received := consumer.GetReceivedEvents()
	assert.Equal(t, det.Result.Species.CommonName, received[0].GetSpeciesName())
	assert.False(t, received[0].IsNewSpecies(), "suppressed new species should publish as ordinary detection")
}

// TestPublishDetectionEvent_NoEventBus verifies graceful handling when the
// event bus is not initialized.
func TestPublishDetectionEvent_NoEventBus(t *testing.T) {
	events.ResetForTesting()
	t.Cleanup(events.ResetForTesting)

	det := testDetection()
	action := &DatabaseAction{
		Settings:      &conf.Settings{Debug: true},
		Result:        det.Result,
		CorrelationID: "test-no-bus",
	}

	// Should not panic when event bus is not initialized
	assert.NotPanics(t, func() {
		action.publishDetectionEvent(t.Context(), false, 10, species.NoveltyStatus{})
		action.publishDetectionEvent(t.Context(), true, 0, species.NoveltyStatus{})
	})
}
