// new_species_tracker_cleanup_test.go
// Critical tests for data cleanup and notification suppression functions
package species

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
)

// TestPruneOldEntries_CriticalReliability tests old entry pruning to prevent memory leaks
// CRITICAL: Without proper pruning, tracker will consume unbounded memory over time
func TestPruneOldEntries_CriticalReliability(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		setupData      func(*SpeciesTracker, time.Time)
		expectedPruned int
		// wantKept and wantGone name entries of the lifetime, yearly and
		// notification maps; "season:<name>" names a whole season map.
		wantKept []string
		wantGone []string
	}{
		{
			name: "no_old_entries",
			setupData: func(tracker *SpeciesTracker, now time.Time) {
				tracker.speciesFirstSeen["Recent_Species_1"] = now.AddDate(0, 0, -5)
				tracker.speciesFirstSeen["Recent_Species_2"] = now.AddDate(0, 0, -10)
			},
			expectedPruned: 0,
			wantKept:       []string{"Recent_Species_1", "Recent_Species_2"},
		},
		{
			// Lifetime entries are pruned after 10 years, not after the window
			name: "prune_lifetime_old_entries",
			setupData: func(tracker *SpeciesTracker, now time.Time) {
				tracker.speciesFirstSeen["Very_Old_Species"] = now.AddDate(-11, 0, 0)
				tracker.speciesFirstSeen["Old_Species_1"] = now.AddDate(0, 0, -30)
				tracker.speciesFirstSeen["Old_Species_2"] = now.AddDate(0, 0, -40)
				tracker.speciesFirstSeen["Recent_Species"] = now.AddDate(0, 0, -20)
			},
			expectedPruned: 1,
			wantKept:       []string{"Old_Species_1", "Old_Species_2", "Recent_Species"},
			wantGone:       []string{"Very_Old_Species"},
		},
		{
			// Yearly tracking prunes entries from before the current tracking year
			name: "prune_yearly_tracking",
			setupData: func(tracker *SpeciesTracker, now time.Time) {
				tracker.yearlyEnabled = true
				tracker.yearlyWindowDays = 7
				tracker.resetMonth = 1
				tracker.resetDay = 1
				yearStart := time.Date(now.Year(), 1, 1, 0, 0, 0, 0, now.Location())
				tracker.speciesThisYear["Last_Year_Species"] = yearStart.AddDate(0, 0, -1)
				tracker.speciesThisYear["This_Year_Species"] = yearStart.AddDate(0, 0, 1)
			},
			expectedPruned: 1,
			wantKept:       []string{"This_Year_Species"},
			wantGone:       []string{"Last_Year_Species"},
		},
		{
			// A season whose entries are all older than a year is removed whole
			name: "prune_seasonal_tracking",
			setupData: func(tracker *SpeciesTracker, now time.Time) {
				tracker.seasonalEnabled = true
				tracker.seasonalWindowDays = 7
				tracker.speciesBySeason["old_spring"] = map[string]time.Time{
					"Very_Old_Spring_1": now.AddDate(-2, 0, 0),
					"Very_Old_Spring_2": now.AddDate(-2, 0, 0),
				}
				tracker.speciesBySeason["current_spring"] = map[string]time.Time{
					"Recent_Spring_Species": now.AddDate(0, 0, -5),
				}
			},
			expectedPruned: 2,
			wantKept:       []string{"season:current_spring"},
			wantGone:       []string{"season:old_spring"},
		},
		{
			// Notification window is 168 hours (7 days)
			name: "prune_notification_records",
			setupData: func(tracker *SpeciesTracker, now time.Time) {
				tracker.notificationSuppressionWindow = 168 * time.Hour
				tracker.notificationLastSent["Old_Notif_Species"] = now.Add(-170 * time.Hour)
				tracker.notificationLastSent["Recent_Notif_Species"] = now.Add(-100 * time.Hour)
			},
			expectedPruned: 1,
			wantKept:       []string{"Recent_Notif_Species"},
			wantGone:       []string{"Old_Notif_Species"},
		},
	}

	present := func(tracker *SpeciesTracker, key string) bool {
		if season, ok := strings.CutPrefix(key, "season:"); ok {
			_, exists := tracker.speciesBySeason[season]
			return exists
		}
		_, inLifetime := tracker.speciesFirstSeen[key]
		_, inYearly := tracker.speciesThisYear[key]
		_, inNotifications := tracker.notificationLastSent[key]
		return inLifetime || inYearly || inNotifications
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := &conf.SpeciesTrackingSettings{
				Enabled:                      true,
				NewSpeciesWindowDays:         14,
				NotificationSuppressionHours: 168, // 7 days
			}

			tracker := NewTrackerFromSettings(nil, settings)
			require.NotNil(t, tracker)

			tt.setupData(tracker, time.Now())

			assert.Equal(t, tt.expectedPruned, tracker.PruneOldEntries(), "Incorrect number of entries pruned")
			for _, key := range tt.wantKept {
				assert.True(t, present(tracker, key), "%s should be kept", key)
			}
			for _, key := range tt.wantGone {
				assert.False(t, present(tracker, key), "%s should be pruned", key)
			}
		})
	}
}

