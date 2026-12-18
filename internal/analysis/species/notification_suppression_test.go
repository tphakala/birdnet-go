package species

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
)

// mockSpeciesDatastore implements SpeciesDatastore interface for testing
type mockSpeciesDatastore struct{}

func (m *mockSpeciesDatastore) GetNewSpeciesDetections(ctx context.Context, startDate, endDate string, limit, offset int) ([]datastore.NewSpeciesData, error) {
	return []datastore.NewSpeciesData{}, nil
}

func (m *mockSpeciesDatastore) GetSpeciesFirstDetectionInPeriod(ctx context.Context, startDate, endDate string, limit, offset int) ([]datastore.NewSpeciesData, error) {
	return []datastore.NewSpeciesData{}, nil
}

// BG-17 fix: Add notification history methods
func (m *mockSpeciesDatastore) GetActiveNotificationHistory(_ context.Context, after time.Time) ([]datastore.NotificationHistory, error) {
	return []datastore.NotificationHistory{}, nil
}

func (m *mockSpeciesDatastore) SaveNotificationHistory(_ context.Context, history *datastore.NotificationHistory) error {
	return nil
}

func (m *mockSpeciesDatastore) DeleteExpiredNotificationHistory(_ context.Context, before time.Time) (int64, error) {
	return 0, nil
}

// TestNotificationSuppression tests the simplified notification suppression logic
func TestNotificationSuppression(t *testing.T) {
	// Create a mock datastore
	mockDS := &mockSpeciesDatastore{}

	// Create settings with a short suppression window for testing
	settings := &conf.SpeciesTrackingSettings{
		Enabled:                      true,
		NewSpeciesWindowDays:         7,
		NotificationSuppressionHours: 1, // 1 hour suppression window for testing
		SyncIntervalMinutes:          60,
	}

	// Create tracker
	tracker := NewTrackerFromSettings(mockDS, settings)

	// Test species
	species1 := "Cardinalis cardinalis" //nolint:misspell // Scientific name, not a misspelling
	species2 := "Turdus migratorius"
	now := time.Now()

	// Test 1: First notification should NOT be suppressed
	assert.False(t, tracker.ShouldSuppressNotification(species1, now),
		"First notification should not be suppressed")

	// Record that notification was sent
	tracker.RecordNotificationSent(species1, now)

	// Test 2: Immediate second notification SHOULD be suppressed
	assert.True(t, tracker.ShouldSuppressNotification(species1, now.Add(1*time.Minute)),
		"Second notification within suppression window should be suppressed")

	// Test 3: Different species should NOT be suppressed
	assert.False(t, tracker.ShouldSuppressNotification(species2, now),
		"Different species should not be suppressed")

	// Record notification for species2
	tracker.RecordNotificationSent(species2, now)

	// Test 4: After suppression window, notification should NOT be suppressed
	futureTime := now.Add(2 * time.Hour) // Beyond 1 hour suppression window
	assert.False(t, tracker.ShouldSuppressNotification(species1, futureTime),
		"Notification after suppression window should not be suppressed")

	// Test 5: Cleanup should remove old records
	// Add an old record using the public API
	oldTime := now.Add(-3 * time.Hour)
	tracker.RecordNotificationSent("Old Species", oldTime)

	// Run cleanup
	cleaned := tracker.cleanupOldNotificationRecords(now)
	require.Equal(t, 1, cleaned, "Expected to clean 1 old record")

	// Old species should not suppress (because it was cleaned up)
	assert.False(t, tracker.ShouldSuppressNotification("Old Species", now),
		"Old species should have been cleaned up and not suppress")

	// Recent notifications should still be tracked
	assert.True(t, tracker.ShouldSuppressNotification(species1, now.Add(30*time.Minute)),
		"Recent notification should still suppress within window")
}

