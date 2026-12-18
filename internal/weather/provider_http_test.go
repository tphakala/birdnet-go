package weather

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jarcoal/httpmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
)

// TestMaskURLForLog verifies that the consolidated log-redaction helper masks
// both the API key (appid/apiKey) and the location coordinates (lat/lon), while
// preserving non-sensitive query parameters. Coordinates are PII, so they must
// never reach a log sink in cleartext.
func TestMaskURLForLog(t *testing.T) {
	t.Parallel()

	const secret = "secret123"

	tests := []struct {
		name           string
		url            string
		mustNotContain []string
		mustContain    []string
	}{
		{
			name:           "openweather masks key and coordinates, keeps units",
			url:            "https://api.openweathermap.org/data/2.5/weather?lat=60.170&lon=24.938&appid=" + secret + "&units=metric&lang=en",
			mustNotContain: []string{secret, "60.170", "24.938"},
			mustContain:    []string{"api.openweathermap.org", "MASKED", "units=metric", "lang=en"},
		},
		{
			name:           "wunderground masks apiKey, keeps stationId",
			url:            "https://api.weather.com/v2/pws/observations/current?stationId=KTEST123&format=json&units=m&apiKey=" + secret + "&numericPrecision=decimal",
			mustNotContain: []string{secret},
			mustContain:    []string{"api.weather.com", "MASKED", "stationId=KTEST123", "format=json"},
		},
		{
			name:           "yrno masks bare coordinates",
			url:            "https://api.met.no/weatherapi/locationforecast/2.0/complete?lat=60.170&lon=24.938",
			mustNotContain: []string{"60.170", "24.938"},
			mustContain:    []string{"api.met.no", "MASKED"},
		},
		{
			name:        "url without query is unchanged",
			url:         "https://api.example.com/path",
			mustContain: []string{"https://api.example.com/path"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := maskURLForLog(tt.url)
			for _, s := range tt.mustNotContain {
				assert.NotContains(t, got, s, "masked URL must not leak %q", s)
			}
			for _, s := range tt.mustContain {
				assert.Contains(t, got, s, "masked URL should contain %q", s)
			}
		})
	}
}

// TestSleepWithContext verifies the context-aware retry sleep: it waits for the
// full delay when the context stays live, and returns promptly with the context
// error when cancelled, so a shutdown aborts an in-progress retry backoff.
func TestSleepWithContext(t *testing.T) {
	t.Parallel()

	t.Run("returns nil after the delay elapses", func(t *testing.T) {
		t.Parallel()
		err := sleepWithContext(t.Context(), 10*time.Millisecond)
		require.NoError(t, err)
	})

	t.Run("returns ctx error promptly when already cancelled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel() // cancel before sleeping

		start := time.Now()
		err := sleepWithContext(ctx, time.Hour)

		require.ErrorIs(t, err, context.Canceled)
		assert.Less(t, time.Since(start), time.Second, "must return promptly on cancellation, not wait the full delay")
	})
}

// TestFetchWeather_ContextCancelAbortsRequest proves the end-to-end #988
// behavior: cancelling the context aborts an in-flight provider fetch promptly
// instead of waiting out the per-request timeout or the retry budget. It points
// the provider at a real server that blocks until the request is cancelled, so
// the real transport (not httpmock) honors the cancellation and the shared
// executor returns context.Canceled.
func TestFetchWeather_ContextCancelAbortsRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // block until the client cancels the request
	}))
	defer srv.Close()

	provider := NewOpenWeatherProvider(nil)
	settings := createTestSettings(t, "openweather", func(s *conf.Settings) {
		s.Realtime.Weather.OpenWeather.Endpoint = srv.URL
	})

	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	data, err := provider.FetchWeather(ctx, settings)
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.Nil(t, data)
	require.ErrorIs(t, err, context.Canceled, "a cancelled context must surface as context.Canceled")
	assert.Less(t, elapsed, RequestTimeout, "cancel must abort the fetch promptly, not wait out the timeout or retries")
}

// reqRecordingTransport records every request it receives and fails the first
// failFirst attempts at the transport layer to force a retry.
type reqRecordingTransport struct {
	mu        sync.Mutex
	seen      []*http.Request
	failFirst int
	body      string
}

func (rt *reqRecordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.seen = append(rt.seen, req)
	n := len(rt.seen)
	rt.mu.Unlock()
	if n <= rt.failFirst {
		return nil, fmt.Errorf("simulated transport failure")
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(rt.body)),
		Header:     make(http.Header),
	}, nil
}

// TestExecuteWeatherRequest_ClonesRequestPerAttempt guards against reusing a
// single *http.Request across retries. A reused request can retain cancelled
// state from a prior attempt whose client.Timeout fired and fail the retry with
// a spurious http.ErrRequestCanceled, so the executor must send a fresh (cloned)
// request each attempt. The transport fails the first attempt and then succeeds,
// and the two recorded requests must be distinct instances. It runs in a
// synctest bubble so the retry backoff is virtual.
func TestExecuteWeatherRequest_ClonesRequestPerAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &reqRecordingTransport{failFirst: 1, body: openWeatherSuccessResponse()}
		client := &http.Client{Transport: rt, Timeout: RequestTimeout}

		provider := NewOpenWeatherProvider(client)
		settings := createTestSettings(t, "openweather")

		data, err := provider.FetchWeather(t.Context(), settings)

		require.NoError(t, err, "the retry after a transport failure must succeed")
		require.NotNil(t, data)
		require.Len(t, rt.seen, 2, "expected one failed attempt followed by one successful retry")
		assert.NotSame(t, rt.seen[0], rt.seen[1], "each attempt must use a freshly cloned request, not the reused instance")
	})
}

