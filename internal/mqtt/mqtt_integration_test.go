//go:build integration

// Package mqtt_test provides integration tests for the MQTT client using a real Mosquitto broker
// managed by testcontainers. These tests verify the client against a real broker:
// connect and disconnect, the reconnect cooldown, publishing, retained messages,
// and the multi-stage connection test.
//
//nolint:misspell // Mosquitto is the official Eclipse project name
package mqtt_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"testing"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/mqtt"
	"github.com/tphakala/birdnet-go/internal/observability"
	"github.com/tphakala/birdnet-go/internal/testutil/containers"
)

// integrationTestTopic is the base topic used across integration tests.
const integrationTestTopic = "birdnet-go/integration-test"

var mqttBroker *containers.MosquittoContainer

func TestMain(m *testing.M) {
	if code, skip := containers.SkipTestMainIfContainerRuntimeUnavailable(); skip {
		os.Exit(code)
	}
	ctx := context.Background() //nolint:gocritic // TestMain has no *testing.T for t.Context()

	var err error
	mqttBroker, err = containers.NewMosquittoContainer(ctx, nil)
	if err != nil {
		panic("failed to create MQTT broker: " + err.Error())
	}

	code := m.Run()

	_ = mqttBroker.Terminate(context.Background()) //nolint:gocritic // TestMain has no *testing.T for t.Context()
	os.Exit(code)
}

// createIntegrationClient creates an MQTT client configured against the test broker.
func createIntegrationClient(t *testing.T, opts ...func(*conf.Settings)) (mqtt.Client, *observability.Metrics) {
	t.Helper()

	brokerURL := mqttBroker.GetBrokerURL(t)

	settings := &conf.Settings{}
	settings.Realtime.MQTT.Broker = brokerURL
	settings.Main.Name = fmt.Sprintf("test-%s", t.Name())

	for _, opt := range opts {
		opt(settings)
	}

	metrics, err := observability.NewMetrics()
	require.NoError(t, err, "failed to create metrics")

	client, err := mqtt.NewClient(settings, metrics)
	require.NoError(t, err, "failed to create MQTT client")

	return client, metrics
}

// createRawPahoClient creates a raw Paho MQTT client for pub/sub verification.
func createRawPahoClient(t *testing.T, clientID string, opts ...func(*paho.ClientOptions)) paho.Client {
	t.Helper()

	brokerURL := mqttBroker.GetBrokerURL(t)

	pahoOpts := paho.NewClientOptions()
	pahoOpts.AddBroker(brokerURL)
	pahoOpts.SetClientID(clientID)
	pahoOpts.SetConnectTimeout(10 * time.Second)
	pahoOpts.SetAutoReconnect(false)
	pahoOpts.SetCleanSession(true)

	for _, opt := range opts {
		opt(pahoOpts)
	}

	client := paho.NewClient(pahoOpts)
	token := client.Connect()
	require.True(t, token.WaitTimeout(10*time.Second), "raw client connect timeout")
	require.NoError(t, token.Error(), "raw client connect failed")

	t.Cleanup(func() {
		client.Disconnect(250)
	})

	return client
}

// --- Connection Tests ---

func TestMQTTIntegration_ConnectAndDisconnect(t *testing.T) {
	client, _ := createIntegrationClient(t)

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	// Connect
	err := client.Connect(ctx)
	require.NoError(t, err, "connect should succeed")
	assert.True(t, client.IsConnected(), "client should be connected")

	// Disconnect
	client.Disconnect()
	assert.False(t, client.IsConnected(), "client should be disconnected")
}

func TestMQTTIntegration_ConnectRejectsCooldown(t *testing.T) {
	client, _ := createIntegrationClient(t)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Connect and immediately disconnect
	err := client.Connect(ctx)
	require.NoError(t, err)
	client.Disconnect()

	// Try connecting again immediately: should be rejected by cooldown
	err = client.Connect(ctx)
	require.Error(t, err, "rapid reconnect should be rejected by cooldown")
	assert.Contains(t, err.Error(), "connection attempt too recent")
}

