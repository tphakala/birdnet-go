package birdweather

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/testutil"
	"github.com/tphakala/go-audio-dsp/loudnorm"
)

// Test constants
const (
	// testTimestamp is the standard timestamp used in tests
	testTimestamp = "2023-01-01T12:00:00.000-0500"
)

// MockSettings creates mock settings for testing
func MockSettings() *conf.Settings {
	return &conf.Settings{
		BirdNET: conf.BirdNETConfig{
			Latitude:  40.7128,
			Longitude: -74.0060, // Sample coordinates (New York City)
		},
		Realtime: conf.RealtimeSettings{
			Birdweather: conf.BirdweatherSettings{
				ID:               "test-station-123",
				LocationAccuracy: 100, // 100 meters accuracy
				Debug:            true,
			},
		},
	}
}

// TestMain runs setup/teardown for all tests in this package
func TestMain(m *testing.M) {
	// Run tests
	code := m.Run()

	// Cleanup after all tests
	cleanupTestArtifacts()

	// Exit with test result code
	os.Exit(code)
}

// cleanupTestArtifacts removes directories created during tests
func cleanupTestArtifacts() {
	log := GetLogger()

	// Clean up debug directory if it exists
	debugDir := "debug"
	if _, err := os.Stat(debugDir); err == nil {
		if err := os.RemoveAll(debugDir); err != nil {
			log.Warn("Failed to remove debug directory", logger.Error(err))
		}
	}

	// Clean up logs directory if it exists
	logsDir := "logs"
	if _, err := os.Stat(logsDir); err == nil {
		if err := os.RemoveAll(logsDir); err != nil {
			log.Warn("Failed to remove logs directory", logger.Error(err))
		}
	}
}

func TestNew(t *testing.T) {
	settings := MockSettings()

	client, err := New(settings)
	require.NoError(t, err, "Failed to create new BwClient")
	require.NotNil(t, client, "New returned nil client")

	// Verify client properties
	assert.Equal(t, settings.Realtime.Birdweather.ID, client.BirdweatherID)
	assert.InDelta(t, settings.Realtime.Birdweather.LocationAccuracy, client.Accuracy, 0.0001)
	assert.InDelta(t, settings.BirdNET.Latitude, client.Latitude, 0.0001)
	assert.InDelta(t, settings.BirdNET.Longitude, client.Longitude, 0.0001)
	require.NotNil(t, client.HTTPClient, "HTTPClient should not be nil")
	assert.Equal(t, 45*time.Second, client.HTTPClient.Timeout)
}

//nolint:gocognit // Test function with multiple sub-tests and validation checks
func TestRandomizeLocation(t *testing.T) {
	settings := MockSettings()
	client, _ := New(settings)

	// Original coordinates
	originalLat := client.Latitude
	originalLon := client.Longitude

	// Test cases with different radiuses
	testCases := []struct {
		radius float64
	}{
		{0},    // No randomization
		{10},   // Small radius
		{100},  // Medium radius
		{1000}, // Large radius
	}

	for _, tc := range testCases {
		t.Run(fmt.Sprintf("Radius_%vm", tc.radius), func(t *testing.T) {
			// Run multiple times to check randomness
			coordinatePairs := make(map[string]bool)

			for range 10 {
				lat, lon := client.RandomizeLocation(tc.radius)

				// Check if coordinates are within expected range
				maxOffset := tc.radius / 111000 // Convert meters to approximate degrees

				// The implementation uses math.Floor for truncation, so we need to adjust our expectations
				// The actual value could be up to 0.0001 less than the theoretical maximum
				assert.GreaterOrEqual(t, lat, originalLat-maxOffset-0.0001,
					"Latitude outside expected range for radius %f", tc.radius)
				assert.LessOrEqual(t, lat, originalLat+maxOffset,
					"Latitude outside expected range for radius %f", tc.radius)

				assert.GreaterOrEqual(t, lon, originalLon-maxOffset-0.0001,
					"Longitude outside expected range for radius %f", tc.radius)
				assert.LessOrEqual(t, lon, originalLon+maxOffset,
					"Longitude outside expected range for radius %f", tc.radius)

				// Check decimal precision (should be 4 decimal places)
				latStr := fmt.Sprintf("%.5f", lat)
				lonStr := fmt.Sprintf("%.5f", lon)

				assert.Equal(t, byte('0'), latStr[len(latStr)-1],
					"Latitude %s has more than 4 decimal places", latStr)
				assert.Equal(t, byte('0'), lonStr[len(lonStr)-1],
					"Longitude %s has more than 4 decimal places", lonStr)

				// Track unique coordinate pairs for randomness check
				coordKey := fmt.Sprintf("%.4f,%.4f", lat, lon)
				coordinatePairs[coordKey] = true
			}

			// If radius > 0, we expect some randomness
			if tc.radius > 0 {
				assert.GreaterOrEqual(t, len(coordinatePairs), 2,
					"Expected multiple different coordinate pairs for radius %f", tc.radius)
			}

			// If radius = 0, we expect no randomness
			if tc.radius == 0 {
				assert.LessOrEqual(t, len(coordinatePairs), 1,
					"Expected single coordinate pair for radius 0")
			}
		})
	}
}

