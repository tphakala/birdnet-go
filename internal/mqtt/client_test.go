// client_test.go: Package mqtt provides an MQTT client implementation and associated tests.

package mqtt

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"log"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/observability"
)

const (
	localTestBroker        = "tcp://localhost:1883"
	testQoS                = 1 // Use QoS 1 for more reliable delivery
	testTimeout            = 45 * time.Second
	testTopic              = "birdnet-go/test"
	connectionCheckTimeout = 2 * time.Second
	// Test constants for goconst compliance
	testExampleBroker = "tcp://test.example.com:1883"
	testClientID      = "test-client"
)

// getBrokerAddress returns the MQTT broker address to use for testing.
// Use integration tests with testcontainer for comprehensive broker testing.
func getBrokerAddress() string {
	if broker := os.Getenv("MQTT_TEST_BROKER"); broker != "" {
		return broker
	}
	if isLocalBrokerAvailable() {
		return localTestBroker
	}
	return "" // No broker available: use integration tests with testcontainer instead
}

// isLocalBrokerAvailable checks if a local MQTT broker is available
func isLocalBrokerAvailable() bool {
	conn, err := net.DialTimeout("tcp", "localhost:1883", connectionCheckTimeout)
	if err != nil {
		return false
	}
	if err := conn.Close(); err != nil {
		// Log but don't fail the check
		log.Printf("Failed to close connection: %v", err)
	}
	return true
}

// Add this helper function to get Histogram values
func getHistogramValue(t *testing.T, histogram prometheus.Histogram) float64 {
	t.Helper()
	var metric dto.Metric
	err := histogram.Write(&metric)
	require.NoError(t, err, "Failed to write metric")
	return metric.Histogram.GetSampleSum()
}

// TestPublishWithoutConnectionFails verifies that Publish on a client that
// never connected returns an error rather than dropping the message silently,
// before and after an explicit Disconnect.
func TestPublishWithoutConnectionFails(t *testing.T) {
	t.Parallel()

	mqttClient, _ := createTestClient(t, refusedBroker)

	err := mqttClient.Publish(t.Context(), testTopic, "payload")
	require.Error(t, err, "Publish without a connection should fail")

	mqttClient.Disconnect()
	err = mqttClient.Publish(t.Context(), testTopic, "payload")
	require.Error(t, err, "Publish after Disconnect should fail")
}

// TestPublishWithCancelledContextReturnsCanceled verifies that Publish checks
// its context first and reports the cancellation, not a connection error.
func TestPublishWithCancelledContextReturnsCanceled(t *testing.T) {
	t.Parallel()

	mqttClient, _ := createTestClient(t, refusedBroker)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := mqttClient.Publish(ctx, testTopic, "payload")
	require.ErrorIs(t, err, context.Canceled, "Publish with a cancelled context should return context.Canceled")
}

