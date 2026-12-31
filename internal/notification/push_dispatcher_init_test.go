package notification

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
	logger "github.com/tphakala/birdnet-go/internal/logger"
	"golang.org/x/sync/semaphore"
)

// testNopLogger returns a logger that discards all output, for use in tests.
func testNopLogger() logger.Logger {
	return logger.NewSlogLogger(io.Discard, logger.LogLevelError, time.UTC)
}

// TestCalculateMaxConcurrentJobs tests concurrent job calculation
func TestCalculateMaxConcurrentJobs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		providerCount int
		expected      int64
	}{
		{
			name:          "no_providers_uses_default",
			providerCount: 0,
			expected:      defaultMaxConcurrentJobs,
		},
		{
			name:          "few_providers_uses_default",
			providerCount: 3,
			expected:      defaultMaxConcurrentJobs, // 3*20=60 < 100
		},
		{
			name:          "many_providers_scales_up",
			providerCount: 10,
			expected:      int64(10 * jobsPerProvider), // 10*20=200 > 100
		},
		{
			name:          "exactly_at_threshold",
			providerCount: 5,
			expected:      defaultMaxConcurrentJobs, // 5*20=100 = 100
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			settings := &conf.Settings{
				Notification: conf.NotificationConfig{
					Push: conf.PushSettings{
						Providers: make([]conf.PushProviderConfig, tt.providerCount),
					},
				},
			}

			result := calculateMaxConcurrentJobs(settings)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestCategorizeError tests error categorization
func TestCategorizeError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		expected string
	}{
		{
			name:     "nil_error",
			err:      nil,
			expected: "none",
		},
		{
			name:     "deadline_exceeded",
			err:      context.DeadlineExceeded,
			expected: "timeout",
		},
		{
			name:     "context_canceled",
			err:      context.Canceled,
			expected: "cancelled",
		},
		{
			name:     "network_error",
			err:      errors.NewStd("network connection refused"),
			expected: "network",
		},
		{
			name:     "dial_error",
			err:      errors.NewStd("dial tcp failed"),
			expected: "network",
		},
		{
			name:     "lookup_error",
			err:      errors.NewStd("lookup host failed"),
			expected: "network",
		},
		{
			name:     "connection_error",
			err:      errors.NewStd("connection reset by peer"),
			expected: "network",
		},
		{
			name:     "validation_error",
			err:      errors.NewStd("validation failed"),
			expected: "validation",
		},
		{
			name:     "invalid_error",
			err:      errors.NewStd("invalid parameter"),
			expected: "validation",
		},
		{
			name:     "malformed_error",
			err:      errors.NewStd("malformed request"),
			expected: "validation",
		},
		{
			name:     "permission_denied",
			err:      errors.NewStd("permission denied"),
			expected: "permission",
		},
		{
			name:     "unauthorized",
			err:      errors.NewStd("unauthorized access"),
			expected: "permission",
		},
		{
			name:     "forbidden",
			err:      errors.NewStd("forbidden"),
			expected: "permission",
		},
		{
			name:     "not_found",
			err:      errors.NewStd("resource not found"),
			expected: "not_found",
		},
		{
			name:     "404_error",
			err:      errors.NewStd("HTTP 404"),
			expected: "not_found",
		},
		{
			name:     "generic_error",
			err:      errors.NewStd("some random error"),
			expected: "provider_error",
		},
		{
			name:     "empty_error",
			err:      errors.NewStd(""),
			expected: "provider_error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := categorizeError(tt.err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestContainsAny tests substring matching
func TestContainsAny(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		s        string
		substrs  []string
		expected bool
	}{
		{
			name:     "contains_first",
			s:        "network error occurred",
			substrs:  []string{"network", "connection"},
			expected: true,
		},
		{
			name:     "contains_second",
			s:        "connection refused",
			substrs:  []string{"network", "connection"},
			expected: true,
		},
		{
			name:     "contains_none",
			s:        "some other error",
			substrs:  []string{"network", "connection"},
			expected: false,
		},
		{
			name:     "case_insensitive",
			s:        "NETWORK ERROR",
			substrs:  []string{"network"},
			expected: true,
		},
		{
			name:     "empty_string",
			s:        "",
			substrs:  []string{"network"},
			expected: false,
		},
		{
			name:     "empty_substrs",
			s:        "some error",
			substrs:  []string{},
			expected: false,
		},
		{
			name:     "empty_substr_in_list",
			s:        "some error",
			substrs:  []string{"", "error"},
			expected: true, // matches "error"
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := containsAny(tt.s, tt.substrs...)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestPushDispatcher_shouldRetry tests retry decision logic
func TestPushDispatcher_shouldRetry(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		err        error
		attempts   int
		maxRetries int
		expected   bool
	}{
		{
			name:       "first_attempt_retryable",
			err:        errors.NewStd("temporary error"),
			attempts:   1,
			maxRetries: 3,
			expected:   true,
		},
		{
			name:       "max_attempts_reached",
			err:        errors.NewStd("temporary error"),
			attempts:   4,
			maxRetries: 3,
			expected:   false,
		},
		{
			name:       "non_retryable_error",
			err:        &providerError{Err: errors.NewStd("fatal"), Retryable: false},
			attempts:   1,
			maxRetries: 3,
			expected:   false,
		},
		{
			name:       "retryable_provider_error",
			err:        &providerError{Err: errors.NewStd("temp"), Retryable: true},
			attempts:   1,
			maxRetries: 3,
			expected:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d := &pushDispatcher{
				maxRetries: tt.maxRetries,
				log:        testNopLogger(),
			}

			result := d.shouldRetry(tt.err, tt.attempts, "test-provider")
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestPushDispatcher_acquireSemaphoreSlot tests semaphore acquisition
func TestPushDispatcher_acquireSemaphoreSlot(t *testing.T) {
	t.Parallel()

	t.Run("no_semaphore_always_succeeds", func(t *testing.T) {
		t.Parallel()

		d := &pushDispatcher{
			concurrencySem: nil,
			log:            testNopLogger(),
		}

		ep := &enhancedProvider{name: "test"}
		notif := NewNotification(TypeInfo, PriorityLow, "Test", "Message")

		result := d.acquireSemaphoreSlot(t.Context(), ep, notif)
		assert.True(t, result)
	})

	t.Run("semaphore_available", func(t *testing.T) {
		t.Parallel()

		d := &pushDispatcher{
			concurrencySem: semaphore.NewWeighted(10),
			log:            testNopLogger(),
		}

		ep := &enhancedProvider{name: "test"}
		notif := NewNotification(TypeInfo, PriorityLow, "Test", "Message")

		result := d.acquireSemaphoreSlot(t.Context(), ep, notif)
		assert.True(t, result)

		// Clean up - release the acquired slot
		d.concurrencySem.Release(1)
	})

	t.Run("semaphore_exhausted", func(t *testing.T) {
		t.Parallel()

		// Create semaphore with 1 slot
		sem := semaphore.NewWeighted(1)

		// Acquire the only slot
		err := sem.Acquire(t.Context(), 1)
		require.NoError(t, err)

		d := &pushDispatcher{
			concurrencySem: sem,
			log:            testNopLogger(),
		}

		ep := &enhancedProvider{name: "test"}
		notif := NewNotification(TypeInfo, PriorityLow, "Test", "Message")

		// Should timeout trying to acquire (within 100ms)
		result := d.acquireSemaphoreSlot(t.Context(), ep, notif)
		assert.False(t, result)

		// Clean up
		sem.Release(1)
	})
}

// TestPushDispatcher_recoverFromDispatchPanic tests panic recovery
func TestPushDispatcher_recoverFromDispatchPanic(t *testing.T) {
	t.Parallel()

	t.Run("releases_semaphore", func(t *testing.T) {
		t.Parallel()

		sem := semaphore.NewWeighted(10)
		// Acquire a slot
		err := sem.Acquire(t.Context(), 1)
		require.NoError(t, err)

		d := &pushDispatcher{
			concurrencySem: sem,
			log:            testNopLogger(),
		}

		ep := &enhancedProvider{name: "test"}
		notif := NewNotification(TypeInfo, PriorityLow, "Test", "Message")

		// Call recovery function directly
		d.recoverFromDispatchPanic(ep, notif)

		// Verify semaphore was released - we can acquire all 10 now
		err = sem.Acquire(t.Context(), 10)
		require.NoError(t, err)
		sem.Release(10)
	})

	t.Run("recovers_from_panic", func(t *testing.T) {
		t.Parallel()

		d := &pushDispatcher{
			concurrencySem: nil,
			log:            testNopLogger(),
		}

		ep := &enhancedProvider{name: "test"}
		notif := NewNotification(TypeInfo, PriorityLow, "Test", "Message")

		// This should not panic even when called from defer after a panic
		// We can't easily test actual panic recovery, but we verify it doesn't panic
		assert.NotPanics(t, func() {
			d.recoverFromDispatchPanic(ep, notif)
		})
	})
}

// TestPushDispatcher_shouldDispatchToProvider tests dispatch filtering
func TestPushDispatcher_shouldDispatchToProvider(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		provider *fakeProvider
		filter   conf.PushFilterConfig
		notif    *Notification
		expected bool
	}{
		{
			name: "enabled_and_supports_type",
			provider: &fakeProvider{
				name:    "test",
				enabled: true,
				types:   map[Type]bool{TypeInfo: true},
			},
			filter:   conf.PushFilterConfig{},
			notif:    &Notification{Type: TypeInfo},
			expected: true,
		},
		{
			name: "disabled_provider",
			provider: &fakeProvider{
				name:    "test",
				enabled: false,
				types:   map[Type]bool{TypeInfo: true},
			},
			filter:   conf.PushFilterConfig{},
			notif:    &Notification{Type: TypeInfo},
			expected: false,
		},
		{
			name: "unsupported_type",
			provider: &fakeProvider{
				name:    "test",
				enabled: true,
				types:   map[Type]bool{TypeError: true},
			},
			filter:   conf.PushFilterConfig{},
			notif:    &Notification{Type: TypeInfo},
			expected: false,
		},
		{
			name: "filter_mismatch",
			provider: &fakeProvider{
				name:    "test",
				enabled: true,
				types:   map[Type]bool{TypeInfo: true},
			},
			filter: conf.PushFilterConfig{
				Types: []string{"error"}, // Filter requires error type
			},
			notif:    &Notification{Type: TypeInfo},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d := &pushDispatcher{log: testNopLogger()}

			ep := &enhancedProvider{
				prov:   tt.provider,
				filter: tt.filter,
				name:   tt.provider.name,
			}

			result := d.shouldDispatchToProvider(ep, tt.notif)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestPushDispatcher_checkRateLimit tests rate limiting
func TestPushDispatcher_checkRateLimit(t *testing.T) {
	t.Parallel()

	t.Run("no_rate_limiter", func(t *testing.T) {
		t.Parallel()

		d := &pushDispatcher{log: testNopLogger()}
		ep := &enhancedProvider{
			name:        "test",
			rateLimiter: nil,
		}
		notif := NewNotification(TypeInfo, PriorityLow, "Test", "Message")

		result := d.checkRateLimit(ep, notif)
		assert.True(t, result)
	})

	t.Run("rate_limiter_allows", func(t *testing.T) {
		t.Parallel()

		rl := NewPushRateLimiter(PushRateLimiterConfig{
			RequestsPerMinute: 100,
			BurstSize:         10,
		})

		d := &pushDispatcher{log: testNopLogger()}
		ep := &enhancedProvider{
			name:        "test",
			rateLimiter: rl,
		}
		notif := NewNotification(TypeInfo, PriorityLow, "Test", "Message")

		result := d.checkRateLimit(ep, notif)
		assert.True(t, result)
	})

	t.Run("rate_limiter_blocks", func(t *testing.T) {
		t.Parallel()

		// Create rate limiter with very low limits
		rl := NewPushRateLimiter(PushRateLimiterConfig{
			RequestsPerMinute: 1,
			BurstSize:         1,
		})

		d := &pushDispatcher{log: testNopLogger()}
		ep := &enhancedProvider{
			name:        "test",
			rateLimiter: rl,
		}
		notif := NewNotification(TypeInfo, PriorityLow, "Test", "Message")

		// First should succeed
		result1 := d.checkRateLimit(ep, notif)
		assert.True(t, result1)

		// Second should be blocked (rate limited)
		result2 := d.checkRateLimit(ep, notif)
		assert.False(t, result2)
	})
}

// TestStartDispatcherIfNeeded tests conditional dispatcher start
func TestStartDispatcherIfNeeded(t *testing.T) {
	t.Parallel()

	t.Run("disabled_returns_nil", func(t *testing.T) {
		t.Parallel()

		pd := &pushDispatcher{
			enabled: false,
			log:     testNopLogger(),
		}

		err := startDispatcherIfNeeded(pd)
		assert.NoError(t, err)
	})

	t.Run("no_providers_returns_nil", func(t *testing.T) {
		t.Parallel()

		pd := &pushDispatcher{
			enabled:   true,
			providers: []enhancedProvider{},
			log:       testNopLogger(),
		}

		err := startDispatcherIfNeeded(pd)
		assert.NoError(t, err)
	})
}

// TestEffectiveTypes tests default type assignment
func TestEffectiveTypes(t *testing.T) {
	t.Parallel()

	t.Run("empty_returns_defaults", func(t *testing.T) {
		t.Parallel()

		result := effectiveTypes([]string{})
		assert.Len(t, result, 5)
		assert.Contains(t, result, "error")
		assert.Contains(t, result, "warning")
		assert.Contains(t, result, "info")
		assert.Contains(t, result, "detection")
		assert.Contains(t, result, "system")
	})

	t.Run("nil_returns_defaults", func(t *testing.T) {
		t.Parallel()

		result := effectiveTypes(nil)
		assert.Len(t, result, 5)
	})

	t.Run("custom_types_preserved", func(t *testing.T) {
		t.Parallel()

		input := []string{"error", "detection"}
		result := effectiveTypes(input)

		assert.Equal(t, input, result)
		// Verify it's a copy, not the same slice
		input[0] = "modified"
		assert.NotEqual(t, input[0], result[0])
	})
}

// TestOrDefault tests default value helper
func TestOrDefault(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		value    string
		def      string
		expected string
	}{
		{
			name:     "non_empty_value",
			value:    "test",
			def:      "default",
			expected: "test",
		},
		{
			name:     "empty_value",
			value:    "",
			def:      "default",
			expected: "default",
		},
		{
			name:     "whitespace_only",
			value:    "   ",
			def:      "default",
			expected: "default",
		},
		{
			name:     "value_with_spaces",
			value:    "  test  ",
			def:      "default",
			expected: "  test  ", // preserves spaces if not empty
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := orDefault(tt.value, tt.def)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestCreateHealthCheckerIfEnabled tests health checker creation
func TestCreateHealthCheckerIfEnabled(t *testing.T) {
	t.Parallel()

	t.Run("disabled_returns_nil", func(t *testing.T) {
		t.Parallel()

		settings := &conf.Settings{
			Notification: conf.NotificationConfig{
				Push: conf.PushSettings{
					HealthCheck: conf.HealthCheckConfig{
						Enabled: false,
					},
				},
			},
		}

		result := createHealthCheckerIfEnabled(settings, nil, nil)
		assert.Nil(t, result)
	})

	t.Run("enabled_creates_checker", func(t *testing.T) {
		t.Parallel()

		settings := &conf.Settings{
			Notification: conf.NotificationConfig{
				Push: conf.PushSettings{
					HealthCheck: conf.HealthCheckConfig{
						Enabled:  true,
						Interval: conf.Duration(60 * time.Second),
						Timeout:  conf.Duration(10 * time.Second),
					},
				},
			},
		}

		result := createHealthCheckerIfEnabled(settings, nil, nil)
		require.NotNil(t, result)
		assert.Equal(t, 60*time.Second, result.interval)
		assert.Equal(t, 10*time.Second, result.timeout)
	})
}

// TestRegisterProvidersWithHealthChecker tests provider registration
func TestRegisterProvidersWithHealthChecker(t *testing.T) {
	t.Parallel()

	t.Run("nil_health_checker", func(t *testing.T) {
		t.Parallel()

		pd := &pushDispatcher{
			healthChecker: nil,
			log:           testNopLogger(),
			providers: []enhancedProvider{
				{name: "test"},
			},
		}

		// Should not panic
		assert.NotPanics(t, func() {
			registerProvidersWithHealthChecker(pd)
		})
	})

	t.Run("registers_all_providers", func(t *testing.T) {
		t.Parallel()

		hc := NewHealthChecker(DefaultHealthCheckConfig(), nil, nil)

		pd := &pushDispatcher{
			healthChecker: hc,
			log:           testNopLogger(),
			providers: []enhancedProvider{
				{
					prov: &fakeProvider{name: "provider1", enabled: true},
					name: "provider1",
				},
				{
					prov: &fakeProvider{name: "provider2", enabled: true},
					name: "provider2",
				},
			},
		}

		registerProvidersWithHealthChecker(pd)

		// Verify providers were registered
		all := hc.GetAllProviderHealth()
		assert.Len(t, all, 2)
	})
}

// Fixture names and fake values shared by the push provider build and reload tests.
// The secret variables only matter for whether they are set.
const (
	testPushSecretSetEnv   = "TEST_PUSH_PROVIDER_TOKEN_SET"
	testPushSecretUnsetEnv = "TEST_PUSH_PROVIDER_TOKEN_UNSET"
	testPushSecretValue    = "fake-token-value"
	testPushWebhookURL     = "https://hooks.example.invalid/x"
	testPushNtfyURL        = "ntfy://ntfy.sh/test-topic"
	testPushNtfyName       = "test-ntfy"
	testPushWebhookName    = "test-webhook"
	testPushScriptName     = "test-script"
)

// testBearerWebhookProvider returns a webhook provider config with one bearer
// endpoint whose token is the given value (typically a ${VAR} reference).
func testBearerWebhookProvider(name string, enabled bool, token string) conf.PushProviderConfig {
	return conf.PushProviderConfig{
		Type:    "webhook",
		Enabled: enabled,
		Name:    name,
		Endpoints: []conf.WebhookEndpointConfig{{
			URL:  testPushWebhookURL,
			Auth: conf.WebhookAuthConfig{Type: authTypeBearer, Token: token},
		}},
	}
}

// TestInitializeEnhancedProviders_SkipsDisabledAndBuildsEnabled verifies that a
// disabled provider is never built (no secret resolution or template parsing,
// and so no warning or error output) while enabled providers are
// still built and misconfigured enabled providers still fail loudly.
func TestInitializeEnhancedProviders_SkipsDisabledAndBuildsEnabled(t *testing.T) {
	// Not parallel: t.Setenv cannot be used in parallel tests.
	t.Setenv(testPushSecretSetEnv, testPushSecretValue)
	t.Setenv(testPushSecretUnsetEnv, "") // empty counts as missing

	unsetRef := "${" + testPushSecretUnsetEnv + "}"
	setRef := "${" + testPushSecretSetEnv + "}"

	ntfy := testShoutrrrConfig(testPushNtfyName, testPushNtfyURL)

	tests := []struct {
		name         string
		providers    []conf.PushProviderConfig
		wantNames    []string
		wantRejected []string
	}{
		{
			name: "ntfy_enabled_with_disabled_slack_example",
			providers: []conf.PushProviderConfig{
				ntfy,
				testBearerWebhookProvider("slack-webhook", false, unsetRef),
			},
			wantNames: []string{testPushNtfyName},
		},
		{
			name: "disabled_webhook_with_invalid_template",
			providers: []conf.PushProviderConfig{{
				Type:      "webhook",
				Enabled:   false,
				Name:      testPushWebhookName,
				Endpoints: []conf.WebhookEndpointConfig{{URL: testPushWebhookURL}},
				Template:  "{{",
			}},
		},
		{
			name: "disabled_unknown_type",
			providers: []conf.PushProviderConfig{{
				Type:    "pushover",
				Enabled: false,
				Name:    "test-unknown",
			}},
		},
		{
			name:      "enabled_webhook_with_set_secret",
			providers: []conf.PushProviderConfig{testBearerWebhookProvider(testPushWebhookName, true, setRef)},
			wantNames: []string{testPushWebhookName},
		},
		{
			name:         "enabled_webhook_with_unset_secret",
			providers:    []conf.PushProviderConfig{testBearerWebhookProvider(testPushWebhookName, true, unsetRef)},
			wantRejected: []string{testPushWebhookName},
		},
		{
			name: "enabled_webhook_with_invalid_template",
			providers: []conf.PushProviderConfig{{
				Type:      "webhook",
				Enabled:   true,
				Name:      testPushWebhookName,
				Endpoints: []conf.WebhookEndpointConfig{{URL: testPushWebhookURL}},
				Template:  "{{",
			}},
			wantRejected: []string{testPushWebhookName},
		},
		{
			name:         "enabled_unknown_type_without_a_name",
			providers:    []conf.PushProviderConfig{{Type: "Pushover", Enabled: true}},
			wantRejected: []string{"pushover"},
		},
		{
			name: "enabled_script_with_command",
			providers: []conf.PushProviderConfig{{
				Type:    "script",
				Enabled: true,
				Name:    testPushScriptName,
				Command: "/bin/true",
			}},
			wantNames: []string{testPushScriptName},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			d := &pushDispatcher{log: logger.NewSlogLogger(&buf, logger.LogLevelWarn, time.UTC)}

			built, rejected := d.initializeEnhancedProviders(pushSettings(tt.providers...), nil)

			gotNames := make([]string, 0, len(built))
			for i := range built {
				gotNames = append(gotNames, built[i].prov.GetName())
			}
			assert.ElementsMatch(t, tt.wantNames, gotNames)

			rejectedNames := make([]string, 0, len(rejected))
			for _, r := range rejected {
				rejectedNames = append(rejectedNames, r.name)
				assert.NotEmpty(t, r.reason)
			}
			assert.ElementsMatch(t, tt.wantRejected, rejectedNames)
			if len(tt.wantRejected) > 0 {
				assert.NotEmpty(t, buf.String(), "an enabled misconfigured provider must log")
			} else {
				assert.Empty(t, buf.String(), "no warning or error output expected")
			}
		})
	}
}

// TestInitializeEnhancedProviders_RejectionHidesWebhookURLCredentials verifies
// that a webhook URL that cannot be parsed leaves no part of its password in the
// rejection reason, which the notification bell shows, or in the log.
func TestInitializeEnhancedProviders_RejectionHidesWebhookURLCredentials(t *testing.T) {
	t.Parallel()

	const firstPart, secondPart = "FAKEFIRST", "FAKESECOND"
	for name, separator := range map[string]string{"slash": "/", "space": " "} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			d := &pushDispatcher{log: logger.NewSlogLogger(&buf, logger.LogLevelDebug, time.UTC)}
			built, rejected := d.initializeEnhancedProviders(pushSettings(conf.PushProviderConfig{
				Type:    "webhook",
				Enabled: true,
				Name:    testPushWebhookName,
				Endpoints: []conf.WebhookEndpointConfig{{
					// A host without a dot, so the scrubber takes no part of it for an e-mail address.
					URL: "https://user:" + firstPart + separator + secondPart + "@localhost/x",
				}},
			}), nil)

			require.Empty(t, built)
			require.Len(t, rejected, 1)
			for _, text := range []string{rejected[0].reason, buf.String()} {
				assert.Contains(t, text, "endpoint 1: URL cannot be parsed")
				assert.NotContains(t, text, firstPart)
				assert.NotContains(t, text, secondPart)
			}
		})
	}
}