func TestHandleNetworkError(t *testing.T) {
	// Test with different error types
	testCases := []struct {
		name        string
		err         error
		expectMatch string
	}{
		{
			name:        "Simple error",
			err:         fmt.Errorf("simple error"),
			expectMatch: "BirdWeather test operation network error: simple error",
		},
		{
			name:        "Nil error",
			err:         nil,
			expectMatch: "nil error",
		},
		// More specific network errors could be tested with custom error types
		// that implement the net.Error interface
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			resultErr := handleNetworkError(tc.err, "https://test.example.com", 30*time.Second, "test operation")

			require.NotNil(t, resultErr, "handleNetworkError should never return nil")
			assert.Equal(t, tc.expectMatch, resultErr.Error())
		})
	}
}

func TestUploadSoundscape(t *testing.T) {
	// Setup mock server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check request headers
		assert.Equal(t, "application/octet-stream", r.Header.Get("Content-Type"))
		assert.Empty(t, r.Header.Get("Content-Encoding"),
			"Expected no Content-Encoding header for FLAC")
		assert.Equal(t, "BirdNET-Go", r.Header.Get("User-Agent"))

		// Return success response
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, err := fmt.Fprint(w, `{
			"success": true,
			"soundscape": {
				"id": 12345,
				"stationId": 67890,
				"timestamp": "2023-01-01T12:00:00.000Z",
				"url": "https://example.com/soundscape.flac",
				"filesize": 48000,
				"extension": "flac",
				"duration": 3.0
			}
		}`)
		assert.NoError(t, err, "Failed to write response")
	}))
	defer server.Close()

	// Create client with mocked URL
	settings := MockSettings()
	client, _ := New(settings)

	// Create a custom RoundTripper that redirects all requests to our test server
	client.HTTPClient.Transport = &mockTransport{
		server: server,
	}

	timestamp := testTimestamp

	// Call the method under test
	soundscapeID, err := client.UploadSoundscape(timestamp, testSoundscape())

	// Check results
	require.NoError(t, err, "UploadSoundscape failed")
	assert.Equal(t, "12345", soundscapeID)
}

// mockTransport is a custom http.RoundTripper that redirects all requests to a test server
type mockTransport struct {
	server *httptest.Server
}

func (t *mockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Create a new request to the test server with the same body and headers
	testURL := t.server.URL
	newReq, err := http.NewRequest(req.Method, testURL, req.Body)
	if err != nil {
		return nil, err
	}

	// Copy headers
	newReq.Header = req.Header

	// Ensure User-Agent is set correctly for the test
	if req.Header.Get("User-Agent") == "" {
		newReq.Header.Set("User-Agent", "BirdNET-Go")
	}

	// Send the request to the test server
	return t.server.Client().Transport.RoundTrip(newReq)
}

func TestUploadSoundscape_EmptyData(t *testing.T) {
	client, _ := New(MockSettings())

	// Test with empty PCM data
	_, err := client.UploadSoundscape(testTimestamp, Soundscape{SampleRate: conf.SampleRate})

	require.Error(t, err, "Expected error with empty pcmData")
	assert.Equal(t, "pcmData is empty", err.Error())
}

func TestUploadSoundscape_ServerError(t *testing.T) {
	// Setup mock server that returns an error
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, err := fmt.Fprint(w, `{"success": false, "error": "Server error"}`)
		assert.NoError(t, err, "Failed to write response")
	}))
	defer server.Close()

	// Create client with mocked URL
	settings := MockSettings()
	client, _ := New(settings)
	// Use the same mockTransport as the successful test to redirect the request
	client.HTTPClient.Transport = &mockTransport{
		server: server,
	}

	timestamp := testTimestamp

	// Call the method under test
	_, err := client.UploadSoundscape(timestamp, testSoundscape())

	// Check results
	require.Error(t, err, "Expected error from server error response")
}