// TestFetchWeather_RetryPolicy pins the retry policy of executeWeatherRequest.
// The yr.no handler retries every non-200 status, 401 and 403 included, except
// 304 Not Modified. The shared handler retries non-200 statuses other than 401
// and 403, which return the auth sentinel after one attempt and no wait. The
// executor retries a transport failure unless the context is done (cancelled
// or past its deadline). A request that keeps failing in one of these ways is
// sent MaxRetries times in total with RetryDelay between attempts, and the
// terminal error still names the failure. Each row runs in a synctest bubble,
// so the backoff waits are virtual and the elapsed time is exact.
func TestFetchWeather_RetryPolicy(t *testing.T) {
	setupHTTPMock(t) // outside the bubbles: httpmock swaps http.DefaultTransport globally

	retryBudget := time.Duration(MaxRetries-1) * RetryDelay

	tests := []struct {
		name         string
		provider     string
		newProvider  func() Provider
		status       int   // HTTP status every attempt returns
		transportErr error // when set, every attempt fails at the transport layer instead
		wantErr      error // when set, the sentinel the terminal error must match
		wantMsg      string
		wantCalls    int
		wantElapsed  time.Duration
	}{
		{
			name:        "yrno_503_retried_with_backoff",
			provider:    "yrno",
			newProvider: func() Provider { return NewYrNoProvider(nil) },
			status:      http.StatusServiceUnavailable,
			wantMsg:     "non-OK response",
			wantCalls:   MaxRetries,
			wantElapsed: retryBudget,
		},
		{
			name:        "yrno_404_reported_as_non_ok",
			provider:    "yrno",
			newProvider: func() Provider { return NewYrNoProvider(nil) },
			status:      http.StatusNotFound,
			wantMsg:     "non-OK response",
			wantCalls:   MaxRetries,
			wantElapsed: retryBudget,
		},
		{
			name:        "yrno_401_reported_as_non_ok",
			provider:    "yrno",
			newProvider: func() Provider { return NewYrNoProvider(nil) },
			status:      http.StatusUnauthorized,
			wantMsg:     "non-OK response",
			wantCalls:   MaxRetries,
			wantElapsed: retryBudget,
		},
		{
			name:        "yrno_403_reported_as_non_ok",
			provider:    "yrno",
			newProvider: func() Provider { return NewYrNoProvider(nil) },
			status:      http.StatusForbidden,
			wantMsg:     "non-OK response",
			wantCalls:   MaxRetries,
			wantElapsed: retryBudget,
		},
		{
			name:        "openweather_503_retried_with_backoff",
			provider:    "openweather",
			newProvider: func() Provider { return NewOpenWeatherProvider(nil) },
			status:      http.StatusServiceUnavailable,
			wantMsg:     "non-200 response",
			wantCalls:   MaxRetries,
			wantElapsed: retryBudget,
		},
		{
			name:         "openweather_transport_error_retried_with_backoff",
			provider:     "openweather",
			newProvider:  func() Provider { return NewOpenWeatherProvider(nil) },
			transportErr: errors.NewStd("simulated transport failure"),
			wantMsg:      "simulated transport failure",
			wantCalls:    MaxRetries,
			wantElapsed:  retryBudget,
		},
		{
			name:        "openweather_401_auth_failed_not_retried",
			provider:    "openweather",
			newProvider: func() Provider { return NewOpenWeatherProvider(nil) },
			status:      http.StatusUnauthorized,
			wantErr:     ErrWeatherAuthFailed,
			wantCalls:   1,
		},
		{
			name:        "openweather_403_auth_failed_not_retried",
			provider:    "openweather",
			newProvider: func() Provider { return NewOpenWeatherProvider(nil) },
			status:      http.StatusForbidden,
			wantErr:     ErrWeatherAuthFailed,
			wantCalls:   1,
		},
		{
			name:        "pirateweather_401_auth_failed_not_retried",
			provider:    "pirateweather",
			newProvider: func() Provider { return NewPirateWeatherProvider(nil) },
			status:      http.StatusUnauthorized,
			wantErr:     ErrWeatherAuthFailed,
			wantCalls:   1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				httpmock.Reset()
				calls := 0
				httpmock.RegisterNoResponder(func(*http.Request) (*http.Response, error) {
					calls++
					if tt.transportErr != nil {
						return nil, tt.transportErr
					}
					return httpmock.NewStringResponse(tt.status, `{"error": "test error"}`), nil
				})

				start := time.Now()
				data, err := tt.newProvider().FetchWeather(t.Context(), createTestSettings(t, tt.provider))
				elapsed := time.Since(start)

				require.Error(t, err)
				assert.Nil(t, data)
				assert.Contains(t, err.Error(), tt.wantMsg)
				if tt.wantErr != nil {
					require.ErrorIs(t, err, tt.wantErr)
				} else {
					assert.True(t, errors.IsNetwork(err), "the terminal retry error must be a network error: %v", err)
				}
				assert.Equal(t, tt.wantCalls, calls, "attempts")
				assert.Equal(t, tt.wantElapsed, elapsed, "backoff between attempts")
			})
		})
	}
}
