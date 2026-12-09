package weather

import (
	"net/http"
	"net/url"
	"testing"
	"testing/synctest"

	"github.com/jarcoal/httpmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger/logtest"
)

// sentinelAPIKey is a recognizable, non-secret token used to prove that a
// configured API key never reaches logs or wrapped errors. It uses only
// URL-safe characters so it survives URL building unescaped, making any leak
// trivially detectable with a substring check.
const sentinelAPIKey = "SENTINELKEY0123456789DONOTLEAK"

// TestFetchWeather_TransportErrorDoesNotLeakSecrets is a regression guard for
// the API-key and coordinate leaks on the shared transport-failure path.
// net/http wraps a transport failure in a *url.Error whose Error() embeds the
// request URL with the API key (OpenWeather query, Pirate Weather path) and
// the coordinates. The provider must scrub that error before logging it and
// before returning it, or the secrets reach weather.go's plain logger.Error,
// the application logs and uploaded support dumps. Rows run in a synctest
// bubble so the retry backoff is virtual.
func TestFetchWeather_TransportErrorDoesNotLeakSecrets(t *testing.T) {
	setupHTTPMock(t) // outside the bubbles: httpmock swaps http.DefaultTransport globally

	// createTestSettings places the station in Helsinki (60.1699, 24.9384);
	// providers format the coordinates with %.3f.
	coords := []string{"60.170", "24.938"}

	tests := []struct {
		provider    string
		newProvider func() Provider
		secrets     []string
	}{
		{
			provider:    "openweather",
			newProvider: func() Provider { return NewOpenWeatherProvider(nil) },
			secrets:     append([]string{sentinelAPIKey}, coords...),
		},
		{
			provider:    "yrno",
			newProvider: func() Provider { return NewYrNoProvider(nil) },
			secrets:     coords,
		},
		{
			provider:    "pirateweather",
			newProvider: func() Provider { return NewPirateWeatherProvider(nil) },
			secrets:     append([]string{sentinelAPIKey}, coords...),
		},
	}

	for _, tt := range tests {
		t.Run(tt.provider, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				httpmock.Reset()
				logs := logtest.CaptureBuffer(t)
				// Force every attempt's client.Do to fail at the transport layer so
				// the provider exercises its failure-log and error-wrap paths.
				httpmock.RegisterNoResponder(httpmock.NewErrorResponder(errors.NewStd("simulated transport failure")))

				settings := createTestSettings(t, tt.provider, func(s *conf.Settings) {
					s.Realtime.Weather.OpenWeather.APIKey = sentinelAPIKey
					s.Realtime.Weather.PirateWeather.APIKey = sentinelAPIKey
				})

				data, err := tt.newProvider().FetchWeather(t.Context(), settings)

				require.Error(t, err)
				assert.Nil(t, data)
				for _, secret := range tt.secrets {
					assert.NotContains(t, err.Error(), secret, "returned error must not embed %q", secret)
					assert.NotContains(t, logs.String(), secret, "logs must not embed %q", secret)
				}
				// Requiring the log line makes a future rename fail here instead of
				// silently weakening the guard.
				assert.Contains(t, logs.String(), "HTTP request failed", "expected a transport-failure log line to assert against")
			})
		})
	}
}

// TestWundergroundProvider_TransportError_DoesNotLeakAPIKey is a regression
// guard for the Wunderground transport-failure path. The raw *url.Error carries
// the apiKey query parameter; the wrapped error returned upstream must be
// scrubbed so a plain logger.Error in weather.go cannot leak it.
func TestWundergroundProvider_TransportError_DoesNotLeakAPIKey(t *testing.T) {
	setupHTTPMock(t)
	logs := logtest.CaptureBuffer(t)

	httpmock.RegisterResponder("GET", `=~^https://api\.weather\.com/v2/pws/observations/current`,
		httpmock.NewErrorResponder(errors.NewStd("simulated transport failure")))

	provider := NewWundergroundProvider(nil)
	settings := createTestSettings(t, "wunderground", func(s *conf.Settings) {
		s.Realtime.Weather.Wunderground.APIKey = sentinelAPIKey
	})

	data, err := provider.FetchWeather(t.Context(), settings)

	require.Error(t, err)
	assert.Nil(t, data)
	assert.NotContains(t, err.Error(), sentinelAPIKey, "returned error must not embed the API key")
	assert.NotContains(t, logs.String(), sentinelAPIKey, "logs must not embed the API key")
}