// --- Publish Tests ---

func TestMQTTIntegration_PublishAndReceive(t *testing.T) {
	client, _ := createIntegrationClient(t, func(s *conf.Settings) {
		s.Realtime.MQTT.Topic = integrationTestTopic
	})

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	err := client.Connect(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { client.Disconnect() })

	// Create a raw subscriber to verify the message arrives
	topic := integrationTestTopic + "/test-publish"
	received := make(chan string, 1)

	subscriber := createRawPahoClient(t, "integration-subscriber")
	token := subscriber.Subscribe(topic, 1, func(_ paho.Client, msg paho.Message) {
		received <- string(msg.Payload())
	})
	require.True(t, token.WaitTimeout(5*time.Second))
	require.NoError(t, token.Error())

	// Publish via the BirdNET-Go client
	payload := `{"test": true, "time": "` + time.Now().Format(time.RFC3339) + `"}`
	err = client.Publish(ctx, topic, payload)
	require.NoError(t, err, "publish should succeed")

	// Verify message was received
	select {
	case msg := <-received:
		assert.Equal(t, payload, msg, "received message should match published payload")
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for published message")
	}
}

func TestMQTTIntegration_PublishWithRetain(t *testing.T) {
	client, _ := createIntegrationClient(t)

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	err := client.Connect(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { client.Disconnect() })

	retainTopic := integrationTestTopic + "/retained"
	payload := "retained-message-" + time.Now().Format(time.RFC3339Nano)

	// Publish with retain
	err = client.PublishWithRetain(ctx, retainTopic, payload, true)
	require.NoError(t, err)

	// New subscriber should receive the retained message
	received := make(chan string, 1)
	subscriber := createRawPahoClient(t, "retain-verifier")
	token := subscriber.Subscribe(retainTopic, 1, func(_ paho.Client, msg paho.Message) {
		if msg.Retained() {
			received <- string(msg.Payload())
		}
	})
	require.True(t, token.WaitTimeout(5*time.Second))
	require.NoError(t, token.Error())

	select {
	case msg := <-received:
		assert.Equal(t, payload, msg, "retained message should be delivered to new subscriber")
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for retained message")
	}

	// Clean up retained message
	clearToken := subscriber.Publish(retainTopic, 0, true, []byte{})
	require.True(t, clearToken.WaitTimeout(5*time.Second))
}

// --- TestConnection Multi-Stage Test ---

func TestMQTTIntegration_TestConnection(t *testing.T) {
	client, _ := createIntegrationClient(t, func(s *conf.Settings) {
		s.Realtime.MQTT.Topic = integrationTestTopic
	})
	t.Cleanup(client.Disconnect)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Close the channel when TestConnection returns, so a failed stage ends
	// the loop at once and the test never returns while the run is active.
	resultChan := make(chan mqtt.TestResult, 20)
	go func() {
		defer close(resultChan)
		client.TestConnection(ctx, resultChan)
	}()

	stages := make(map[string]bool)
	for result := range resultChan {
		t.Logf("Stage: %s | Success: %v | Message: %s", result.Stage, result.Success, result.Message)
		if result.IsProgress {
			continue
		}
		assert.True(t, result.Success, "stage %q should succeed: %s", result.Stage, result.Error)
		stages[result.Stage] = true
	}

	for _, stage := range []mqtt.TestStage{mqtt.TCPConnection, mqtt.MQTTConnection, mqtt.MessagePublish} {
		assert.True(t, stages[stage.String()], "should have a %s result", stage)
	}
	// The DNS stage runs only when the broker host is not an IP literal.
	wantDNS := net.ParseIP(mqttBroker.GetHost()) == nil
	assert.Equal(t, wantDNS, stages[mqtt.DNSResolution.String()], "DNS Resolution stage presence")
}
