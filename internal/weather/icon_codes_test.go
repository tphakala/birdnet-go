package weather

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGetStandardIconCode_YrNo(t *testing.T) {
	tests := []struct {
		name     string
		code     string
		expected IconCode
	}{
		// Clear sky variants
		{"clearsky_day", "clearsky_day", IconClearSky},
		{"clearsky_night", "clearsky_night", IconClearSky},
		{"clearsky_polartwilight", "clearsky_polartwilight", IconClearSky},

		// Fair weather variants
		{"fair_day", "fair_day", IconFair},
		{"fair_night", "fair_night", IconFair},

		// Partly cloudy variants
		{"partlycloudy_day", "partlycloudy_day", IconPartlyCloudy},
		{"partlycloudy_night", "partlycloudy_night", IconPartlyCloudy},

		// Cloudy
		{"cloudy", "cloudy", IconCloudy},

		// Fog
		{"fog", "fog", IconFog},

		// Rain showers
		{"lightrainshowers_day", "lightrainshowers_day", IconRainShowers},
		{"rainshowers_day", "rainshowers_day", IconRainShowers},
		{"heavyrainshowers_day", "heavyrainshowers_day", IconRainShowers},

		// Rain
		{"lightrain", "lightrain", IconRain},
		{"rain", "rain", IconRain},
		{"heavyrain", "heavyrain", IconRain},

		// Thunderstorms
		{"lightrainshowersandthunder_day", "lightrainshowersandthunder_day", IconThunderstorm},
		{"rainandthunder", "rainandthunder", IconThunderstorm},
		{"heavyrainandthunder", "heavyrainandthunder", IconThunderstorm},

		// Sleet
		{"lightsleet", "lightsleet", IconSleet},
		{"sleet", "sleet", IconSleet},
		{"heavysleet", "heavysleet", IconSleet},
		{"sleetshowers_day", "sleetshowers_day", IconSleet},

		// Snow
		{"lightsnow", "lightsnow", IconSnow},
		{"snow", "snow", IconSnow},
		{"heavysnow", "heavysnow", IconSnow},
		{"snowshowers_day", "snowshowers_day", IconSnow},

		// Thunder with sleet/snow (mapped to thunderstorm)
		{"sleetandthunder", "sleetandthunder", IconThunderstorm},
		{"snowandthunder", "snowandthunder", IconThunderstorm},

		// Yr.no typos (with extra 's')
		{"lightssleetshowersandthunder_day", "lightssleetshowersandthunder_day", IconThunderstorm},
		{"lightssnowshowersandthunder_day", "lightssnowshowersandthunder_day", IconThunderstorm},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := GetStandardIconCode(tt.code, "yrno")
			assert.Equal(t, tt.expected, got, "GetStandardIconCode(%q, yrno) = %v, want %v", tt.code, got, tt.expected)
		})
	}
}

func TestGetStandardIconCode_OpenWeather(t *testing.T) {
	tests := []struct {
		name     string
		code     string
		expected IconCode
	}{
		// Clear sky
		{"clear_day", "01d", IconClearSky},
		{"clear_night", "01n", IconClearSky},

		// Few clouds (fair)
		{"few_clouds_day", "02d", IconFair},
		{"few_clouds_night", "02n", IconFair},

		// Scattered clouds (partly cloudy)
		{"scattered_clouds_day", "03d", IconPartlyCloudy},
		{"scattered_clouds_night", "03n", IconPartlyCloudy},

		// Broken clouds (cloudy)
		{"broken_clouds_day", "04d", IconCloudy},
		{"broken_clouds_night", "04n", IconCloudy},

		// Shower rain
		{"shower_rain_day", "09d", IconRainShowers},
		{"shower_rain_night", "09n", IconRainShowers},

		// Rain
		{"rain_day", "10d", IconRain},
		{"rain_night", "10n", IconRain},

		// Thunderstorm
		{"thunderstorm_day", "11d", IconThunderstorm},
		{"thunderstorm_night", "11n", IconThunderstorm},

		// Snow
		{"snow_day", "13d", IconSnow},
		{"snow_night", "13n", IconSnow},

		// Mist/Fog
		{"mist_day", "50d", IconFog},
		{"mist_night", "50n", IconFog},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := GetStandardIconCode(tt.code, "openweather")
			assert.Equal(t, tt.expected, got, "GetStandardIconCode(%q, openweather) = %v, want %v", tt.code, got, tt.expected)
		})
	}
}

