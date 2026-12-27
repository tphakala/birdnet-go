//nolint:dupl // Table-driven tests have similar structures by design
package notification

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nicholas-fedor/shoutrrr/pkg/format"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
)

// Service URL formats for a local test server; the argument is its host and port.
const (
	testGenericURLFormat = "generic://%s/birds?disabletls=yes"
	testNtfyURLFormat    = "ntfy://%s/birds?scheme=http"
)

// Test configuration constants to avoid magic numbers.
const (
	testMaxRetries     = 3
	testRetryDelay     = 10 * time.Millisecond
	testDefaultTimeout = 200 * time.Millisecond
)

// MockTelegramServer simulates Telegram API for testing notification delivery.
// It tracks how many messages are received to detect duplicate sends.
//
// This mock is designed for future integration tests that need to verify
// actual HTTP behavior with Shoutrrr providers. Current unit tests use
// fakeProvider for faster, more isolated testing.
type MockTelegramServer struct {
	server        *httptest.Server
	messageCount  atomic.Int32
	responseDelay time.Duration
	failAfterSend bool // If true, return error after actually receiving the message

	mu       sync.Mutex // Protects messages slice
	messages []string
}

// NewMockTelegramServer creates a mock Telegram API server.
func NewMockTelegramServer() *MockTelegramServer {
	m := &MockTelegramServer{}
	m.server = httptest.NewServer(http.HandlerFunc(m.handleRequest))
	return m
}

// SetResponseDelay configures delay before responding (simulates slow network).
func (m *MockTelegramServer) SetResponseDelay(d time.Duration) {
	m.responseDelay = d
}

// SetFailAfterSend makes the server return an error after receiving the message.
// This simulates the bug where message is delivered but response fails.
func (m *MockTelegramServer) SetFailAfterSend(fail bool) {
	m.failAfterSend = fail
}

// MessageCount returns how many messages were received.
func (m *MockTelegramServer) MessageCount() int {
	return int(m.messageCount.Load())
}

// Messages returns a copy of all received messages (thread-safe).
func (m *MockTelegramServer) Messages() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Return a copy to avoid race conditions with caller
	result := make([]string, len(m.messages))
	copy(result, m.messages)
	return result
}

// URL returns the server URL for use in Shoutrrr configuration.
func (m *MockTelegramServer) URL() string {
	return m.server.URL
}

// Close shuts down the mock server.
func (m *MockTelegramServer) Close() {
	m.server.Close()
}

func (m *MockTelegramServer) handleRequest(w http.ResponseWriter, r *http.Request) {
	// Read and store the message (this is the "message delivered" moment)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusInternalServerError)
		return
	}

	m.messageCount.Add(1)

	// Thread-safe append to messages slice
	m.mu.Lock()
	m.messages = append(m.messages, string(body))
	m.mu.Unlock()

	// Simulate response delay
	if m.responseDelay > 0 {
		time.Sleep(m.responseDelay)
	}

	// Return error after message was received (simulates the bug)
	if m.failAfterSend {
		w.WriteHeader(http.StatusGatewayTimeout)
		return
	}

	// Normal success response
	w.Header().Set("Content-Type", "application/json")
	response := map[string]any{
		"ok": true,
		"result": map[string]any{
			"message_id": m.messageCount.Load(),
		},
	}
	_ = json.NewEncoder(w).Encode(response)
}

// retryTestCase defines a test case for retry behavior.
type retryTestCase struct {
	name          string
	sendFunc      func(count int32) error // Returns error based on attempt count
	expectedCount int                     // Expected number of send attempts
	description   string                  // Assertion message
}

