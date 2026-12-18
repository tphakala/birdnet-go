package weather

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"testing"
	"time"

	"github.com/jarcoal/httpmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestYrNoProvider_FetchWeather_Success(t *testing.T) {
	setupHTTPMock(t)

	registerYrNoResponder(t, http.StatusOK, yrNoSuccessResponse(), nil)

	provider := NewYrNoProvider(nil)
	settings := createTestSettings(t, "yrno")

	data, err := provider.FetchWeather(t.Context(), settings)

	require.NoError(t, err)
	assertWeatherDataBasics(t, data)

	// Verify parsed values match expected
	assert.True(t, time.Date(2026, 1, 13, 12, 0, 0, 0, time.UTC).Equal(data.Time), "time must come from the first timeseries entry, got %v", data.Time)
	assert.InDelta(t, 15.4, data.Temperature.Current, 0.01)
	assert.InDelta(t, 3.4, data.Wind.Speed, 0.01)
	assert.Equal(t, 220, data.Wind.Deg)
	assert.InDelta(t, 5.8, data.Wind.Gust, 0.01)
	assert.Equal(t, 1012, data.Pressure)
	assert.Equal(t, 62, data.Humidity)
	assert.Equal(t, 45, data.Clouds)
	assert.InDelta(t, 0.0, data.Precipitation.Amount, 0.001)

	// Verify location comes from settings
	assert.InDelta(t, 60.1699, data.Location.Latitude, 0.001)
	assert.InDelta(t, 24.9384, data.Location.Longitude, 0.001)

	// Verify icon mapping
	assert.Equal(t, string(IconPartlyCloudy), data.Icon)
}

func TestYrNoProvider_FetchWeather_NotModified(t *testing.T) {
	setupHTTPMock(t)

	// First request returns data with Last-Modified header
	httpmock.RegisterResponder("GET", `=~^https://api\.met\.no/weatherapi/locationforecast/2\.0/complete`,
		func(req *http.Request) (*http.Response, error) {
			// Check if this is a conditional request
			if req.Header.Get("If-Modified-Since") != "" {
				return httpmock.NewStringResponse(http.StatusNotModified, ""), nil
			}
			resp := httpmock.NewStringResponse(http.StatusOK, yrNoSuccessResponse())
			resp.Header.Set("Last-Modified", "Mon, 13 Jan 2026 10:00:00 GMT")
			return resp, nil
		})

	provider := NewYrNoProvider(nil)
	settings := createTestSettings(t, "yrno")

	// First fetch should succeed
	data, err := provider.FetchWeather(t.Context(), settings)
	require.NoError(t, err)
	require.NotNil(t, data)

	// Second fetch should return ErrWeatherDataNotModified
	data2, err := provider.FetchWeather(t.Context(), settings)
	require.Error(t, err)
	assert.Nil(t, data2)
	assert.ErrorIs(t, err, ErrWeatherDataNotModified)
}

func TestYrNoProvider_FetchWeather_InvalidJSON(t *testing.T) {
	setupHTTPMock(t)

	registerYrNoResponder(t, http.StatusOK, `{invalid json`, nil)

	provider := NewYrNoProvider(nil)
	settings := createTestSettings(t, "yrno")

	data, err := provider.FetchWeather(t.Context(), settings)

	require.Error(t, err)
	assert.Nil(t, data)
}

func TestYrNoProvider_FetchWeather_EmptyTimeseries(t *testing.T) {
	setupHTTPMock(t)

	emptyResponse := `{
  "type": "Feature",
  "properties": {
    "timeseries": []
  }
}`
	registerYrNoResponder(t, http.StatusOK, emptyResponse, nil)

	provider := NewYrNoProvider(nil)
	settings := createTestSettings(t, "yrno")

	data, err := provider.FetchWeather(t.Context(), settings)

	require.Error(t, err)
	assert.Nil(t, data)
	assert.Contains(t, err.Error(), "no weather data")
}

// TestYrNoProvider_FetchWeather_RealGzip guards the gzip decode path in
// readYrNoResponseBody by serving an actually gzip-compressed body with
// Content-Encoding: gzip. The provider sets Accept-Encoding: gzip itself, which
// disables the transport's automatic decompression, so the provider must
// decode the body by hand.
func TestYrNoProvider_FetchWeather_RealGzip(t *testing.T) {
	setupHTTPMock(t)

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, err := gz.Write([]byte(yrNoSuccessResponse()))
	require.NoError(t, err)
	require.NoError(t, gz.Close())
	gzippedBody := buf.Bytes()

	httpmock.RegisterResponder("GET", `=~^https://api\.met\.no/weatherapi/locationforecast/2\.0/complete`,
		func(_ *http.Request) (*http.Response, error) {
			resp := httpmock.NewBytesResponse(http.StatusOK, gzippedBody)
			resp.Header.Set("Content-Encoding", "gzip")
			resp.Header.Set("Content-Type", "application/json")
			return resp, nil
		})

	provider := NewYrNoProvider(nil)
	settings := createTestSettings(t, "yrno")

	data, err := provider.FetchWeather(t.Context(), settings)

	require.NoError(t, err)
	require.NotNil(t, data)
	// Confirm the gzip body decoded and parsed into real values.
	assert.InDelta(t, 15.4, data.Temperature.Current, 0.01)
	assert.Equal(t, 62, data.Humidity)
}

func TestTruncateBodyPreview(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "short_string",
			input:    "Hello, World!",
			expected: "Hello, World!",
		},
		{
			name:     "exactly_max_size",
			input:    string(make([]byte, maxBodyPreviewSize)),
			expected: string(make([]byte, maxBodyPreviewSize)),
		},
		{
			name:     "longer_than_max",
			input:    string(make([]byte, maxBodyPreviewSize+100)),
			expected: string(make([]byte, maxBodyPreviewSize)) + "... (truncated)",
		},
		{
			name:     "empty_string",
			input:    "",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := truncateBodyPreview(tt.input)
			assert.Equal(t, tt.expected, got)
		})
	}
}