// TestConnectCancelledWhileWaitingForBrokerReturnsCanceled verifies that
// cancelling the context while the MQTT handshake is in flight aborts Connect
// with context.Canceled instead of waiting for the connect timeout.
func TestConnectCancelledWhileWaitingForBrokerReturnsCanceled(t *testing.T) {
	t.Parallel()

	broker, accepted := startSilentListener(t)
	c := newTestClient(t, func(cfg *Config) {
		cfg.Broker = broker
		cfg.DisconnectTimeout = fastDisconnectTimeout
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	connectErr := make(chan error, 1)
	go func() { connectErr <- c.Connect(ctx) }()

	// Once the listener has accepted, the attempt is waiting on the handshake.
	requireAccepted(t, accepted, "Connect never reached the listener")
	cancel()

	var err error
	select {
	case err = <-connectErr:
	case <-time.After(listenerWaitBound):
		require.FailNow(t, "Connect did not return after its context was cancelled")
	}

	require.ErrorIs(t, err, context.Canceled, "Connect should report the cancellation")
	assert.False(t, c.IsConnected(), "Client should not be connected after a cancelled connect")
}

// TestConnectUnresolvableHostReturnsDNSError verifies that a failed broker
// lookup reaches the caller as a *net.DNSError through the error wrapping.
func TestConnectUnresolvableHostReturnsDNSError(t *testing.T) {
	t.Parallel()

	mqttClient, _ := createTestClient(t, emptyHostBroker)

	err := mqttClient.Connect(t.Context())
	require.Error(t, err, "Connect to an unresolvable host should fail")
	dnsErr, ok := errors.AsType[*net.DNSError](err)
	require.True(t, ok, "Expected a *net.DNSError, got: %v", err)
	assert.True(t, dnsErr.IsNotFound, "Expected a host not found error, got: %v", dnsErr)
	assert.False(t, mqttClient.IsConnected(), "Client should not be connected after a failed lookup")
}

// TestConnectRejectsRetryWithinCooldown verifies that a failed connect starts
// the manual reconnect cooldown, so an immediate retry is rejected without
// another attempt against an unreachable broker, and that the rejected retry
// does not restart the cooldown.
func TestConnectRejectsRetryWithinCooldown(t *testing.T) {
	t.Parallel()

	c := newTestClient(t, func(cfg *Config) {
		cfg.Broker = refusedBroker
		cfg.ReconnectCooldown = longCooldown
		cfg.ConnectTimeout = refusedConnectTimeout
	})

	err := c.Connect(t.Context())
	require.Error(t, err, "Connect to a refused port should fail")
	require.NotContains(t, err.Error(), cooldownRejectedMsg, "The first attempt should not hit the cooldown")

	c.mu.RLock()
	firstAttempt := c.lastConnAttempt
	c.mu.RUnlock()
	require.False(t, firstAttempt.IsZero(), "The failed attempt should be recorded")

	err = c.Connect(t.Context())
	require.Error(t, err, "A retry inside the cooldown should fail")
	assert.Contains(t, err.Error(), cooldownRejectedMsg)

	c.mu.RLock()
	defer c.mu.RUnlock()
	assert.Equal(t, firstAttempt, c.lastConnAttempt, "A rejected retry should not restart the cooldown")
}

// TestConnectAfterDisconnectReenablesReconnectLoop verifies that a Connect
// after Disconnect reopens the reconnect stop channel, so the reconnect loop
// can be armed again for the new session.
func TestConnectAfterDisconnectReenablesReconnectLoop(t *testing.T) {
	t.Parallel()

	c := newTestClient(t, func(cfg *Config) {
		cfg.Broker = refusedBroker
		cfg.ReconnectCooldown = 0
		cfg.ConnectTimeout = refusedConnectTimeout
	})

	require.Error(t, c.Connect(t.Context()), "Connect to a refused port should fail")
	c.Disconnect()
	require.Error(t, c.Connect(t.Context()), "Connect to a refused port should fail")

	c.StartReconnectLoop()

	c.mu.RLock()
	defer c.mu.RUnlock()
	assert.NotNil(t, c.reconnectTimer, "Should arm the reconnect timer after a new Connect")
}

// TestMetricsTrackConnectionAndPublish verifies the connection gauge, the
// delivered message counter and the message size histogram against a real
// broker.
func TestMetricsTrackConnectionAndPublish(t *testing.T) {
	t.Parallel()

	broker := getBrokerAddress()
	if broker == "" {
		//nolint:misspell // "mosquitto" is the correct spelling for the MQTT broker software
		t.Skip("No MQTT broker available for testing. Set MQTT_TEST_BROKER env var or ensure mosquitto is running on localhost:1883")
	}

	mqttClient, metrics := createTestClient(t, broker)
	ctx := t.Context()

	require.NoError(t, mqttClient.Connect(ctx), "Failed to connect to MQTT broker")
	t.Cleanup(mqttClient.Disconnect)
	require.True(t, mqttClient.IsConnected(), "Client should be connected after a successful Connect")

	// paho runs the OnConnect handler, which sets the gauge, in its own goroutine.
	require.Eventually(t, func() bool {
		return testutil.ToFloat64(metrics.MQTT.ConnectionStatus) == 1
	}, brokerWaitBound, brokerPollInterval, "Connection status gauge should reach 1")

	const payload = "Test message"
	require.NoError(t, mqttClient.Publish(ctx, testTopic, payload), "Publish should succeed")
	assert.InDelta(t, 1.0, testutil.ToFloat64(metrics.MQTT.MessagesDelivered), 0.0001,
		"Messages delivered metric incorrect")
	assert.InDelta(t, float64(len(payload)), getHistogramValue(t, metrics.MQTT.MessageSize), 0.0001,
		"Message size metric incorrect")

	mqttClient.Disconnect()
	assert.InDelta(t, 0.0, testutil.ToFloat64(metrics.MQTT.ConnectionStatus), 0.0001,
		"Connection status gauge should be 0 after Disconnect")
}

// sanitizeClientID ensures the client ID is valid for MQTT brokers
func sanitizeClientID(id string) string {
	// Replace invalid characters with hyphen
	sanitized := strings.ReplaceAll(id, "/", "-")
	sanitized = strings.ReplaceAll(sanitized, " ", "-")
	sanitized = strings.ReplaceAll(sanitized, ".", "-")

	// Truncate to 23 characters if needed
	if len(sanitized) > 23 {
		sanitized = sanitized[:23]
	}

	return sanitized
}

// createTestClient is a helper function that creates and configures an MQTT client for testing purposes.
func createTestClient(t *testing.T, broker string) (Client, *observability.Metrics) {
	t.Helper()
	// Use test name as client ID to ensure uniqueness when running tests in parallel
	clientID := sanitizeClientID(t.Name())

	testSettings := &conf.Settings{
		Realtime: conf.RealtimeSettings{
			MQTT: conf.MQTTSettings{
				Broker:   broker,
				Username: "",
				Password: "",
			},
		},
	}
	testSettings.Main.Name = clientID
	metrics, err := observability.NewMetrics()
	require.NoError(t, err, "Failed to create metrics")

	client, err := NewClient(testSettings, metrics)
	require.NoError(t, err, "Failed to create MQTT client")

	return client, metrics
}

// TestNewClient_LWTTopicUsesStatusTopic verifies that the Last Will topic is
// built through StatusTopic, so a trailing-slash base topic yields
// "birdnet/status" and matches the availability topic HA sensors read. LWT and
// the discovered availability topics must be identical or HA never sees the node
// go offline.
func TestNewClient_LWTTopicUsesStatusTopic(t *testing.T) {
	t.Parallel()

	const base = "birdnet/"
	testSettings := &conf.Settings{
		Realtime: conf.RealtimeSettings{
			MQTT: conf.MQTTSettings{
				Broker: "tcp://localhost:1883",
				Topic:  base,
			},
		},
	}
	testSettings.Main.Name = sanitizeClientID(t.Name())
	testSettings.Realtime.MQTT.HomeAssistant.Enabled = true

	metrics, err := observability.NewMetrics()
	require.NoError(t, err, "Failed to create metrics")

	c, err := NewClient(testSettings, metrics)
	require.NoError(t, err, "Failed to create MQTT client")

	impl, ok := c.(*client)
	require.True(t, ok, "NewClient must return *client")
	assert.True(t, impl.config.LWT.Enabled, "LWT must be enabled when HA discovery is on")
	assert.Equal(t, StatusTopic(base), impl.config.LWT.Topic,
		"LWT topic must equal StatusTopic(base)")
	assert.Equal(t, "birdnet/status", impl.config.LWT.Topic,
		"trailing-slash base must not leave an empty topic level")
}

// TestTestStageStringNamesEachStage pins the stage names the connection test
// reports. The integration settings page shows them as stage titles.
func TestTestStageStringNamesEachStage(t *testing.T) {
	t.Parallel()

	want := map[TestStage]string{
		DNSResolution:  "DNS Resolution",
		TCPConnection:  "TCP Connection",
		MQTTConnection: "MQTT Connection",
		MessagePublish: "Message Publishing",
	}
	for stage, name := range want {
		assert.Equal(t, name, stage.String())
	}
}

// TestExtractBrokerHostname verifies the TLS ServerName hostname extraction
// across scheme-less and scheme-prefixed broker addresses. Scheme-less
// host:port addresses previously failed url.Parse with "first path segment in
// URL cannot contain colon" (or silently yielded an empty hostname).
func TestExtractBrokerHostname(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		broker       string
		wantHostname string
		wantErr      bool
	}{
		{"Scheme-less hostname with port", "mybroker:1883", "mybroker", false},
		{"Scheme-less IPv4 with port", "192.168.1.5:1883", "192.168.1.5", false},
		{"Scheme-less IPv6 with port", "[::1]:1883", "::1", false},
		{"Scheme-less bare hostname", "mybroker", "mybroker", false},
		{"tcp scheme with port", "tcp://mybroker:1883", "mybroker", false},
		{"ssl scheme with port", "ssl://host:8883", "host", false},
		{"mqtts scheme with IPv6", "mqtts://[2001:db8::1]:8883", "2001:db8::1", false},
		{"ws scheme with path", "ws://mybroker/mqtt", "mybroker", false},
		{"wss scheme with port and path", "wss://mybroker:8883/mqtt", "mybroker", false},
		{"Malformed bracketed host", "tcp://[malformed", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := &client{config: Config{Broker: tt.broker}}
			hostname, err := c.extractBrokerHostname()
			if tt.wantErr {
				require.Error(t, err, "extractBrokerHostname for %q expected an error", tt.broker)
				assert.Contains(t, err.Error(), "failed to parse broker URL for TLS config",
					"error message should describe the TLS parse failure")
				return
			}
			require.NoError(t, err, "extractBrokerHostname for %q unexpected error", tt.broker)
			assert.Equal(t, tt.wantHostname, hostname, "extractBrokerHostname for %q hostname mismatch", tt.broker)
		})
	}
}