// runRetryTest executes a retry test case with standard dispatcher configuration.
func runRetryTest(t *testing.T, tc retryTestCase) {
	t.Helper()

	var sendAttempts atomic.Int32

	fp := &fakeProvider{
		name:    "test-" + tc.name,
		enabled: true,
		types:   map[Type]bool{TypeDetection: true},
		recvCh:  make(chan *Notification, 10),
		sendFunc: func(_ context.Context, _ *Notification) error {
			count := sendAttempts.Add(1)
			return tc.sendFunc(count)
		},
	}

	d := &pushDispatcher{
		providers: []enhancedProvider{{
			prov:   fp,
			filter: conf.PushFilterConfig{},
			name:   fp.name,
		}},
		log:            GetLogger(),
		enabled:        true,
		maxRetries:     testMaxRetries,
		retryDelay:     testRetryDelay,
		defaultTimeout: testDefaultTimeout,
	}

	notif := &Notification{
		ID:       "test-" + tc.name,
		Type:     TypeDetection,
		Title:    "Test",
		Message:  "Message",
		Priority: PriorityMedium,
	}

	ctx := t.Context()
	ep := &d.providers[0]
	d.retryLoop(ctx, notif, ep)

	assert.Equal(t, tc.expectedCount, int(sendAttempts.Load()), tc.description)
}

// TestRetryLoop_TimeoutErrors tests that timeout errors are NOT retried.
// This addresses issue #1706 where Telegram notifications are sent 4 times.
func TestRetryLoop_TimeoutErrors(t *testing.T) {
	t.Parallel()

	tests := []retryTestCase{
		{
			name: "context_deadline_exceeded",
			sendFunc: func(_ int32) error {
				return context.DeadlineExceeded
			},
			expectedCount: 1,
			description:   "context.DeadlineExceeded should not be retried",
		},
		{
			name: "router_timeout",
			sendFunc: func(_ int32) error {
				// Matches shoutrrr/pkg/router/router.go:143
				return fmt.Errorf("failed to send: timed out: using telegram")
			},
			expectedCount: 1,
			description:   "Shoutrrr router timeout should not be retried",
		},
		{
			name: "gateway_timeout_504",
			sendFunc: func(_ int32) error {
				return fmt.Errorf("got unexpected HTTP status: 504 Gateway Time-out")
			},
			expectedCount: 1,
			description:   "HTTP 504 Gateway Timeout should not be retried",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runRetryTest(t, tc)
		})
	}
}

// TestRetryLoop_RetryableErrors tests that real failures ARE retried.
func TestRetryLoop_RetryableErrors(t *testing.T) {
	t.Parallel()

	tests := []retryTestCase{
		{
			name: "connection_refused_then_success",
			sendFunc: func(count int32) error {
				if count < 3 {
					return fmt.Errorf("dial tcp 127.0.0.1:443: connect: connection refused")
				}
				return nil
			},
			expectedCount: 3,
			description:   "connection refused should be retried until success",
		},
		{
			name: "network_error_then_success",
			sendFunc: func(count int32) error {
				if count < 3 {
					return fmt.Errorf("network error: connection refused")
				}
				return nil
			},
			expectedCount: 3,
			description:   "network errors should be retried until success",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runRetryTest(t, tc)
		})
	}
}

