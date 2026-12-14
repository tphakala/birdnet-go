package weather

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/jarcoal/httpmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
)

func TestWundergroundProvider_FetchWeather_Success(t *testing.T) {
	setupHTTPMock(t)

	registerWundergroundResponder(t, http.StatusOK, wundergroundSuccessResponse())

	provider := NewWundergroundProvider(nil)
	settings := createTestSettings(t, "wunderground")

	data, err := provider.FetchWeather(t.Context(), settings)

	require.NoError(t, err)
	assertWeatherDataBasics(t, data)

	// Verify parsed values match expected (metric units)
	assert.True(t, time.Date(2026, 1, 13, 12, 0, 0, 0, time.UTC).Equal(data.Time), "time must come from obsTimeUtc, got %v", data.Time)
	assert.InDelta(t, 15.0, data.Temperature.Current, 0.1)
	assert.InDelta(t, 2.5, data.Wind.Speed, 0.01) // 9 km/h in m/s
	assert.Equal(t, 270, data.Wind.Deg)
	assert.Equal(t, 1013, data.Pressure)
	assert.Equal(t, 55, data.Humidity)

	// Verify location from API response
	assert.InDelta(t, 60.1699, data.Location.Latitude, 0.001)
	assert.InDelta(t, 24.9384, data.Location.Longitude, 0.001)
	assert.Equal(t, "FI", data.Location.Country)
	assert.Equal(t, "Test Location", data.Location.City)
}

// TestWundergroundProvider_FetchWeather_AlwaysRequestsMetricUnits pins that the
// request asks for metric units even when the user configured imperial ("e"),
// because the response mapping assumes metric values. Regression test for #2662.
func TestWundergroundProvider_FetchWeather_AlwaysRequestsMetricUnits(t *testing.T) {
	setupHTTPMock(t)

	var gotUnits string
	httpmock.RegisterResponder("GET", wundergroundURLPattern,
		func(req *http.Request) (*http.Response, error) {
			gotUnits = req.URL.Query().Get("units")
			return httpmock.NewStringResponse(http.StatusOK, wundergroundSuccessResponse()), nil
		})

	provider := NewWundergroundProvider(nil)
	settings := createTestSettings(t, "wunderground", func(s *conf.Settings) {
		s.Realtime.Weather.Wunderground.Units = "e" // User configured imperial
	})

	_, err := provider.FetchWeather(t.Context(), settings)

	require.NoError(t, err)
	assert.Equal(t, "m", gotUnits, "the request must ask for metric units")
}

func TestWundergroundProvider_FetchWeather_NoAPIKey(t *testing.T) {
	provider := NewWundergroundProvider(nil)
	settings := createTestSettings(t, "wunderground", func(s *conf.Settings) {
		s.Realtime.Weather.Wunderground.APIKey = ""
	})

	data, err := provider.FetchWeather(t.Context(), settings)

	require.Error(t, err)
	assert.Nil(t, data)
	assert.Contains(t, err.Error(), "not configured")
}

func TestWundergroundProvider_FetchWeather_HTTPError(t *testing.T) {
	setupHTTPMock(t)

	tests := []struct {
		name       string
		statusCode int
		body       string
		wantMsg    string
	}{
		{
			name:       "station_not_found",
			statusCode: http.StatusNotFound,
			body:       wundergroundTestErrorResponse("CDN-0002", "Station not found"),
			wantMsg:    "invalid station ID",
		},
		{
			name:       "rate_limit",
			statusCode: http.StatusTooManyRequests,
			body:       wundergroundTestErrorResponse("CDN-0004", "Rate limit exceeded"),
			wantMsg:    "rate limit exceeded",
		},
		{
			name:       "internal_server_error",
			statusCode: http.StatusInternalServerError,
			body:       `{"error": "internal server error"}`,
			wantMsg:    "temporarily unavailable",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			httpmock.Reset()
			registerWundergroundResponder(t, tt.statusCode, tt.body)

			provider := NewWundergroundProvider(nil)
			settings := createTestSettings(t, "wunderground")

			data, err := provider.FetchWeather(t.Context(), settings)

			require.Error(t, err)
			assert.Nil(t, data)
			assert.Contains(t, err.Error(), tt.wantMsg)
		})
	}
}

func TestWundergroundProvider_FetchWeather_InvalidJSON(t *testing.T) {
	setupHTTPMock(t)

	registerWundergroundResponder(t, http.StatusOK, `{invalid json`)

	provider := NewWundergroundProvider(nil)
	settings := createTestSettings(t, "wunderground")

	data, err := provider.FetchWeather(t.Context(), settings)

	require.Error(t, err)
	assert.Nil(t, data)
}

func TestWundergroundProvider_FetchWeather_EmptyObservations(t *testing.T) {
	setupHTTPMock(t)

	emptyResponse := `{"observations": []}`
	registerWundergroundResponder(t, http.StatusOK, emptyResponse)

	provider := NewWundergroundProvider(nil)
	settings := createTestSettings(t, "wunderground")

	data, err := provider.FetchWeather(t.Context(), settings)

	require.Error(t, err)
	assert.Nil(t, data)
	assert.Contains(t, err.Error(), "no observations")
}