// TestCheckConnectionCooldown tests the connection cooldown validation
func TestCheckConnectionCooldown(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                string
		lastAttempt         time.Duration // how long ago was last attempt
		cooldownPeriod      time.Duration
		expectError         bool
		expectedErrorSubstr string
	}{
		{
			name:           "No previous attempt",
			lastAttempt:    24 * time.Hour, // Very long ago
			cooldownPeriod: 5 * time.Second,
			expectError:    false,
		},
		{
			name:                "Recent attempt within cooldown",
			lastAttempt:         1 * time.Second, // Recent
			cooldownPeriod:      5 * time.Second,
			expectError:         true,
			expectedErrorSubstr: cooldownRejectedMsg,
		},
		{
			name:           "Attempt just after cooldown period",
			lastAttempt:    6 * time.Second, // Just outside cooldown
			cooldownPeriod: 5 * time.Second,
			expectError:    false,
		},
		{
			name:           "Zero cooldown period",
			lastAttempt:    1 * time.Second,
			cooldownPeriod: 0,
			expectError:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Create test client
			config := DefaultConfig()
			config.Broker = testExampleBroker
			config.ReconnectCooldown = tt.cooldownPeriod
			metrics, _ := observability.NewMetrics()
			c := &client{
				config:          config,
				metrics:         metrics.MQTT,
				lastConnAttempt: time.Now().Add(-tt.lastAttempt),
				reconnectStop:   make(chan struct{}),
			}

			// Create logger for test
			testLog := GetLogger().With(
				logger.String("broker", config.Broker),
				logger.String("client_id", config.ClientID))

			// Test the method - acquire read lock as required by the method
			c.mu.RLock()
			err := c.checkConnectionCooldownLocked(testLog)
			c.mu.RUnlock()

			// Verify results
			if tt.expectError {
				require.Error(t, err, "Expected error but got nil")
				assert.Contains(t, err.Error(), tt.expectedErrorSubstr, "Error message mismatch")
			} else {
				assert.NoError(t, err, "Expected no error")
			}
		})
	}
}