// TestIsTimeoutError tests the isTimeoutError helper function.
func TestIsTimeoutError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		// Timeout errors (should NOT retry)
		{"nil_error", nil, false},
		{"context_deadline_exceeded", context.DeadlineExceeded, true},
		{"context_canceled", context.Canceled, true},
		{"wrapped_deadline_exceeded", fmt.Errorf("request failed: %w", context.DeadlineExceeded), true},
		{"wrapped_canceled", fmt.Errorf("request failed: %w", context.Canceled), true},
		{"shoutrrr_router_timeout", fmt.Errorf("failed to send: timed out: using telegram"), true},
		{"generic_timeout", fmt.Errorf("operation timeout"), true},
		{"http_504_gateway_timeout", fmt.Errorf("got unexpected HTTP status: 504 Gateway Timeout"), true},
		{"http_504_gateway_time_out", fmt.Errorf("got unexpected HTTP status: 504 Gateway Time-out"), true},
		{"deadline_exceeded_string", fmt.Errorf("deadline exceeded while waiting for response"), true},

		// Non-timeout errors (SHOULD retry)
		{"connection_refused", fmt.Errorf("dial tcp 127.0.0.1:443: connect: connection refused"), false},
		{"dns_lookup_failed", fmt.Errorf("lookup api.telegram.org: no such host"), false},
		{"http_500_internal_error", fmt.Errorf("got unexpected HTTP status: 500 Internal Server Error"), false},
		{"http_502_bad_gateway", fmt.Errorf("got unexpected HTTP status: 502 Bad Gateway"), false},
		{"http_503_service_unavailable", fmt.Errorf("got unexpected HTTP status: 503 Service Unavailable"), false},
		{"generic_network_error", fmt.Errorf("network error: connection reset by peer"), false},
		{"telegram_rate_limit", fmt.Errorf("telegram: Too Many Requests: retry after 30"), false},

		// False positive prevention - should NOT match as timeout
		{"port_number_5040", fmt.Errorf("dial tcp 127.0.0.1:5040: connect: connection refused"), false},
		{"error_code_504x", fmt.Errorf("error code 5041: invalid request"), false},
		{"gateway_timestamp", fmt.Errorf("gateway timestamp mismatch: expected 2024-01-01"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result := isTimeoutError(tt.err)
			assert.Equal(t, tt.expected, result,
				"isTimeoutError(%v) = %v, want %v", tt.err, result, tt.expected)
		})
	}
}

// TestMockTelegramServer_ThreadSafety verifies the mock server handles concurrent requests safely.
func TestMockTelegramServer_ThreadSafety(t *testing.T) {
	t.Parallel()

	server := NewMockTelegramServer()
	defer server.Close()

	const numRequests = 10
	var wg sync.WaitGroup
	wg.Add(numRequests)

	// Send concurrent requests
	for i := range numRequests {
		go func(id int) {
			defer wg.Done()
			resp, err := http.Post(server.URL(), "application/json",
				http.NoBody)
			if err != nil {
				t.Errorf("request %d failed: %v", id, err)
				return
			}
			_ = resp.Body.Close()
		}(i)
	}

	wg.Wait()

	// Verify all messages were received
	assert.Equal(t, numRequests, server.MessageCount(),
		"all concurrent requests should be counted")
	assert.Len(t, server.Messages(), numRequests,
		"all concurrent messages should be stored")
}

// TestShoutrrrProvider_UnfollowedRedirectIsSentOnce runs the real shoutrrr
// library against a server that answers with a redirect. The server may have
// acted on the message before it redirected, so each notification is posted once
// and the circuit breaker stays closed for the next one. It also pins the error
// texts and types of shoutrrr that isUnfollowedRedirect depends on.
func TestShoutrrrProvider_UnfollowedRedirectIsSentOnce(t *testing.T) {
	t.Parallel()

	const (
		// Two httptest servers share the host 127.0.0.1, so a redirect between
		// them would be followed. This name never resolves.
		otherHost       = "http://other.invalid/"
		breakerFailures = 2
		notifications   = breakerFailures + 1 // one more than opens the breaker
	)

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)

	tests := []struct {
		name         string
		url          string
		status       int
		location     string // empty sends no Location header
		afterFailing bool   // list the URL after one whose server answers 500
	}{
		{name: "generic_302_to_another_host", url: testGenericURLFormat, status: http.StatusFound, location: otherHost},
		{name: "generic_302_on_the_same_host", url: testGenericURLFormat, status: http.StatusFound, location: "/done"},
		{name: "generic_302_without_location", url: testGenericURLFormat, status: http.StatusFound},
		{name: "ntfy_302_without_location", url: testNtfyURLFormat, status: http.StatusFound},
		{name: "ntfy_307_after_a_failing_url", url: testNtfyURLFormat, status: http.StatusTemporaryRedirect, location: otherHost, afterFailing: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				if tt.location != "" {
					w.Header().Set("Location", tt.location)
				}
				w.WriteHeader(tt.status)
			}))
			t.Cleanup(server.Close)

			var urls []string
			if tt.afterFailing {
				urls = append(urls, fmt.Sprintf(testGenericURLFormat, strings.TrimPrefix(failing.URL, "http://")))
			}
			urls = append(urls, fmt.Sprintf(tt.url, strings.TrimPrefix(server.URL, "http://")))

			provider := NewShoutrrrProvider(tt.name, true, urls, nil, 0)
			require.NoError(t, provider.ValidateConfig())

			cb := NewPushCircuitBreaker(CircuitBreakerConfig{
				MaxFailures:         breakerFailures,
				Timeout:             time.Minute,
				HalfOpenMaxRequests: 1,
			}, nil, tt.name)
			d := &pushDispatcher{log: GetLogger(), maxRetries: testMaxRetries, retryDelay: testRetryDelay}
			ep := &enhancedProvider{prov: provider, circuitBreaker: cb, name: tt.name}

			for range notifications {
				d.retryLoop(t.Context(), NewNotification(TypeDetection, PriorityHigh, "Title", "Message"), ep)
			}

			assert.Equal(t, notifications, int(requests.Load()), "each notification must reach the server exactly once")
			assert.Equal(t, StateClosed, cb.State(), "an answering server must not open the circuit breaker")
		})
	}
}

