package weather

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
)

func TestOpenWeatherProvider_FetchWeather_Success(t *testing.T) {
	setupHTTPMock(t)

	registerOpenWeatherResponder(t, http.StatusOK, openWeatherSuccessResponse())

	provider := NewOpenWeatherProvider(nil)
	settings := createTestSettings(t, "openweather")

	data, err := provider.FetchWeather(t.Context(), settings)

	require.NoError(t, err)
	assertWeatherDataBasics(t, data)

	// Verify parsed values match expected
	assert.InDelta(t, 14.55, data.Temperature.Current, 0.01)
	assert.InDelta(t, 13.88, data.Temperature.FeelsLike, 0.01)
	assert.InDelta(t, 13.33, data.Temperature.Min, 0.01)
	assert.InDelta(t, 15.65, data.Temperature.Max, 0.01)
	assert.InDelta(t, 4.12, data.Wind.Speed, 0.01)
	assert.Equal(t, 240, data.Wind.Deg)
	assert.InDelta(t, 7.5, data.Wind.Gust, 0.01)
	assert.Equal(t, 1014, data.Pressure)
	assert.Equal(t, 72, data.Humidity)
	assert.Equal(t, 75, data.Clouds)
	assert.Equal(t, 10000, data.Visibility)

	// Verify location from API response
	assert.InDelta(t, 60.1699, data.Location.Latitude, 0.001)
	assert.InDelta(t, 24.9384, data.Location.Longitude, 0.001)
	assert.Equal(t, "FI", data.Location.Country)
	assert.Equal(t, "Helsinki", data.Location.City)

	// Verify description and icon
	assert.Equal(t, "broken clouds", data.Description)
	assert.Equal(t, string(IconCloudy), data.Icon) // 04d maps to IconCloudy
}

func TestOpenWeatherProvider_FetchWeather_NoAPIKey(t *testing.T) {
	provider := NewOpenWeatherProvider(nil)
	settings := createTestSettings(t, "openweather", func(s *conf.Settings) {
		s.Realtime.Weather.OpenWeather.APIKey = ""
	})

	data, err := provider.FetchWeather(t.Context(), settings)

	require.Error(t, err)
	assert.Nil(t, data)
	assert.Contains(t, err.Error(), "API key not configured")
}

func TestOpenWeatherProvider_FetchWeather_InvalidJSON(t *testing.T) {
	setupHTTPMock(t)

	registerOpenWeatherResponder(t, http.StatusOK, `{invalid json`)

	provider := NewOpenWeatherProvider(nil)
	settings := createTestSettings(t, "openweather")

	data, err := provider.FetchWeather(t.Context(), settings)

	require.Error(t, err)
	assert.Nil(t, data)
}

func TestOpenWeatherProvider_FetchWeather_EmptyWeatherArray(t *testing.T) {
	setupHTTPMock(t)

	// Response with empty weather array
	emptyWeatherResponse := `{
  "coord": { "lon": 24.9384, "lat": 60.1699 },
  "weather": [],
  "main": { "temp": 14.55, "feels_like": 13.88, "temp_min": 13.33, "temp_max": 15.65, "pressure": 1014, "humidity": 72 },
  "visibility": 10000,
  "wind": { "speed": 4.12, "deg": 240 },
  "clouds": { "all": 75 },
  "dt": 1736769600,
  "sys": { "country": "FI" },
  "name": "Helsinki",
  "cod": 200
}`
	registerOpenWeatherResponder(t, http.StatusOK, emptyWeatherResponse)

	provider := NewOpenWeatherProvider(nil)
	settings := createTestSettings(t, "openweather")

	data, err := provider.FetchWeather(t.Context(), settings)

	require.Error(t, err)
	assert.Nil(t, data)
	assert.Contains(t, err.Error(), "no weather conditions")
}

// =============================================================================
// OPENWEATHER RESPONSE MAPPING TESTS
// =============================================================================

// TestMapOpenWeatherResponse tests the conversion of OpenWeatherResponse to
// WeatherData directly: the unit conversions of the configured unit system and
// the time taken from the Unix timestamp.
func TestMapOpenWeatherResponse(t *testing.T) {
	// Test temperature unit conversions using table-driven tests
	tempConversionTests := []struct {
		name      string
		units     string
		temp      float64 // Input in specified units
		feelsLike float64
		tempMin   float64
		tempMax   float64
		delta     float64 // Acceptable delta for assertions
	}{
		{
			name:      "imperial_fahrenheit_to_celsius",
			units:     "imperial",
			temp:      68.0, // 20°C
			feelsLike: 64.4, // 18°C
			tempMin:   59.0, // 15°C
			tempMax:   77.0, // 25°C
			delta:     0.1,
		},
		{
			name:      "standard_kelvin_to_celsius",
			units:     "standard",
			temp:      293.15, // 20°C
			feelsLike: 291.15, // 18°C
			tempMin:   288.15, // 15°C
			tempMax:   298.15, // 25°C
			delta:     0.01,
		},
	}

	for _, tt := range tempConversionTests {
		t.Run(tt.name, func(t *testing.T) {
			settings := createTestSettings(t, "openweather", func(s *conf.Settings) {
				s.Realtime.Weather.OpenWeather.Units = tt.units
			})

			response := &OpenWeatherResponse{}
			response.Main.Temp = tt.temp
			response.Main.FeelsLike = tt.feelsLike
			response.Main.TempMin = tt.tempMin
			response.Main.TempMax = tt.tempMax
			response.Dt = 1736769600
			response.Weather = []struct {
				ID          int    `json:"id"`
				Main        string `json:"main"`
				Description string `json:"description"`
				Icon        string `json:"icon"`
			}{
				{ID: 800, Main: "Clear", Description: "clear sky", Icon: "01d"},
			}

			result := mapOpenWeatherResponse(response, settings)

			require.NotNil(t, result)

			// All conversions should result in ~20, 18, 15, 25°C
			assert.InDelta(t, 20.0, result.Temperature.Current, tt.delta)
			assert.InDelta(t, 18.0, result.Temperature.FeelsLike, tt.delta)
			assert.InDelta(t, 15.0, result.Temperature.Min, tt.delta)
			assert.InDelta(t, 25.0, result.Temperature.Max, tt.delta)
		})
	}

	t.Run("time_from_unix_timestamp", func(t *testing.T) {
		settings := createTestSettings(t, "openweather")

		response := &OpenWeatherResponse{}
		response.Dt = 1736769600 // 2025-01-13 12:00:00 UTC
		response.Weather = []struct {
			ID          int    `json:"id"`
			Main        string `json:"main"`
			Description string `json:"description"`
			Icon        string `json:"icon"`
		}{
			{ID: 800, Main: "Clear", Description: "clear sky", Icon: "01d"},
		}

		result := mapOpenWeatherResponse(response, settings)

		expectedTime := time.Unix(1736769600, 0)
		assert.True(t, result.Time.Equal(expectedTime),
			"Time should be parsed from Unix timestamp. Expected: %v, Got: %v",
			expectedTime, result.Time)
	})
}