// TestConfigureClientOptions tests the MQTT client options configuration
func TestConfigureClientOptions(t *testing.T) {
	t.Parallel()

	const (
		username       = "testuser"
		connectTimeout = 10 * time.Second
		tlsHost        = "test.example.com"
		tlsBroker      = "ssl://" + tlsHost + ":8883"
	)

	tests := []struct {
		name        string
		setupConfig func(*Config)
		expectError bool
		errorSubstr string
		verifyOpts  func(*testing.T, *paho.ClientOptions)
	}{
		{
			name: "Basic configuration",
			setupConfig: func(c *Config) {
				c.Broker = testExampleBroker
				c.ClientID = testClientID
				c.Username = username
				c.Password = "testpass"
				c.ConnectTimeout = connectTimeout
			},
			expectError: false,
			verifyOpts: func(t *testing.T, opts *paho.ClientOptions) {
				t.Helper()
				assert.False(t, opts.AutoReconnect, "paho auto-reconnect must be off; the client reconnects itself")
				assert.False(t, opts.ConnectRetry, "paho connect retry must be off; the client retries itself")
				assert.True(t, opts.CleanSession, "Session should be clean")
				assert.Equal(t, testClientID, opts.ClientID)
				assert.Equal(t, username, opts.Username)
				assert.Equal(t, connectTimeout, opts.ConnectTimeout)
				assert.Nil(t, opts.TLSConfig, "TLS should be off")
			},
		},
		{
			name: "TLS configuration enabled but invalid cert",
			setupConfig: func(c *Config) {
				c.Broker = tlsBroker
				c.ClientID = testClientID
				c.TLS.Enabled = true
				c.TLS.CACert = "/nonexistent/ca.crt"
			},
			expectError: true,
			errorSubstr: "does not exist",
		},
		{
			name: "TLS configuration with InsecureSkipVerify",
			setupConfig: func(c *Config) {
				c.Broker = tlsBroker
				c.ClientID = testClientID
				c.TLS.Enabled = true
				c.TLS.InsecureSkipVerify = true
			},
			expectError: false,
			verifyOpts: func(t *testing.T, opts *paho.ClientOptions) {
				t.Helper()
				require.NotNil(t, opts.TLSConfig, "TLS config should be applied")
				assert.True(t, opts.TLSConfig.InsecureSkipVerify)
				assert.Equal(t, tlsHost, opts.TLSConfig.ServerName)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			runConfigureClientOptionsTest(t, tt.setupConfig, tt.expectError, tt.errorSubstr, tt.verifyOpts)
		})
	}
}

// runConfigureClientOptionsTest executes a single test case for configureClientOptions
func runConfigureClientOptionsTest(t *testing.T, setupConfig func(*Config), expectError bool, errorSubstr string, verifyOpts func(*testing.T, *paho.ClientOptions)) {
	t.Helper()
	config := DefaultConfig()
	setupConfig(&config)
	metrics, _ := observability.NewMetrics()
	c := &client{
		config:        config,
		metrics:       metrics.MQTT,
		reconnectStop: make(chan struct{}),
	}

	testLog := GetLogger().With(
		logger.String("broker", config.Broker),
		logger.String("client_id", config.ClientID))
	opts, err := c.configureClientOptions(testLog)

	verifyConfigureClientOptionsResult(t, opts, err, expectError, errorSubstr, verifyOpts)
}

// verifyConfigureClientOptionsResult verifies the result of configureClientOptions
func verifyConfigureClientOptionsResult(t *testing.T, opts *paho.ClientOptions, err error, expectError bool, errorSubstr string, verifyOpts func(*testing.T, *paho.ClientOptions)) {
	t.Helper()
	if expectError {
		require.Error(t, err, "Expected error but got nil")
		assert.Contains(t, strings.ToLower(err.Error()), strings.ToLower(errorSubstr), "Error message mismatch")
		return
	}

	require.NoError(t, err, "Expected no error")
	require.NotNil(t, opts, "Expected non-nil options")
	if verifyOpts != nil {
		verifyOpts(t, opts)
	}
}