func TestPostDetection(t *testing.T) {
	// Setup mock server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check method
		assert.Equal(t, "POST", r.Method)

		// Check content type
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))

		// Check user agent
		assert.Equal(t, "BirdNET-Go", r.Header.Get("User-Agent"))

		// Check request body
		var reqBody map[string]any
		decoder := json.NewDecoder(r.Body)
		err := decoder.Decode(&reqBody)
		if !assert.NoError(t, err, "Failed to decode request body") {
			return
		}

		// Check required fields
		expectedFields := []string{
			"timestamp", "lat", "lon", "soundscapeId", "soundscapeStartTime",
			"soundscapeEndTime", "commonName", "scientificName", "algorithm", "confidence",
		}

		for _, field := range expectedFields {
			assert.Contains(t, reqBody, field, "Missing required field in request body")
		}

		// Return success response
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	// Create client with mocked URL
	settings := MockSettings()
	client, _ := New(settings)

	// Create a custom RoundTripper that redirects all requests to our test server
	client.HTTPClient.Transport = &mockTransport{
		server: server,
	}

	// Test parameters
	soundscapeID := "12345"
	timestamp := testTimestamp
	commonName := "American Robin"
	scientificName := "Turdus migratorius"
	confidence := 0.95

	// Call the method under test
	err := client.PostDetection(soundscapeID, timestamp, commonName, scientificName, confidence, testSoundscapeDuration)

	// Check result
	require.NoError(t, err, "PostDetection failed")
}

func TestPostDetection_InvalidInput(t *testing.T) {
	client := newTestClient(t, refusingTransport(t))

	// Test cases with invalid inputs
	testCases := []struct {
		name           string
		soundscapeID   string
		timestamp      string
		commonName     string
		scientificName string
		confidence     float64
		duration       time.Duration
	}{
		{
			name:           "Empty soundscapeID",
			soundscapeID:   "",
			timestamp:      testTimestamp,
			commonName:     "American Robin",
			scientificName: "Turdus migratorius",
			confidence:     0.95,
			duration:       testSoundscapeDuration,
		},
		{
			name:           "Empty timestamp",
			soundscapeID:   "12345",
			timestamp:      "",
			commonName:     "American Robin",
			scientificName: "Turdus migratorius",
			confidence:     0.95,
			duration:       testSoundscapeDuration,
		},
		{
			name:           "Empty commonName",
			soundscapeID:   "12345",
			timestamp:      testTimestamp,
			commonName:     "",
			scientificName: "Turdus migratorius",
			confidence:     0.95,
			duration:       testSoundscapeDuration,
		},
		{
			name:           "Empty scientificName",
			soundscapeID:   "12345",
			timestamp:      testTimestamp,
			commonName:     "American Robin",
			scientificName: "",
			confidence:     0.95,
			duration:       testSoundscapeDuration,
		},
		{
			name:           "Zero duration",
			soundscapeID:   "12345",
			timestamp:      testTimestamp,
			commonName:     "American Robin",
			scientificName: "Turdus migratorius",
			confidence:     0.95,
			duration:       0,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := client.PostDetection(
				tc.soundscapeID, tc.timestamp, tc.commonName, tc.scientificName, tc.confidence, tc.duration)

			require.Error(t, err, "Expected error with invalid input")
			assert.Contains(t, err.Error(), "invalid input")
		})
	}
}

func TestPublish(t *testing.T) {
	// Setup mock server for both upload and post
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// All requests should be POST
		if !assert.Equal(t, "POST", r.Method, "Expected POST request") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		// Check content type to determine if it's a soundscape upload or detection post
		contentType := r.Header.Get("Content-Type")
		switch contentType {
		case "application/octet-stream":
			// This is a soundscape upload
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, err := fmt.Fprint(w, `{
				"success": true,
				"soundscape": {
					"id": 12345,
					"stationId": 67890,
					"timestamp": "2023-01-01T12:00:00.000Z",
					"url": "https://example.com/soundscape.flac",
					"filesize": 48000,
					"extension": "flac",
					"duration": 3.0
				}
			}`)
			assert.NoError(t, err, "Failed to write response")
		case "application/json":
			// This is a detection post
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, err := fmt.Fprint(w, `{"success": true}`)
			assert.NoError(t, err, "Failed to write response")
		default:
			// Unexpected content type
			assert.Failf(t, "Unexpected Content-Type", "got: %s", contentType)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	// Create client with mocked URL
	settings := MockSettings()
	client, _ := New(settings)

	// Create a custom RoundTripper that redirects all requests to our test server
	client.HTTPClient.Transport = &mockTransport{
		server: server,
	}

	// Create test note
	note := &datastore.Note{
		CommonName:     "American Robin",
		ScientificName: "Turdus migratorius",
		Confidence:     0.95,
	}

	// Call the method under test
	err := client.Publish(note, time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC), testSoundscape())

	// Check result
	require.NoError(t, err, "Publish failed")
}