// TestNotificationSuppression_CriticalReliability tests notification suppression system
// CRITICAL: Prevents notification spam which can overwhelm users and systems
func TestNotificationSuppression_CriticalReliability(t *testing.T) {
	t.Parallel()

	// One fixed instant keeps the window boundaries exact.
	sent := time.Date(2024, 6, 15, 12, 0, 0, 0, time.UTC)
	const weekHours = 168

	tests := []struct {
		name             string
		lastSentTime     *time.Time
		currentTime      time.Time
		suppressionHours int
		expectSuppress   bool
	}{
		{
			name:             "never_sent_before",
			currentTime:      sent,
			suppressionHours: weekHours,
			expectSuppress:   false,
		},
		{
			name:             "within_suppression_window",
			lastSentTime:     &sent,
			currentTime:      sent.Add(3 * 24 * time.Hour),
			suppressionHours: weekHours,
			expectSuppress:   true,
		},
		{
			name:             "just_inside_window",
			lastSentTime:     &sent,
			currentTime:      sent.Add(weekHours*time.Hour - time.Millisecond),
			suppressionHours: weekHours,
			expectSuppress:   true,
		},
		{
			name:             "exactly_at_window_boundary",
			lastSentTime:     &sent,
			currentTime:      sent.Add(weekHours * time.Hour),
			suppressionHours: weekHours,
			expectSuppress:   false,
		},
		{
			name:             "outside_suppression_window",
			lastSentTime:     &sent,
			currentTime:      sent.Add(8 * 24 * time.Hour),
			suppressionHours: weekHours,
			expectSuppress:   false,
		},
		{
			// A read before the recorded send would be suppressed by the
			// time comparison alone, so only the disabled-window guard keeps
			// it false.
			name:             "suppression_disabled",
			lastSentTime:     &sent,
			currentTime:      sent.Add(-time.Hour),
			suppressionHours: 0,
			expectSuppress:   false,
		},
		{
			name:             "future_time_handling",
			lastSentTime:     &sent,
			currentTime:      sent.Add(-time.Hour),
			suppressionHours: weekHours,
			expectSuppress:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := &conf.SpeciesTrackingSettings{
				Enabled:                      true,
				NotificationSuppressionHours: tt.suppressionHours,
			}

			tracker := NewTrackerFromSettings(nil, settings)
			require.NotNil(t, tracker)

			const species = "Test_Species"
			if tt.lastSentTime != nil {
				// Written directly: RecordNotificationSent stores nothing when the
				// window is 0, so suppression_disabled would never reach the guard.
				tracker.notificationLastSent[species] = *tt.lastSentTime
			}

			assert.Equal(t, tt.expectSuppress, tracker.ShouldSuppressNotification(species, tt.currentTime))
		})
	}
}

// TestRecordNotificationSent_CriticalReliability tests notification recording
// CRITICAL: Recording must be thread-safe and accurate for suppression to work
func TestRecordNotificationSent_CriticalReliability(t *testing.T) {
	t.Parallel()

	// Create tracker
	settings := &conf.SpeciesTrackingSettings{
		Enabled:                      true,
		NotificationSuppressionHours: 168,
	}

	tracker := NewTrackerFromSettings(nil, settings)
	require.NotNil(t, tracker)

	// Test 1: Record single notification
	species1 := "Test_Species_1"
	sentTime1 := time.Now()
	tracker.RecordNotificationSent(species1, sentTime1)

	recorded, exists := tracker.notificationLastSent[species1]
	assert.True(t, exists, "Notification should be recorded")
	assert.Equal(t, sentTime1, recorded, "Recorded time should match")

	// Test 2: Update existing notification
	sentTime2 := sentTime1.Add(1 * time.Hour)
	tracker.RecordNotificationSent(species1, sentTime2)

	recorded, exists = tracker.notificationLastSent[species1]
	assert.True(t, exists, "Updated notification should exist")
	assert.Equal(t, sentTime2, recorded, "Should update to newer time")

	// Test 3: Multiple species
	species2 := "Test_Species_2"
	species3 := "Test_Species_3"
	tracker.RecordNotificationSent(species2, sentTime1)
	tracker.RecordNotificationSent(species3, sentTime2)

	assert.Len(t, tracker.notificationLastSent, 3, "Should track multiple species")

	// Test 4: Suppression disabled
	tracker.notificationSuppressionWindow = 0
	species4 := "Test_Species_4"
	tracker.RecordNotificationSent(species4, sentTime1)
	// When suppression is disabled, recording should be a no-op
	_, exists = tracker.notificationLastSent[species4]
	assert.False(t, exists, "Should not record when suppression disabled")

	t.Logf("✓ Notification recording works correctly")
}