// TestShoutrrrProvider_RealFailureIsRetried is the counterpart of the redirect
// test: failures of the real library that are no redirect are retried and open
// the circuit breaker.
func TestShoutrrrProvider_RealFailureIsRetried(t *testing.T) {
	t.Parallel()

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)
	tests := []struct{ name, url, server string }{
		{"generic_500", testGenericURLFormat, failing.URL},
		{"ntfy_500", testNtfyURLFormat, failing.URL},
		{"connection_refused", testGenericURLFormat, "http://127.0.0.1:1"}, // a reserved port nothing listens on,
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			provider := NewShoutrrrProvider(tt.name, true, []string{fmt.Sprintf(tt.url, strings.TrimPrefix(tt.server, "http://"))}, nil, 0)
			require.NoError(t, provider.ValidateConfig())
			const attempts = testMaxRetries + 1
			cb := newTestCircuitBreaker(t, CircuitBreakerConfig{MaxFailures: attempts, Timeout: time.Minute, HalfOpenMaxRequests: 1})
			d := &pushDispatcher{log: GetLogger(), maxRetries: testMaxRetries, retryDelay: testRetryDelay}

			d.retryLoop(t.Context(), NewNotification(TypeDetection, PriorityHigh, "Title", "Message"),
				&enhancedProvider{prov: provider, circuitBreaker: cb, name: tt.name})

			assert.Equal(t, attempts, cb.Failures(), "every attempt must fail and be retried")
			assertCircuitState(t, cb, StateOpen)
		})
	}
}

// TestIsUnfollowedRedirect_JoinedErrors covers a service that sends to several
// targets of one URL and joins their errors: a redirect counts at any position.
func TestIsUnfollowedRedirect_JoinedErrors(t *testing.T) {
	t.Parallel()

	refused := &url.Error{Op: http.MethodPost, URL: testPushWebhookURL, Err: errors.NewStd("connection refused")}
	redirected := &url.Error{Op: http.MethodPost, URL: testPushWebhookURL, Err: errors.NewStd(shoutrrrRedirectRefused + ": other host")}

	assert.True(t, isUnfollowedRedirect(fmt.Errorf("sending: %w", errors.Join(refused, redirected))))
	assert.False(t, isUnfollowedRedirect(errors.Join(refused, refused)))
}