// TestPublish_SendsDetectionInstant verifies that both the soundscape upload and the
// detection post carry the detection's own instant, including the offset, for each
// occurrence of a wall time that repeats when clocks fall back. The expected strings
// are fixed UTC offsets, not computed from the code under test.
func TestPublish_SendsDetectionInstant(t *testing.T) {
	zones := testutil.ToolchainZones(t)
	newYork := zones["America/New_York"]
	helsinki := zones["Europe/Helsinki"]
	require.NotNil(t, newYork)
	require.NotNil(t, helsinki)

	tests := []struct {
		name string
		loc  *time.Location
		// instant is the detection's own instant.
		instant time.Time
		want    string
	}{
		{"new york first occurrence", newYork, time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC), "2026-11-01T01:30:00.000-0400"},
		{"new york second occurrence", newYork, time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC), "2026-11-01T01:30:00.000-0500"},
		{"helsinki first occurrence", helsinki, time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC), "2026-10-25T03:30:00.000+0300"},
		{"helsinki second occurrence", helsinki, time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC), "2026-10-25T03:30:00.000+0200"},
		{"new york second occurrence with milliseconds", newYork, time.Date(2026, 11, 1, 6, 30, 30, 417*int(time.Millisecond), time.UTC), "2026-11-01T01:30:30.000-0500"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var uploadTimestamp, postTimestamp, postSoundscapeStart string
			transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if isSoundscapeUpload(req) {
					uploadTimestamp = req.URL.Query().Get("timestamp")
				} else {
					var posted struct {
						Timestamp           string `json:"timestamp"`
						SoundscapeStartTime string `json:"soundscapeStartTime"`
					}
					raw, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					require.NoError(t, json.Unmarshal(raw, &posted))
					postTimestamp = posted.Timestamp
					postSoundscapeStart = posted.SoundscapeStartTime
				}
				return acceptedResponse(req), nil
			})

			client := newTestClient(t, transport)

			note := &datastore.Note{
				CommonName:     "American Robin",
				ScientificName: "Turdus migratorius",
				Confidence:     0.95,
			}

			require.NoError(t, client.Publish(note, tt.instant.In(tt.loc), testSoundscape()))
			assert.Equal(t, tt.want, uploadTimestamp, "soundscape upload timestamp")
			assert.Equal(t, tt.want, postTimestamp, "detection post timestamp")
			assert.Equal(t, tt.want, postSoundscapeStart, "detection post soundscape start")
		})
	}
}