func TestGetStandardIconCode_UnknownCode(t *testing.T) {
	tests := []struct {
		name     string
		code     string
		provider string
	}{
		{"unknown_yrno_code", "nonexistent_weather", "yrno"},
		{"unknown_openweather_code", "99x", "openweather"},
		{"unknown_provider", "01d", "unknown_provider"},
		{"empty_code_yrno", "", "yrno"},
		{"empty_code_openweather", "", "openweather"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := GetStandardIconCode(tt.code, tt.provider)
			assert.Equal(t, IconUnknown, got, "Unknown code should return IconUnknown")
		})
	}
}

// TestIconCode_ValuesMatchStoredAndFrontendCodes pins the icon code strings.
// They are persisted as HourlyWeather.WeatherIcon. The frontend keys
// WEATHER_ICON_MAP (frontend/src/lib/utils/weather.ts) on the numeric codes
// and handles a stored "unknown" separately in getEffectiveWeatherCode, so
// changing one is a breaking change, not a refactor.
func TestIconCode_ValuesMatchStoredAndFrontendCodes(t *testing.T) {
	tests := []struct {
		code IconCode
		want string
	}{
		{IconClearSky, "01"},
		{IconFair, "02"},
		{IconPartlyCloudy, "03"},
		{IconCloudy, "04"},
		{IconRainShowers, "09"},
		{IconRain, "10"},
		{IconThunderstorm, "11"},
		{IconSleet, "12"},
		{IconSnow, "13"},
		{IconFog, "50"},
		{IconUnknown, "unknown"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, string(tt.code))
	}
}

// TestProviderIconMaps_MapToKnownIconCodes checks every provider mapping: each
// value must be a standardized icon code with a description, never
// IconUnknown, so a typo or a new code that the frontend cannot show fails
// here.
func TestProviderIconMaps_MapToKnownIconCodes(t *testing.T) {
	maps := map[string]map[string]IconCode{
		"YrNoSymbolToIcon":    YrNoSymbolToIcon,
		"OpenWeatherToIcon":   OpenWeatherToIcon,
		"PirateWeatherToIcon": PirateWeatherToIcon,
	}
	for mapName, m := range maps {
		for key, icon := range m {
			_, ok := IconDescription[icon]
			assert.Truef(t, ok, "%s[%q] = %q is not a known icon code", mapName, key, icon)
			assert.NotEqualf(t, IconUnknown, icon, "%s[%q] maps to IconUnknown", mapName, key)
		}
	}
}

func TestGetIconDescription(t *testing.T) {
	tests := []struct {
		name     string
		code     IconCode
		expected string
	}{
		{"clear_sky", IconClearSky, "Clear Sky"},
		{"fair", IconFair, "Fair"},
		{"partly_cloudy", IconPartlyCloudy, "Partly Cloudy"},
		{"cloudy", IconCloudy, "Cloudy"},
		{"rain_showers", IconRainShowers, "Rain Showers"},
		{"rain", IconRain, "Rain"},
		{"thunderstorm", IconThunderstorm, "Thunderstorm"},
		{"sleet", IconSleet, "Sleet"},
		{"snow", IconSnow, "Snow"},
		{"fog", IconFog, "Fog"},
		{"unknown", IconUnknown, "Unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			desc := GetIconDescription(tt.code)
			assert.Equal(t, tt.expected, desc)
		})
	}

	t.Run("nonexistent_code_returns_unknown", func(t *testing.T) {
		desc := GetIconDescription("nonexistent")
		assert.Equal(t, "Unknown", desc)
	})
}