// TestShoutrrrProvider_AcceptsGeneratedAndDocumentedURLs keeps the service URLs
// users already have working across shoutrrr upgrades. The list holds copies of
// what generateShoutrrrUrl in NotificationsSettingsPage.svelte builds and of the
// examples in doc/wiki/guide.md; update it when either changes.
func TestShoutrrrProvider_AcceptsGeneratedAndDocumentedURLs(t *testing.T) {
	t.Parallel()

	urls := []string{
		"discord://abcDEFghiJKLmnoPQRstu@1234567890",
		"discord://abcDEFghiJKLmnoPQRstu@1234567890?splitLines=No",
		"telegram://123456789:ABCdefGHIjklMNOpqrsTUVwxyz123456789@telegram?chats=-1001234567890",
		"telegram://123456789:ABCdefGHIjklMNOpqrsTUVwxyz123456789@telegram?chats=@mybirds",
		"ntfy://ntfy.sh/my-bird-alerts",
		"ntfy://admin:p%40ss%2Fw%3Ard@ntfy.example.com/birds",
		"ntfy://admin@ntfy.example.com/birds",
		"ntfy://192.168.1.20:8080/birds?scheme=http",
		"ntfy://[fe80::1]/birds?scheme=http",
		"gotify://gotify.example.com/AbCdEfGhIjKlMnO",
		"gotify://example.com/gotify/AbCdEfGhIjKlMnO?disabletls=yes",
		"gotify://gotify.example.com/gtfya.AbCdEfGhIjKlMnOpQrStUvWxYz0123456789AbCdEfG",
		"pushover://shoutrrr:azGDORePK8gMaC0QOYAMyEEuzJnyUi@uQiRzpo4DXghDmr9QzzfQu27cmVRsG",
		"slack://hook:T00000000-B00000000-XXXXXXXXXXXXXXXXXXXXXXXX@webhook",
		"slack://T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX",
		"ifttt://dA1bC2dE3fG4hI5jK6lM7n/?events=bird_detected",
		"smtp://username:password@smtp.example.com:587/?from=sender@example.com&to=recipient@example.com",
	}

	for _, serviceURL := range urls {
		t.Run(serviceURL, func(t *testing.T) {
			t.Parallel()
			assert.NoError(t, NewShoutrrrProvider("test", true, []string{serviceURL}, nil, 0).ValidateConfig())
		})
	}
}