// TestPublish_SoundscapeMatchesAudio verifies that the FLAC header, the loudness gain,
// the posted end time and the debug metadata all describe the audio that was passed in,
// for each rate and window size the models use.
// Not parallel: it changes the working directory, where the debug files go.
func TestPublish_SoundscapeMatchesAudio(t *testing.T) {
	tests := []struct {
		name         string
		sampleRate   int
		samples      int
		wantEnd      string
		wantDuration string
		wantDebugEnd string
	}{
		{"48 kHz 3 s", 48000, 144000, "2026-01-01T12:00:03.000+0000", "3s", "2026-01-01T12:00:03Z"},
		{"32 kHz 5 s", 32000, 160000, "2026-01-01T12:00:05.000+0000", "5s", "2026-01-01T12:00:05Z"},
		{"256 kHz 562.5 ms", 256000, 144000, "2026-01-01T12:00:00.562+0000", "562.5ms", "2026-01-01T12:00:00.5625Z"},
		{"384 kHz 1.02 s", 384000, 393472, "2026-01-01T12:00:01.024+0000", "1.024666666s", "2026-01-01T12:00:01.024666666Z"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())

			var uploaded []byte
			var posted struct {
				SoundscapeStartTime string `json:"soundscapeStartTime"`
				SoundscapeEndTime   string `json:"soundscapeEndTime"`
			}
			client := newTestClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
				raw, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				if isSoundscapeUpload(req) {
					uploaded = raw
				} else {
					require.NoError(t, json.Unmarshal(raw, &posted))
				}
				return acceptedResponse(req), nil
			}))
			client.Settings.Realtime.Birdweather.Debug = true

			require.NoError(t, client.Publish(createTestNote(), time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
				sineSoundscape(tt.sampleRate, tt.samples, -30)))

			headerRate, totalSamples := flacStreamInfo(t, uploaded)
			assert.Equal(t, uint64(tt.sampleRate), headerRate, "FLAC header sample rate")
			assert.Equal(t, uint64(tt.samples), totalSamples, "FLAC header total samples")

			meas, err := loudnorm.MeasureInt16(decodeToInt16(t, uploaded), tt.sampleRate, conf.NumChannels)
			require.NoError(t, err)
			assert.InDelta(t, -23.0, meas.IntegratedLUFS, 0.3, "loudness of the uploaded audio")

			assert.Equal(t, "2026-01-01T12:00:00.000+0000", posted.SoundscapeStartTime)
			assert.Equal(t, tt.wantEnd, posted.SoundscapeEndTime)

			meta, err := os.ReadFile("debug/birdweather/flac/bw_debug_20260101_120000.txt")
			require.NoError(t, err)
			assert.Contains(t, string(meta), fmt.Sprintf("Sample Rate: %d Hz\n", tt.sampleRate))
			assert.Contains(t, string(meta), "Duration: "+tt.wantDuration+"\n")
			assert.Contains(t, string(meta), "End Time: "+tt.wantDebugEnd+"\n")
		})
	}
}

// TestPublish_InvalidSampleRate verifies that audio without a usable sample rate is
// rejected as a validation error before anything is sent, by Publish and by
// UploadSoundscape on its own.
func TestPublish_InvalidSampleRate(t *testing.T) {
	for _, rate := range []int{0, -1} {
		t.Run(fmt.Sprintf("%d Hz", rate), func(t *testing.T) {
			client := newTestClient(t, refusingTransport(t))
			soundscape := testSoundscape()
			soundscape.SampleRate = rate

			// The exact text: a wrapped message would mean Publish did not check it.
			err := client.Publish(createTestNote(), time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), soundscape)
			require.EqualError(t, err, fmt.Sprintf("soundscape sample rate must be positive, got %d Hz", rate))
			assert.True(t, errors.IsCategory(err, errors.CategoryValidation))

			_, err = client.UploadSoundscape(testTimestamp, soundscape)
			require.Error(t, err)
			assert.True(t, errors.IsCategory(err, errors.CategoryValidation))

			assert.Zero(t, soundscape.Duration())
		})
	}
}

func TestPublish_EmptyData(t *testing.T) {
	client, _ := New(MockSettings())

	note := &datastore.Note{
		CommonName:     "American Robin",
		ScientificName: "Turdus migratorius",
		Confidence:     0.95,
	}

	// Test with empty PCM data
	err := client.Publish(note, time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC), Soundscape{SampleRate: conf.SampleRate})

	require.Error(t, err, "Expected error with empty pcmData")
	assert.Equal(t, "pcmData is empty", err.Error())
}

// TestPublish_ZeroInstant verifies that an unset detection instant is rejected
// before anything is sent to BirdWeather.
func TestPublish_ZeroInstant(t *testing.T) {
	client := newTestClient(t, refusingTransport(t))

	note := &datastore.Note{CommonName: "American Robin", ScientificName: "Turdus migratorius", Confidence: 0.95}
	err := client.Publish(note, time.Time{}, testSoundscape())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "detection time is not set")
}

// closeRecordingTransport counts CloseIdleConnections calls and refuses every request.
type closeRecordingTransport struct {
	closed int
}

// RoundTrip refuses the request.
func (c *closeRecordingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("request refused")
}

// CloseIdleConnections records the call.
func (c *closeRecordingTransport) CloseIdleConnections() { c.closed++ }

// TestClose verifies that Close releases the idle connections of the client's own
// transport, and that an upload after it still returns the transport's error, since
// uploads already running keep using the client.
func TestClose(t *testing.T) {
	transport := &closeRecordingTransport{}
	client := newTestClient(t, transport)

	client.Close()
	assert.Equal(t, 1, transport.closed, "idle connections closed")

	_, err := client.UploadSoundscape(testTimestamp, testSoundscape())
	require.ErrorContains(t, err, "request refused")
}