// TestPerformDNSResolution tests the DNS resolution functionality
func TestPerformDNSResolution(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		broker      string
		expectError bool
		errorSubstr string
	}{
		{
			name:        "Valid hostname resolution",
			broker:      "tcp://localhost:1883",
			expectError: false,
		},
		{
			name:        "IP address (no DNS needed)",
			broker:      "tcp://8.8.8.8:1883",
			expectError: false,
		},
		{
			name:        "IPv6 address (no DNS needed)",
			broker:      "tcp://[::1]:1883",
			expectError: false,
		},
		{
			// Regression: scheme-less IPv4 previously failed url.Parse with
			// "first path segment in URL cannot contain colon".
			name:        "Scheme-less IPv4 (no DNS needed)",
			broker:      "8.8.8.8:1883",
			expectError: false,
		},
		{
			// Regression: scheme-less IPv6 literal previously failed url.Parse.
			name:        "Scheme-less IPv6 (no DNS needed)",
			broker:      "[::1]:1883",
			expectError: false,
		},
		{
			name:        "Invalid broker URL format",
			broker:      "invalid://[malformed",
			expectError: true,
			errorSubstr: "parse",
		},
		{
			name:        "Empty broker URL",
			broker:      "",
			expectError: true,
			errorSubstr: "lookup",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Create test client with config
			config := DefaultConfig()
			config.Broker = tt.broker
			metrics, _ := observability.NewMetrics()
			c := &client{
				config:        config,
				metrics:       metrics.MQTT,
				reconnectStop: make(chan struct{}),
			}

			// Create context with timeout
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			// Create logger for test
			testLog := GetLogger().With(
				logger.String("broker", config.Broker),
				logger.String("client_id", config.ClientID))

			// Test the method
			err := c.performDNSResolution(ctx, testLog)

			// Verify results
			if tt.expectError {
				require.Error(t, err, "Expected error but got nil")
				assert.Contains(t, strings.ToLower(err.Error()), strings.ToLower(tt.errorSubstr), "Error message mismatch")
			} else {
				assert.NoError(t, err, "Expected no error")
			}
		})
	}
}

// TestCalculateCancelTimeout tests the timeout calculation logic
func TestCalculateCancelTimeout(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		disconnectTimeout time.Duration
		expectedTimeout   uint
		description       string
	}{
		{
			name:              "Normal timeout calculation",
			disconnectTimeout: 5 * time.Second,
			expectedTimeout:   durationToMillisUint(CancelDisconnectTimeout), // min(1000, 5000/5) = min(1000, 1000) = 1000
			description:       "Standard case with reasonable timeout",
		},
		{
			name:              "Very short timeout",
			disconnectTimeout: 500 * time.Millisecond,
			expectedTimeout:   100, // min(1000, 500/5) = min(1000, 100) = 100
			description:       "Short timeout calculation: ms/5",
		},
		{
			name:              "Very large timeout",
			disconnectTimeout: 10 * time.Second,
			expectedTimeout:   durationToMillisUint(CancelDisconnectTimeout), // min(1000, 10000/5) = min(1000, 2000) = 1000
			description:       "Large timeout should be capped at minimum",
		},
		{
			name:              "Zero timeout",
			disconnectTimeout: 0,
			expectedTimeout:   durationToMillisUint(CancelDisconnectTimeout), // Should use minimum
			description:       "Zero timeout should use minimum safe value",
		},
		{
			name:              "Negative timeout",
			disconnectTimeout: -5 * time.Second,
			expectedTimeout:   durationToMillisUint(CancelDisconnectTimeout), // Should use minimum
			description:       "Negative timeout should use minimum safe value",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Create test client with the specified disconnect timeout
			config := DefaultConfig()
			config.DisconnectTimeout = tt.disconnectTimeout
			metrics, _ := observability.NewMetrics()
			c := &client{
				config:        config,
				metrics:       metrics.MQTT,
				reconnectStop: make(chan struct{}),
			}

			// Test the method
			result := c.calculateCancelTimeout()

			// Verify result
			assert.Equal(t, tt.expectedTimeout, result, tt.description)

			// Verify the result is never zero
			assert.NotZero(t, result, "Calculated timeout should never be zero")

			// Verify the result is reasonable (not more than minimum timeout)
			maxTimeout := durationToMillisUint(CancelDisconnectTimeout)
			assert.LessOrEqual(t, result, maxTimeout, "Calculated timeout should be at most minimum timeout")
		})
	}
}