func TestInferWundergroundIcon(t *testing.T) {
	tests := []struct {
		name           string
		tempC          float64
		precipMM       float64
		humidity       float64
		solarRadiation float64
		windGustMS     float64
		expected       IconCode
	}{
		{
			name:           "thunderstorm", // both above their thresholds
			tempC:          20.0,
			precipMM:       10.1,
			humidity:       80.0,
			solarRadiation: 100.0,
			windGustMS:     15.1,
			expected:       IconThunderstorm,
		},
		{
			name:           "precip_at_threshold_is_rain", // precipitation must exceed ThunderstormPrecipMM
			tempC:          20.0,
			precipMM:       10.0,
			humidity:       80.0,
			solarRadiation: 100.0,
			windGustMS:     15.1,
			expected:       IconRain,
		},
		{
			name:           "gust_at_threshold_is_rain", // gust must exceed ThunderstormGustMS
			tempC:          20.0,
			precipMM:       10.1,
			humidity:       80.0,
			solarRadiation: 100.0,
			windGustMS:     15.0,
			expected:       IconRain,
		},
		{
			name:           "snow_just_below_freezing",
			tempC:          -0.1,
			precipMM:       5.0,
			humidity:       80.0,
			solarRadiation: 100.0,
			windGustMS:     5.0,
			expected:       IconSnow,
		},
		{
			name:           "rain_at_freezing_point", // snow only below FreezingPointC
			tempC:          0.0,
			precipMM:       5.0,
			humidity:       80.0,
			solarRadiation: 100.0,
			windGustMS:     5.0,
			expected:       IconRain,
		},
		{
			name:           "fog", // just inside both fog thresholds
			tempC:          4.9,
			precipMM:       0.0,
			humidity:       90.1,
			solarRadiation: 100.0,
			windGustMS:     2.0,
			expected:       IconFog,
		},
		{
			name:           "humidity_at_fog_threshold_not_fog", // humidity must exceed FogHumidityPercent
			tempC:          4.9,
			precipMM:       0.0,
			humidity:       90.0,
			solarRadiation: 100.0,
			windGustMS:     2.0,
			expected:       IconCloudy,
		},
		{
			name:           "temp_at_fog_threshold_not_fog", // temperature must be below FogTempThresholdC
			tempC:          5.0,
			precipMM:       0.0,
			humidity:       90.1,
			solarRadiation: 100.0,
			windGustMS:     2.0,
			expected:       IconCloudy,
		},
		{
			name:           "night_at_solar_threshold", // night: cloud cover from humidity
			tempC:          10.0,
			precipMM:       0.0,
			humidity:       70.0,
			solarRadiation: 5.0,
			windGustMS:     2.0,
			expected:       IconPartlyCloudy,
		},
		{
			name:           "day_just_above_solar_threshold", // day: cloud cover from solar radiation
			tempC:          10.0,
			precipMM:       0.0,
			humidity:       70.0,
			solarRadiation: 5.1,
			windGustMS:     2.0,
			expected:       IconCloudy,
		},
		{
			name:           "day_clear",
			tempC:          10.0,
			precipMM:       0.0,
			humidity:       70.0,
			solarRadiation: 700.0,
			windGustMS:     2.0,
			expected:       IconClearSky,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := InferWundergroundIcon(tt.tempC, tt.precipMM, tt.humidity, tt.solarRadiation, tt.windGustMS)
			assert.Equal(t, tt.expected, got, "InferWundergroundIcon returned unexpected icon")
		})
	}
}

