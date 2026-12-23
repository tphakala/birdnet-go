// notification_timing_test.go: Tests for GitHub issue #1702
// Validates that notification timing uses detection timestamp (Note.BeginTime)
// rather than processing timestamp (time.Now()).
//
// ROOT CAUSE: The notification system was using time.Now() instead of Note.BeginTime
// when checking and recording species detections. This caused:
//   - "First of year" notifications to be delayed by ~24 hours
//   - Species tracking to use processing time, not detection time
//   - Year boundaries to be evaluated at wrong times
//
// SCENARIO: Detection at 11:55 PM Dec 31 processed at 12:05 AM Jan 1
// Expected: Detection is for year Dec 31 (old year)
// Bug: Detection was counted for Jan 1 (new year) due to time.Now()
package processor

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/analysis/species"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/datastore/mocks"
	"github.com/tphakala/birdnet-go/internal/detection"
)

// setupMockDatastore creates a mock datastore with standard expectations for species tracker tests.
func setupMockDatastore(t *testing.T) *mocks.MockInterface {
	t.Helper()
	mockDS := mocks.NewMockInterface(t)
	mockDS.On("GetNewSpeciesDetections", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()
	mockDS.On("GetActiveNotificationHistory", mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	mockDS.On("GetActiveNotificationHistoryByType", mock.Anything, mock.Anything, mock.AnythingOfType("time.Time")).
		Return([]datastore.NotificationHistory{}, nil).Maybe()
	mockDS.On("GetSpeciesFirstDetectionInPeriod", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		Return([]datastore.NewSpeciesData{}, nil).Maybe()
	mockDS.On("Save", mock.AnythingOfType("*datastore.Note"), mock.Anything).
		Return(nil).Maybe()
	mockDS.On("SaveNotificationHistory", mock.Anything, mock.AnythingOfType("*datastore.NotificationHistory")).
		Return(nil).Maybe()
	return mockDS
}

// TestNotificationTiming_BeginTimeUsed validates that DatabaseAction.Execute
// uses Note.BeginTime for species tracking, not time.Now().
func TestNotificationTiming_BeginTimeUsed(t *testing.T) {
	t.Parallel()

	mockDS := setupMockDatastore(t)

	// Create species tracker
	settings := &conf.SpeciesTrackingSettings{
		Enabled:              true,
		NewSpeciesWindowDays: 7,
		SyncIntervalMinutes:  60,
		YearlyTracking: conf.YearlyTrackingSettings{
			Enabled:    true,
			ResetMonth: 1,
			ResetDay:   1,
		},
	}

	tracker := species.NewTrackerFromSettings(mockDS, settings)
	require.NotNil(t, tracker)
	require.NoError(t, tracker.InitFromDatabase())

	// A later, higher-confidence result can replace the pending detection while
	// BeginTime stays at the recording's start. Keep the timestamps distinct so
	// a switch to Result.Timestamp cannot silently move tracking into the next year.
	beginTime := time.Date(time.Now().Year(), 12, 31, 23, 55, 0, 0, time.UTC)
	savedTime := beginTime.Add(10 * time.Minute)

	testResult := detection.Result{
		Timestamp: savedTime,
		BeginTime: beginTime,
		Species: detection.Species{
			CommonName:     "Great Tit",
			ScientificName: "Parus major",
		},
		Confidence: 0.85,
		AudioSource: detection.AudioSource{
			ID:          "test-source",
			SafeString:  "test-source",
			DisplayName: "Test Source",
		},
	}

	// Create a simple event tracker that allows all events (0 interval = no throttling)
	eventTracker := NewEventTracker(0)

	// Create the DatabaseAction
	action := &DatabaseAction{
		Settings: &conf.Settings{
			Realtime: conf.RealtimeSettings{
				Audio: conf.AudioSettings{
					Export: conf.ExportSettings{
						Enabled: false, // Disable audio export for this test
					},
				},
			},
		},
		Ds:                mockDS,
		Result:            testResult,
		Results:           nil, // No secondary predictions needed for this test
		EventTracker:      eventTracker,
		NewSpeciesTracker: tracker,
		Description:       "Test Database Action",
		CorrelationID:     "test-correlation-id",
	}

	// Execute the action
	err := action.Execute(t.Context(), nil)
	require.NoError(t, err, "DatabaseAction.Execute should not return error")

	// Verify the species was tracked with the correct time (BeginTime)
	// by checking the species status at BeginTime
	status := tracker.GetSpeciesStatus("Parus major", beginTime)

	// The species should have been recorded as first seen at BeginTime
	assert.True(t, status.IsNew, "Species should be marked as new based on BeginTime")
	assert.Equal(t, 0, status.DaysSinceFirst, "DaysSinceFirst should be 0 for a new detection")
	assert.True(t, status.FirstSeenTime.Equal(beginTime), "first-seen must use the recording start")
	require.NotNil(t, status.FirstThisYear, "the detection belongs to the recording's year")
	assert.True(t, status.FirstThisYear.Equal(beginTime), "yearly tracking must use the recording start")
	_, notificationTime := action.shouldSuppressNewSpeciesNotification()
	assert.True(t, notificationTime.Equal(beginTime), "suppression must use the same recording time")

	t.Logf("Species status: IsNew=%v, DaysSinceFirst=%d, IsNewThisYear=%v",
		status.IsNew, status.DaysSinceFirst, status.IsNewThisYear)
}