// TestPerformConnectionAttempt tests the connection attempt functionality
func TestPerformConnectionAttempt(t *testing.T) {
	tests := []struct {
		name        string
		silent      bool // the row connects to a silent listener
		setupConfig func(cfg *Config, silentBroker string)
		errorSubstr string
	}{
		{
			name:        "Invalid broker URL",
			setupConfig: func(cfg *Config, _ string) { cfg.Broker = "invalid://malformed-url" },
			errorSubstr: "network Error",
		},
		{
			// The listener never answers, so the attempt fails on the short
			// connect timeout after the handshake has started.
			name:   "Connection timeout",
			silent: true,
			setupConfig: func(cfg *Config, silentBroker string) {
				cfg.Broker = silentBroker
				cfg.ConnectTimeout = shortConnectTimeout
				cfg.DisconnectTimeout = fastDisconnectTimeout
			},
			errorSubstr: "timeout",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var silentBroker string
			var accepted <-chan struct{}
			if tt.silent {
				silentBroker, accepted = startSilentListener(t)
			}
			c := newTestClient(t, func(cfg *Config) { tt.setupConfig(cfg, silentBroker) })
			testLog := GetLogger().With(
				logger.String("broker", c.config.Broker),
				logger.String("client_id", c.config.ClientID))

			opts, err := c.configureClientOptions(testLog)
			require.NoError(t, err, "configureClientOptions should succeed")

			err = c.performConnectionAttempt(t.Context(), paho.NewClient(opts), testLog)
			require.Error(t, err, "Expected error but got nil")
			assert.Contains(t, strings.ToLower(err.Error()), strings.ToLower(tt.errorSubstr), "Error message mismatch")
			if tt.silent {
				// The timeout must come from a stalled handshake, not from an
				// attempt that never dialed.
				requireAccepted(t, accepted, "The connection attempt never reached the listener")
			}
		})
	}
}

// TestConnectWithOptions verifies that the automatic reconnection bypasses cooldown
// while manual connections respect it.
func TestConnectWithOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		isAutoReconnect bool
	}{
		{name: "Manual connection respects cooldown", isAutoReconnect: false},
		{name: "Automatic reconnect bypasses cooldown", isAutoReconnect: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			broker, accepted := startSilentListener(t)
			c := newTestClient(t, func(cfg *Config) {
				cfg.Broker = broker
				cfg.ReconnectCooldown = longCooldown
				cfg.ConnectTimeout = shortConnectTimeout
				cfg.DisconnectTimeout = fastDisconnectTimeout
			})
			c.lastConnAttempt = time.Now()

			// The listener never answers, so both rows fail: the manual one
			// on the cooldown before dialing, the automatic one on the
			// connect timeout after reaching the listener.
			err := c.connectWithOptions(t.Context(), tt.isAutoReconnect)
			require.Error(t, err, "Connect to a silent listener should fail")
			if !tt.isAutoReconnect {
				assert.Contains(t, err.Error(), cooldownRejectedMsg)
				select {
				case <-accepted:
					assert.Fail(t, "A manual connect inside the cooldown should not dial the broker")
				default:
				}
			} else {
				assert.NotContains(t, err.Error(), cooldownRejectedMsg, "Automatic reconnect should skip the cooldown")
				requireAccepted(t, accepted, "Automatic reconnect never reached the listener")
			}
		})
	}
}

// TestTimeRoundingEdgeCase verifies that sub-second durations are handled correctly
// when rounding time for display in error messages. Each row runs in a
// testing/synctest bubble, where the clock does not advance on its own, so the
// elapsed time the cooldown check sees is exactly the row's offset.
func TestTimeRoundingEdgeCase(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                string
		lastAttempt         time.Duration // how long ago was last attempt
		expectedDisplayTime string        // expected time shown in error
	}{
		{
			name:                "Sub-second rounds to 1s",
			lastAttempt:         100 * time.Millisecond,
			expectedDisplayTime: "1s",
		},
		{
			name:                "Exactly 1 second",
			lastAttempt:         1 * time.Second,
			expectedDisplayTime: "1s",
		},
		{
			name:                "1.4 seconds rounds to 1s",
			lastAttempt:         1400 * time.Millisecond,
			expectedDisplayTime: "1s",
		},
		{
			name:                "1.5 seconds rounds to 2s",
			lastAttempt:         1500 * time.Millisecond,
			expectedDisplayTime: "2s",
		},
		{
			name:                "2.1 seconds rounds to 2s",
			lastAttempt:         2100 * time.Millisecond,
			expectedDisplayTime: "2s",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				// Create test client with cooldown that will trigger
				c := newTestClient(t, func(cfg *Config) { cfg.ReconnectCooldown = 5 * time.Second })
				c.lastConnAttempt = time.Now().Add(-tt.lastAttempt)

				testLog := GetLogger().With(
					logger.String("broker", c.config.Broker),
					logger.String("client_id", c.config.ClientID))

				// Test the checkConnectionCooldownLocked method
				c.mu.RLock()
				err := c.checkConnectionCooldownLocked(testLog)
				c.mu.RUnlock()

				// Should always error since we're within cooldown
				require.Error(t, err, "Expected error but got nil")

				// Check that the error message contains the expected rounded time
				expectedMsg := fmt.Sprintf("last attempt was %s ago", tt.expectedDisplayTime)
				assert.Contains(t, err.Error(), expectedMsg, "Error message should contain expected time")
			})
		})
	}
}