// TestNotificationSuppressionThreadSafety tests thread safety of notification suppression
func TestNotificationSuppressionThreadSafety(t *testing.T) {
	t.Parallel()

	// Create a mock datastore
	mockDS := &mockSpeciesDatastore{}

	// Create settings
	settings := &conf.SpeciesTrackingSettings{
		Enabled:                      true,
		NewSpeciesWindowDays:         7,
		NotificationSuppressionHours: 24,
		SyncIntervalMinutes:          60,
	}

	// Create tracker
	tracker := NewTrackerFromSettings(mockDS, settings)

	// Run concurrent operations
	done := make(chan bool)
	now := time.Now()

	// Goroutine 1: Record notifications
	go func() {
		for range 100 {
			tracker.RecordNotificationSent("Species1", now)
			tracker.RecordNotificationSent("Species2", now)
		}
		done <- true
	}()

	// Goroutine 2: Check suppression
	go func() {
		for range 100 {
			tracker.ShouldSuppressNotification("Species1", now)
			tracker.ShouldSuppressNotification("Species2", now)
		}
		done <- true
	}()

	// Goroutine 3: Cleanup
	go func() {
		for range 10 {
			tracker.cleanupOldNotificationRecords(now)
		}
		done <- true
	}()

	// Wait for all goroutines
	<-done
	<-done
	<-done

	// Verify final state is consistent
	assert.True(t, tracker.ShouldSuppressNotification("Species1", now.Add(1*time.Hour)),
		"Species1 should be suppressed after recording")
	assert.True(t, tracker.ShouldSuppressNotification("Species2", now.Add(1*time.Hour)),
		"Species2 should be suppressed after recording")
}

func TestNotificationWindowPreservesConfiguredSuppression(t *testing.T) {
	t.Parallel()
	first := time.Date(2025, 6, 1, 10, 0, 0, 0, time.UTC)
	untilWindowEnd := time.Date(2025, 6, 8, 0, 0, 0, 0, time.UTC).Sub(first)
	const scientificName = "Parus major"
	tests := []struct {
		name             string
		windowDays       int
		suppressionHours int
		repeatAfter      time.Duration
		wantNotification bool
	}{
		{"short_interval_active", 7, 1, 30 * time.Minute, false},
		{"short_interval_expired", 7, 1, time.Hour, true},
		{"suppression_disabled", 7, 0, time.Minute, true},
		{"longer_new_species_window", 14, 168, 168 * time.Hour, true},
		{"before_window_end", 7, 0, untilWindowEnd - time.Nanosecond, true},
		{"at_window_end", 7, 0, untilWindowEnd, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tracker := NewTrackerFromSettings(nil, &conf.SpeciesTrackingSettings{
				NewSpeciesWindowDays:         tt.windowDays,
				NotificationSuppressionHours: tt.suppressionHours,
			})
			isNew, _ := tracker.CheckAndUpdateSpecies(scientificName, first)
			require.True(t, isNew)
			tracker.RecordNotificationSent(scientificName, first)

			repeat := first.Add(tt.repeatAfter)
			isNew, _ = tracker.CheckAndUpdateSpecies(scientificName, repeat)
			notify := isNew && !tracker.ShouldSuppressNotification(scientificName, repeat)
			assert.Equal(t, tt.wantNotification, notify)
		})
	}
}

// TestNotificationSuppression_WindowSpansMidnight checks that the suppression
// window is measured from the time of the detection passed in, so a window
// that opens before midnight still applies after it, and stops applying once
// the configured window has passed.
func TestNotificationSuppression_WindowSpansMidnight(t *testing.T) {
	t.Parallel()

	const scientificName = "Parus major"
	sent := time.Date(2025, 6, 15, 23, 30, 0, 0, time.UTC)

	tests := []struct {
		name         string
		detectedAt   time.Time
		wantSuppress bool
	}{
		{"45 minutes after, past midnight", time.Date(2025, 6, 16, 0, 15, 0, 0, time.UTC), true},
		{"90 minutes after, past midnight", time.Date(2025, 6, 16, 1, 0, 0, 0, time.UTC), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tracker := NewTrackerFromSettings(nil, &conf.SpeciesTrackingSettings{
				Enabled:                      true,
				NewSpeciesWindowDays:         7,
				NotificationSuppressionHours: 1,
			})
			tracker.RecordNotificationSent(scientificName, sent)

			assert.Equal(t, tt.wantSuppress, tracker.ShouldSuppressNotification(scientificName, tt.detectedAt))
		})
	}
}
