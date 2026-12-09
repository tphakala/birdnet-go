// client_tls_test.go: Tests for secure MQTT (TLS/SSL) functionality
//
//nolint:misspell // Mosquitto is the correct name of the MQTT broker, not a misspelling of Mosquito
package mqtt

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/observability"
)

const (
	// mosquittoTLSBroker is a public TLS broker address; the validation tests
	// fail on the missing certificate files before any connection attempt.
	mosquittoTLSBroker         = "tls://test.mosquitto.org:8883"
	tlsConfigValidationTimeout = 10 * time.Second
)

// runTLSConfigValidationTest executes a TLS config validation test case
func runTLSConfigValidationTest(t *testing.T, tlsSettings conf.MQTTTLSSettings, expectedError string) {
	t.Helper()

	settings := &conf.Settings{
		Realtime: conf.RealtimeSettings{
			MQTT: conf.MQTTSettings{
				Enabled: true,
				Broker:  mosquittoTLSBroker,
				TLS:     tlsSettings,
			},
		},
	}

	metrics, err := observability.NewMetrics()
	require.NoError(t, err, "Failed to create metrics")

	client, err := NewClient(settings, metrics)
	require.NoError(t, err, "Failed to create MQTT client")
	defer client.Disconnect()

	ctx, cancel := context.WithTimeout(t.Context(), tlsConfigValidationTimeout)
	defer cancel()

	err = client.Connect(ctx)
	require.Error(t, err, "Expected connection to fail with error containing: %s", expectedError)

	assert.Contains(t, err.Error(), expectedError, "Error message mismatch")
}

// TestTLSConfigValidation tests validation of TLS configuration options
func TestTLSConfigValidation(t *testing.T) {
	t.Parallel()

	t.Run("Invalid CA Certificate Path", func(t *testing.T) {
		t.Parallel()
		runTLSConfigValidationTest(t, conf.MQTTTLSSettings{
			Enabled: true,
			CACert:  "/nonexistent/ca.crt",
		}, "CA certificate file does not exist")
	})

	t.Run("Invalid Client Certificate Path", func(t *testing.T) {
		t.Parallel()
		runTLSConfigValidationTest(t, conf.MQTTTLSSettings{
			Enabled:    true,
			ClientCert: "/nonexistent/client.crt",
			ClientKey:  "/nonexistent/client.key",
		}, "client certificate file does not exist")
	})
}