func TestInferNightIcon(t *testing.T) {
	tests := []struct {
		name     string
		humidity float64
		expected IconCode
	}{
		{"very_high_humidity_cloudy", 90.0, IconCloudy},
		{"high_humidity_partly_cloudy", 70.0, IconPartlyCloudy},
		{"low_humidity_clear", 40.0, IconClearSky},
		{"threshold_cloudy", NightCloudyHumidityPercent, IconCloudy},
		{"threshold_partly_cloudy", NightPartlyCloudyHumidityPercent, IconPartlyCloudy},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := inferNightIcon(tt.humidity)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestInferDaytimeIcon(t *testing.T) {
	tests := []struct {
		name           string
		solarRadiation float64
		expected       IconCode
	}{
		{"high_radiation_clear", 700.0, IconClearSky},
		{"medium_radiation_partly_cloudy", 400.0, IconPartlyCloudy},
		{"low_radiation_cloudy", 100.0, IconCloudy},
		{"at_clear_threshold_partly_cloudy", DayClearSRThreshold, IconPartlyCloudy},
		{"threshold_partly_cloudy_lower", DayPartlyCloudyLowerSR, IconPartlyCloudy},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := inferDaytimeIcon(tt.solarRadiation)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestValidateWundergroundConfig(t *testing.T) {
	tests := []struct {
		name      string
		setupFunc func(*conf.Settings)
		wantErr   bool
		errMsg    string
	}{
		{
			name:      "valid_config",
			setupFunc: nil,
			wantErr:   false,
		},
		{
			name: "missing_api_key",
			setupFunc: func(s *conf.Settings) {
				s.Realtime.Weather.Wunderground.APIKey = ""
			},
			wantErr: true,
			errMsg:  "not configured",
		},
		{
			name: "missing_station_id",
			setupFunc: func(s *conf.Settings) {
				s.Realtime.Weather.Wunderground.StationID = ""
			},
			wantErr: true,
			errMsg:  "not configured",
		},
		{
			name: "invalid_station_id_format",
			setupFunc: func(s *conf.Settings) {
				s.Realtime.Weather.Wunderground.StationID = "invalid!@#"
			},
			wantErr: true,
			errMsg:  "invalid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := createTestSettings(t, "wunderground")
			if tt.setupFunc != nil {
				tt.setupFunc(settings)
			}

			cfg, err := validateWundergroundConfig(settings)

			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
				assert.Nil(t, cfg)
			} else {
				require.NoError(t, err)
				require.NotNil(t, cfg)
			}
		})
	}
}

// TestCalculateFeelsLike guards every branch of the feels-like selection logic,
// including the NaN guards that prevent a bogus heat-index/wind-chill reading
// from replacing the actual temperature. All values are metric (Celsius, m/s).
func TestCalculateFeelsLike(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		m    weatherMeasurements
		want float64
	}{
		{
			name: "hot uses heat index",
			m:    weatherMeasurements{temp: 30, heatIndex: 33},
			want: 33,
		},
		{
			name: "hot but non-positive heat index falls back to temp",
			m:    weatherMeasurements{temp: 30, heatIndex: 0},
			want: 30,
		},
		{
			name: "hot but NaN heat index falls back to temp",
			m:    weatherMeasurements{temp: 30, heatIndex: math.NaN()},
			want: 30,
		},
		{
			name: "hot boundary at threshold uses heat index",
			m:    weatherMeasurements{temp: MetricHotTempC, heatIndex: 29},
			want: 29,
		},
		{
			name: "cold and windy uses wind chill",
			m:    weatherMeasurements{temp: 5, windSpeed: 2.0, windChill: 2.0},
			want: 2.0,
		},
		{
			name: "cold but calm falls back to temp",
			m:    weatherMeasurements{temp: 5, windSpeed: 1.0, windChill: 2.0},
			want: 5,
		},
		{
			name: "cold and windy but NaN wind chill falls back to temp",
			m:    weatherMeasurements{temp: 5, windSpeed: 2.0, windChill: math.NaN()},
			want: 5,
		},
		{
			name: "cold boundary at threshold uses wind chill",
			m:    weatherMeasurements{temp: MetricColdTempC, windSpeed: 2.0, windChill: 8.0},
			want: 8.0,
		},
		{
			name: "moderate temperature uses raw temp",
			m:    weatherMeasurements{temp: 20, heatIndex: 99, windChill: -99},
			want: 20,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := calculateFeelsLike(tt.m)
			assert.InDelta(t, tt.want, got, 0.001)
		})
	}
}

// TestHandleWundergroundRequestError_CancellationIsBenign guards that a parent
// context cancellation (shutdown) surfaces as raw context.Canceled so
// fetchAndSave treats it as benign, while a per-request deadline stays a real
// categorized timeout failure. Wunderground keeps its own one-shot request path,
// so this must match the shared executeWeatherRequest cancellation behavior.
func TestHandleWundergroundRequestError_CancellationIsBenign(t *testing.T) {
	t.Parallel()

	t.Run("parent cancellation is benign", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		// net/http returns a *url.Error embedding the request URL on cancellation.
		transportErr := &url.Error{Op: "Get", URL: "https://api.weather.com/v2/pws/observations/current?apiKey=secret", Err: context.Canceled}

		got := handleWundergroundRequestError(ctx, transportErr)

		require.ErrorIs(t, got, context.Canceled, "cancellation must surface as context.Canceled so fetchAndSave skips backoff")
		assert.Equal(t, context.Canceled, got, "cancellation must be returned unwrapped, not as a categorized weather error")
	})

	t.Run("deadline is a real timeout failure", func(t *testing.T) {
		t.Parallel()
		// A context whose deadline is already in the past reports DeadlineExceeded.
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Hour))
		defer cancel()
		transportErr := &url.Error{Op: "Get", URL: "https://api.weather.com/v2/pws/observations/current?apiKey=secret", Err: context.DeadlineExceeded}

		got := handleWundergroundRequestError(ctx, transportErr)

		require.Error(t, got)
		require.NotErrorIs(t, got, context.Canceled, "a deadline must NOT be treated as a benign cancellation")
		var ee *errors.EnhancedError
		require.ErrorAs(t, got, &ee)
		assert.Equal(t, string(errors.CategoryTimeout), ee.GetCategory(), "a deadline must classify as a timeout failure")
		assert.NotContains(t, got.Error(), "secret", "the API key must be scrubbed from the wrapped error")
	})
}