// TestCalculateBackoffDelay verifies exponential backoff delay calculation
func TestCalculateBackoffDelay(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		baseDelay time.Duration
		attempts  int
		expected  time.Duration
	}{
		{
			name:      "Zero attempts returns base delay",
			baseDelay: 1 * time.Second,
			attempts:  0,
			expected:  1 * time.Second,
		},
		{
			name:      "One attempt doubles delay",
			baseDelay: 1 * time.Second,
			attempts:  1,
			expected:  2 * time.Second,
		},
		{
			name:      "Two attempts quadruples delay",
			baseDelay: 1 * time.Second,
			attempts:  2,
			expected:  4 * time.Second,
		},
		{
			name:      "Three attempts gives 8x delay",
			baseDelay: 1 * time.Second,
			attempts:  3,
			expected:  8 * time.Second,
		},
		{
			name:      "Large attempts cap at MaxReconnectDelay",
			baseDelay: 1 * time.Second,
			attempts:  100,
			expected:  MaxReconnectDelay,
		},
		{
			name:      "Caps at boundary",
			baseDelay: 1 * time.Second,
			attempts:  20, // 2^20 seconds = ~1048576s, way past 5 min
			expected:  MaxReconnectDelay,
		},
		{
			name:      "Custom base delay",
			baseDelay: 500 * time.Millisecond,
			attempts:  1,
			expected:  1 * time.Second,
		},
		{
			name:      "Custom base delay caps correctly",
			baseDelay: 2 * time.Minute,
			attempts:  2, // 2min * 4 = 8min > MaxReconnectDelay (5min)
			expected:  MaxReconnectDelay,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := calculateBackoffDelay(tt.baseDelay, tt.attempts)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestHandleReconnectFailureErrorSuppression verifies that repeated identical
// connection errors are suppressed after the first occurrence.
func TestHandleReconnectFailureErrorSuppression(t *testing.T) {
	t.Parallel()

	metrics, err := observability.NewMetrics()
	require.NoError(t, err)

	config := DefaultConfig()
	config.Broker = testExampleBroker
	config.ClientID = testClientID

	c := &client{
		config:        config,
		metrics:       metrics.MQTT,
		reconnectStop: make(chan struct{}),
	}

	testLog := GetLogger().With(
		logger.String("broker", config.Broker),
		logger.String("client_id", config.ClientID))

	testErr := errors.NewStd("connection refused")

	// First failure should set state
	c.handleReconnectFailure(testLog, testErr)

	c.mu.RLock()
	assert.Equal(t, 1, c.reconnectAttempts, "First failure should increment attempts")
	assert.Equal(t, testErr.Error(), c.lastConnErrMsg, "Should store error message")
	assert.Equal(t, 1, c.connErrCount, "First occurrence count should be 1")
	assert.False(t, c.lastConnErrLogTime.IsZero(), "Should record log time")
	c.mu.RUnlock()

	// Backdate the log time to inside RepeatedErrorLogInterval. A logged
	// repeat would overwrite it with time.Now(), so an unchanged value shows
	// the repeat was suppressed.
	sentinel := time.Now().Add(-time.Minute)
	c.mu.Lock()
	c.lastConnErrLogTime = sentinel
	c.mu.Unlock()

	// Second failure with same error should increment count without logging
	c.handleReconnectFailure(testLog, testErr)

	c.mu.RLock()
	assert.Equal(t, 2, c.reconnectAttempts, "Second failure should increment attempts")
	assert.Equal(t, 2, c.connErrCount, "Same error should increment count")
	assert.Equal(t, sentinel, c.lastConnErrLogTime, "A suppressed repeat should not be logged")
	c.mu.RUnlock()

	// Failure with different error should reset suppression state
	differentErr := errors.NewStd("no route to host")
	c.handleReconnectFailure(testLog, differentErr)

	c.mu.RLock()
	assert.Equal(t, 3, c.reconnectAttempts, "Third failure should increment attempts")
	assert.Equal(t, differentErr.Error(), c.lastConnErrMsg, "Should update to new error message")
	assert.Equal(t, 1, c.connErrCount, "Different error should reset count to 1")
	c.mu.RUnlock()
}

// TestOnConnectResetsBackoffState verifies that successful connection resets
// all reconnection backoff state.
func TestOnConnectResetsBackoffState(t *testing.T) {
	t.Parallel()

	metrics, err := observability.NewMetrics()
	require.NoError(t, err)

	config := DefaultConfig()
	config.Broker = testExampleBroker
	config.ClientID = testClientID

	c := &client{
		config:             config,
		metrics:            metrics.MQTT,
		reconnectStop:      make(chan struct{}),
		reconnectAttempts:  5,
		lastConnErrMsg:     "some error",
		connErrCount:       3,
		lastConnErrLogTime: time.Now(),
	}

	// Create a mock paho client that reports as connected
	opts := paho.NewClientOptions()
	opts.AddBroker(testExampleBroker)
	opts.SetAutoReconnect(false)
	mockClient := paho.NewClient(opts)

	// Call onConnect (will fail to publish LWT since we're not really connected,
	// but it should still reset backoff state)
	c.onConnect(mockClient)

	c.mu.RLock()
	assert.Equal(t, 0, c.reconnectAttempts, "Should reset reconnect attempts")
	assert.Equal(t, 0, c.connErrCount, "Should reset error count")
	assert.Empty(t, c.lastConnErrMsg, "Should clear last error message")
	c.mu.RUnlock()
}

// TestPublishSuppressionWhileDisconnected verifies that publish attempts are
// suppressed while the client is in a known disconnected state, preventing
// Sentry event floods when the broker is unreachable.
func TestPublishSuppressionWhileDisconnected(t *testing.T) {
	t.Parallel()

	metrics, err := observability.NewMetrics()
	require.NoError(t, err)

	config := DefaultConfig()
	config.Broker = testExampleBroker
	config.ClientID = testClientID

	c := &client{
		config:        config,
		metrics:       metrics.MQTT,
		reconnectStop: make(chan struct{}),
	}

	t.Run("suppresses publishes after onConnectionLost", func(t *testing.T) {
		t.Parallel()

		localMetrics, localErr := observability.NewMetrics()
		require.NoError(t, localErr)

		localConfig := DefaultConfig()
		localConfig.Broker = testExampleBroker
		localConfig.ClientID = testClientID

		tc := &client{
			config:        localConfig,
			metrics:       localMetrics.MQTT,
			reconnectStop: make(chan struct{}),
		}

		// Simulate connection loss
		tc.mu.Lock()
		tc.disconnected = true
		tc.disconnectedSince = time.Now()
		tc.mu.Unlock()

		ctx := t.Context()

		// First publish should be suppressed (with warning logged)
		err := tc.publishInternal(ctx, "test/topic", "payload1", false)
		require.NoError(t, err, "Suppressed publish should return nil, not an error")

		tc.mu.RLock()
		assert.True(t, tc.publishSuppressed, "Should be marked as suppressed after first publish")
		assert.Equal(t, int64(1), tc.suppressedPublishCount, "Should count first suppressed publish")
		tc.mu.RUnlock()

		// Subsequent publishes should also be suppressed silently
		for range 10 {
			err = tc.publishInternal(ctx, "test/topic", "payload", false)
			require.NoError(t, err, "Suppressed publish should return nil")
		}

		tc.mu.RLock()
		assert.Equal(t, int64(11), tc.suppressedPublishCount, "Should count all suppressed publishes")
		tc.mu.RUnlock()
	})

	t.Run("onConnect resets suppression state", func(t *testing.T) {
		t.Parallel()

		localMetrics, localErr := observability.NewMetrics()
		require.NoError(t, localErr)

		localConfig := DefaultConfig()
		localConfig.Broker = testExampleBroker
		localConfig.ClientID = testClientID

		tc := &client{
			config:                 localConfig,
			metrics:                localMetrics.MQTT,
			reconnectStop:          make(chan struct{}),
			disconnected:           true,
			publishSuppressed:      true,
			suppressedPublishCount: 42,
			disconnectedSince:      time.Now().Add(-5 * time.Minute),
		}

		// Create a mock paho client
		opts := paho.NewClientOptions()
		opts.AddBroker(testExampleBroker)
		opts.SetAutoReconnect(false)
		mockClient := paho.NewClient(opts)

		// Simulate reconnection
		tc.onConnect(mockClient)

		tc.mu.RLock()
		assert.False(t, tc.disconnected, "Should clear disconnected flag")
		assert.False(t, tc.publishSuppressed, "Should clear publishSuppressed flag")
		assert.Equal(t, int64(0), tc.suppressedPublishCount, "Should reset suppressed count")
		tc.mu.RUnlock()
	})

	t.Run("not suppressed when connected", func(t *testing.T) {
		// When not disconnected, suppressPublishWhileDisconnected should return false
		c.mu.Lock()
		c.disconnected = false
		c.mu.Unlock()

		suppressed := c.suppressPublishWhileDisconnected("test/topic")
		assert.False(t, suppressed, "Should not suppress when connected")
	})

	t.Run("onConnectionLost sets disconnected state", func(t *testing.T) {
		t.Parallel()

		tc := newTestClient(t, nil)

		// Simulate connection loss
		tc.onConnectionLost(nil, errors.NewStd("connection refused"))

		tc.mu.RLock()
		assert.True(t, tc.disconnected, "Should set disconnected flag")
		assert.False(t, tc.publishSuppressed, "Should not be suppressed yet (no publish attempted)")
		assert.Equal(t, int64(0), tc.suppressedPublishCount, "Should start with zero suppressed count")
		assert.False(t, tc.disconnectedSince.IsZero(), "Should record disconnect time")
		tc.mu.RUnlock()
	})
}
