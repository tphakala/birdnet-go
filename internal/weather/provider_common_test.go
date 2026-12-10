package weather

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/branding"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
)

func TestFahrenheitToCelsius(t *testing.T) {
	tests := []struct {
		name       string
		fahrenheit float64
		wantC      float64
	}{
		{
			name:       "freezing point",
			fahrenheit: 32.0,
			wantC:      0.0,
		},
		{
			name:       "boiling point",
			fahrenheit: 212.0,
			wantC:      100.0,
		},
		{
			name:       "room temperature",
			fahrenheit: 68.0,
			wantC:      20.0,
		},
		{
			name:       "body temperature",
			fahrenheit: 98.6,
			wantC:      37.0,
		},
		{
			name:       "negative fahrenheit",
			fahrenheit: -40.0,
			wantC:      -40.0, // -40 is same in both scales
		},
		{
			name:       "absolute zero fahrenheit",
			fahrenheit: -459.67,
			wantC:      -273.15,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FahrenheitToCelsius(tt.fahrenheit)
			assert.InDelta(t, tt.wantC, got, 0.01, "FahrenheitToCelsius(%v) = %v, want %v", tt.fahrenheit, got, tt.wantC)
		})
	}
}

func TestKelvinToCelsius(t *testing.T) {
	tests := []struct {
		name   string
		kelvin float64
		wantC  float64
	}{
		{
			name:   "absolute zero",
			kelvin: 0.0,
			wantC:  -273.15,
		},
		{
			name:   "freezing point of water",
			kelvin: 273.15,
			wantC:  0.0,
		},
		{
			name:   "boiling point of water",
			kelvin: 373.15,
			wantC:  100.0,
		},
		{
			name:   "room temperature",
			kelvin: 293.15,
			wantC:  20.0,
		},
		{
			name:   "typical summer day",
			kelvin: 298.15,
			wantC:  25.0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := KelvinToCelsius(tt.kelvin)
			assert.InDelta(t, tt.wantC, got, 0.001, "KelvinToCelsius(%v) = %v, want %v", tt.kelvin, got, tt.wantC)
		})
	}
}

func TestUserAgent(t *testing.T) {
	ua := UserAgent()
	assert.NotEmpty(t, ua)
	// Assert against the resolved branding values rather than a hardcoded
	// upstream literal, so the test holds for branded builds/overrides too.
	assert.Contains(t, ua, branding.Name())
	assert.Contains(t, ua, branding.RepoURL())
}

// TestBuildProviderURL_RejectsMalformedEndpoint guards against a misconfigured
// custom endpoint: one without a scheme (url.Parse accepts it as a relative
// path), with a scheme but no host, or with a non-http(s) scheme. Without the
// check the request later fails with an opaque "unsupported protocol scheme";
// each provider's URL builder must reject it up front with a configuration
// error instead.
func TestBuildProviderURL_RejectsMalformedEndpoint(t *testing.T) {
	openWeather := func(t *testing.T, endpoint string) error {
		t.Helper()
		settings := createTestSettings(t, "openweather", func(s *conf.Settings) {
			s.Realtime.Weather.OpenWeather.Endpoint = endpoint
		})
		_, err := buildOpenWeatherURL(settings, "test-key")
		return err
	}
	pirateWeather := func(t *testing.T, endpoint string) error {
		t.Helper()
		settings := createTestSettings(t, pirateWeatherProviderName, func(s *conf.Settings) {
			s.Realtime.Weather.PirateWeather.Endpoint = endpoint
		})
		_, err := buildPirateWeatherURL(settings, "test-key")
		return err
	}
	wunderground := func(t *testing.T, endpoint string) error {
		t.Helper()
		_, err := buildWundergroundURL(&wundergroundConfig{
			apiKey:    "test-api-key",
			stationID: "KTEST123",
			endpoint:  endpoint,
		})
		return err
	}

	tests := []struct {
		name     string
		build    func(t *testing.T, endpoint string) error
		endpoint string
	}{
		{"openweather/no_scheme", openWeather, "api.custom.example"},
		{"openweather/scheme_without_host", openWeather, "https://"},
		{"openweather/non_http_scheme", openWeather, "ftp://api.custom.example"},
		{"pirateweather/no_scheme", pirateWeather, "api.custom.example"},
		{"wunderground/no_scheme", wunderground, "api.custom.example"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.build(t, tt.endpoint)

			require.Error(t, err)
			var ee *errors.EnhancedError
			require.ErrorAs(t, err, &ee)
			assert.Equal(t, string(errors.CategoryConfiguration), ee.GetCategory(),
				"a malformed endpoint must classify as a configuration error")
		})
	}
}