// TestCleanupOldNotificationRecords_CriticalReliability tests notification record cleanup
// CRITICAL: Prevents unbounded memory growth from notification tracking
func TestCleanupOldNotificationRecords_CriticalReliability(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		setupRecords    func(*SpeciesTracker, time.Time)
		currentTime     time.Time
		windowHours     int
		expectedCleaned int
		description     string
	}{
		{
			"no_old_records",
			func(tracker *SpeciesTracker, now time.Time) {
				tracker.notificationLastSent["Recent_1"] = now.Add(-1 * time.Hour)
				tracker.notificationLastSent["Recent_2"] = now.Add(-6 * time.Hour)
			},
			time.Now(),
			168, // 7 days
			0,
			"Recent records should not be cleaned",
		},
		{
			"clean_old_records",
			func(tracker *SpeciesTracker, now time.Time) {
				tracker.notificationLastSent["Old_1"] = now.Add(-170 * time.Hour) // Just past window
				tracker.notificationLastSent["Old_2"] = now.Add(-200 * time.Hour)
				tracker.notificationLastSent["Recent"] = now.Add(-100 * time.Hour)
			},
			time.Now(),
			168,
			2,
			"Records older than suppression window should be cleaned",
		},
		{
			"exactly_at_cutoff",
			func(tracker *SpeciesTracker, now time.Time) {
				tracker.notificationLastSent["Exactly"] = now.Add(-168 * time.Hour)    // Exactly at window - NOT cleaned
				tracker.notificationLastSent["JustBefore"] = now.Add(-167 * time.Hour) // Within window - NOT cleaned
				tracker.notificationLastSent["JustAfter"] = now.Add(-169 * time.Hour)  // Past window - WILL be cleaned
			},
			time.Now(),
			168,
			1, // Only entries strictly before cutoff (older than 168 hours) are cleaned
			"Boundary conditions: Before() means strictly before, not at boundary",
		},
		{
			"suppression_disabled",
			func(tracker *SpeciesTracker, now time.Time) {
				tracker.notificationLastSent["Any_1"] = now.Add(-1000 * time.Hour)
				tracker.notificationLastSent["Any_2"] = now.Add(-2000 * time.Hour)
			},
			time.Now(),
			0, // Disabled
			0,
			"Cleanup should not run when suppression disabled",
		},
		{
			"large_dataset_cleanup",
			func(tracker *SpeciesTracker, now time.Time) {
				// Add 500 old records and 100 recent ones
				for i := range 500 {
					species := "Old_" + string(rune(i))
					tracker.notificationLastSent[species] = now.Add(-time.Duration(200+i) * time.Hour)
				}
				for i := range 100 {
					species := "Recent_" + string(rune(i))
					tracker.notificationLastSent[species] = now.Add(-time.Duration(10+i) * time.Hour)
				}
			},
			time.Now(),
			168,
			500,
			"Large datasets should be cleaned efficiently",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Logf("Testing: %s", tt.description)

			// Create tracker
			settings := &conf.SpeciesTrackingSettings{
				Enabled:                      true,
				NotificationSuppressionHours: tt.windowHours,
			}

			tracker := NewTrackerFromSettings(nil, settings)
			require.NotNil(t, tracker)

			// Setup test records
			tt.setupRecords(tracker, tt.currentTime)

			// Count before cleanup
			beforeCount := len(tracker.notificationLastSent)

			// Perform cleanup
			cleaned := tracker.cleanupOldNotificationRecords(tt.currentTime)

			// Verify cleanup count
			assert.Equal(t, tt.expectedCleaned, cleaned,
				"Incorrect number of records cleaned")

			// Count after cleanup
			afterCount := len(tracker.notificationLastSent)

			// Verify count reduction
			assert.Equal(t, beforeCount-tt.expectedCleaned, afterCount,
				"Record count mismatch after cleanup")

			t.Logf("✓ Successfully cleaned %d notification records", cleaned)
		})
	}
}