// TestMaskURLForLog_FailsClosedOnParseError verifies that maskURLForLog never
// returns the raw URL when url.Parse fails. The raw URL embeds the API key and
// the coordinates, so returning it on a parse error would leak both at the Info
// log that masks the fetch URL.
func TestMaskURLForLog_FailsClosedOnParseError(t *testing.T) {
	// A raw DEL control character (0x7f) makes url.Parse fail.
	rawURL := "https://api.example.com/path\x7f?appid=" + sentinelAPIKey + "&lat=60.170&lon=24.938"

	got := maskURLForLog(rawURL)

	assert.NotContains(t, got, sentinelAPIKey, "a parse failure must not return the raw URL with the key")
	assert.NotContains(t, got, "60.170", "a parse failure must not return the raw URL with coordinates")
	assert.Equal(t, maskedURLOnError, got, "a parse failure must return the fail-closed placeholder")
}

// TestBuildOpenWeatherURL_EscapesAPIKey verifies the OpenWeather request URL is
// built with url.Values so a key containing characters that require escaping
// produces a well-formed URL rather than the malformed string fmt.Sprintf would
// emit (which http.NewRequest rejects, leaking the raw key in the *url.Error).
func TestBuildOpenWeatherURL_EscapesAPIKey(t *testing.T) {
	settings := createTestSettings(t, "openweather")
	keyWithSpecials := "key with spaces&appid=injected/+"

	rawURL, err := buildOpenWeatherURL(settings, keyWithSpecials)
	require.NoError(t, err)

	// The built URL must be well-formed (this is what fmt.Sprintf failed to guarantee).
	parsed, parseErr := url.Parse(rawURL)
	require.NoError(t, parseErr, "built URL must be parseable")

	// The raw key must be escaped, not embedded verbatim.
	assert.NotContains(t, rawURL, keyWithSpecials, "the API key must be escaped in the query string")

	// Round-trip: decoding the query yields the original key, and only one appid.
	assert.Equal(t, keyWithSpecials, parsed.Query().Get("appid"), "appid must round-trip through escaping")

	// maskURLForLog must mask the (now valid) URL rather than falling back to the
	// parse-failure placeholder.
	masked := maskURLForLog(rawURL)
	assert.NotEqual(t, maskedURLOnError, masked, "a well-formed URL must not hit the fail-closed path")
	assert.NotContains(t, masked, "key with spaces", "the masked URL must not reveal the key")
}

// TestBuildOpenWeatherURL_EmptyEndpointFallsBackToDefault verifies that an empty
// or whitespace-only configured endpoint falls back to the default base URL,
// mirroring validateWundergroundConfig. Without the fallback, url.Parse("")
// succeeds and the builder returns a relative URL (starting with "?") that
// http.NewRequest cannot use.
func TestBuildOpenWeatherURL_EmptyEndpointFallsBackToDefault(t *testing.T) {
	tests := []struct {
		name     string
		endpoint string
	}{
		{"empty", ""},
		{"whitespace_only", "   "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := createTestSettings(t, "openweather", func(s *conf.Settings) {
				s.Realtime.Weather.OpenWeather.Endpoint = tt.endpoint
			})

			rawURL, err := buildOpenWeatherURL(settings, "test-key")
			require.NoError(t, err)

			parsed, parseErr := url.Parse(rawURL)
			require.NoError(t, parseErr)
			assert.Equal(t, "https", parsed.Scheme, "must produce an absolute URL, not a relative one")
			assert.Equal(t, "api.openweathermap.org", parsed.Host)
		})
	}
}

// TestOpenWeatherProvider_HTTP401_AuthFailed guards the sentinel classification
// that drives the auth-disable and backoff logic: a 401 from OpenWeather must
// map to ErrWeatherAuthFailed, mirroring the Wunderground 401 guard.
func TestOpenWeatherProvider_HTTP401_AuthFailed(t *testing.T) {
	setupHTTPMock(t)

	registerOpenWeatherResponder(t, http.StatusUnauthorized, `{"cod": 401, "message": "Invalid API key"}`)

	provider := NewOpenWeatherProvider(nil)
	settings := createTestSettings(t, "openweather")

	data, err := provider.FetchWeather(t.Context(), settings)

	require.Error(t, err)
	assert.Nil(t, data)
	assert.ErrorIs(t, err, ErrWeatherAuthFailed, "HTTP 401 must classify as the auth-failed sentinel")
}