// TestShoutrrrProvider_RejectionReason verifies that a rejected service URL gives
// the number of the URL and a precise reason.
func TestShoutrrrProvider_RejectionReason(t *testing.T) {
	t.Parallel()

	const (
		mail     = "smtp://user:pass@mail.example.com:587/?from=sender@example.com&to=recipient@example.com"
		telegram = "telegram://123456789:ABCdefGHIjklMNOpqrsTUVwxyz123456789@telegram"
	)
	tests := []struct {
		name, url, want string
	}{
		{"address", "smtp://localhost:25/?from=invalid@example.com&to=root", "smtp: recipient 1: invalid e-mail address"},
		{"missing address", "smtp://user:pass@mail.example.com:587/?from=sender@example.com", "toAddress missing"},
		{"unknown option", mail + "&tls=yes", "unknown option (valid keys: [auth "},
		{"option value", mail + "&encryption=TLS", `"encryption": not a valid enum value: accepted values are [Auto `},
		{"option value that is quoted", mail + "&timeout=10", `"timeout": failed to parse duration`},
		{"token and a channel", "telegram://bad@telegram?chats=@mybirds", "telegram: invalid telegram token"},
		{"unknown option of another service", telegram + "?chat=-1001234567890", "unknown option (valid keys: [apiurl "},
		{"token", "gotify://gotify.example.com/CbCdEfGhIjKlMnO", "client tokens need an application ID, so use an application token"},
		{"Discord", "discord://@693853386302554172", "discord: setting config URL: token missing from config"},
		{"IFTTT", "ifttt://key", "ifttt: events missing from config"},
		{"ntfy", "ntfy://ntfy.sh", "ntfy: topic is required"},
		{"Pushover", "pushover://shoutrrr:token@", "pushover: user missing from config"},
		{"Pushover option", "pushover://shoutrrr:token@user?priority=9", "pushover: priority must be from -2 to 2 ("},
		{"Slack", "slack://hook:bad@webhook", "slack: invalid slack token format"},
		{"other error", "ntfy://ntfy.sh:99999/birds", "check its address and options"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := NewShoutrrrProvider("test", true, []string{mail, tt.url}, nil, 0).ValidateConfig()

			require.ErrorContains(t, err, "service URL 2 was rejected: ")
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

// TestShoutrrrProvider_RejectionReasonHidesPassword compares the reasons for two URLs
// that differ only in the password. The reasons are equal when they hold no part of it.
func TestShoutrrrProvider_RejectionReasonHidesPassword(t *testing.T) {
	t.Parallel()

	// The unescaped character in each password makes shoutrrr read the rest of it as
	// a port, an option, a fragment or a path.
	formats := map[string]string{
		"option name":                  "ntfy://user:12?%s@host/birds",
		"option value":                 "smtp://user:12?timeout=%s@host:587/",
		"value from a list":            "smtp://user:12?encryption=%s@host:587/",
		"Gotify path":                  "gotify://user:12/%s@host/x",
		"value of an SMTP option":      "smtp://user:12?timeout=%s@host:587/?from=a@example.com&to=b@example.com",
		"bad escape":                   "ntfy://user:12?a%%%s@host/birds",
		"fragment":                     "mqtt://user:12#%s@host/birds",
		"fragment after a bad escape":  "mqtt://user:12?50%%#%s@host/birds",
		"fragment of an option":        "mqtt://host/birds?username=user&password=12#%s",
		"path":                         "signal://user:12/%s@host/x",
		"port":                         "ntfy://user:%s/x@host/birds",
		"port, host left out":          "ntfy://user:%s/birds",
		"password with an @":           "ntfy://user:p@w?%s@host/birds",
		"missing slash":                "signal:/user:%s@host:8080/+12345678901",
		"missing slash, URL in option": "smtp:/user:12?timeout=%s@host:587/&tokenurl=https://example.com",
		"missing slashes":              "ntfy:user:12?%s@host/birds",
		"token with an ampersand":      "ntfy://ntfy.sh/birds?token=ab&%s",
		"number of another URL":        "mqtt://user:12#x: URL 1: %s@host/birds",
	}
	passwords := map[string][2]string{
		"letters": {"TopSecret", "OtherWord"}, // no hex digit first, so neither completes the bad escape
		"digits":  {"884213", "775309"},
		"symbols": {"!$*", "~!!"},
		"encoded": {"%C3%A4bc", "%C3%B6dg"},
	}
	for name, urlFormat := range formats {
		for kind, pair := range passwords {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()

				var reasons [2]string
				for i, password := range pair {
					urls := []string{fmt.Sprintf(urlFormat, password), "ntfy://ntfy.sh/birds"}
					err := NewShoutrrrProvider("test", true, urls, nil, 0).ValidateConfig()
					require.Error(t, err)
					reasons[i] = err.Error()
				}
				assert.Contains(t, reasons[0], "service URL 1 was rejected: ")
				assert.Equal(t, reasons[0], reasons[1])
			})
		}
	}
}

// TestRejectedURLError_UnexpectedText covers errors that shoutrrr words in another
// way than v0.28.0 does. Their text must not be shown.
func TestRejectedURLError_UnexpectedText(t *testing.T) {
	t.Parallel()

	const secret = "fakesecret"
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"no URL number", errors.NewStd("creating sender: " + secret), "a service URL was rejected"},
		{"unknown URL number", errors.NewStd("creating sender: URL 1: " + secret), "a service URL was rejected"},
		{"no digits", errors.NewStd("creating sender: URL x: " + secret), "a service URL was rejected"},
		{"unknown option without a list", fmt.Errorf("creating sender: URL 0: %w: %s", format.ErrInvalidConfigKey, secret), "unknown option"},
		{"listed error in other words", rewordedError{text: "creating sender: URL 0: " + secret, err: format.ErrParseDurationFailed}, "check its address and options"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := rejectedURLError(tt.err, []string{"ntfy://ntfy.sh/birds"})

			require.ErrorContains(t, err, tt.want)
			assert.NotContains(t, err.Error(), secret)
		})
	}
}

// rewordedError wraps err without its text.
type rewordedError struct {
	text string
	err  error
}

func (e rewordedError) Error() string { return e.text }
func (e rewordedError) Unwrap() error { return e.err }
