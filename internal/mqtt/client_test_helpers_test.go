// client_test_helpers_test.go: shared fixtures for the MQTT client unit tests.

package mqtt

import (
	"net"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/observability/metrics"
)

const (
	// refusedBroker points at a privileged port nothing listens on. The kernel
	// never hands port 1 out as an ephemeral port, so a parallel test cannot
	// bind it and every connect is refused at once.
	refusedBroker = "tcp://127.0.0.1:1"
	// emptyHostBroker has an empty host, so the DNS lookup fails with "no such
	// host" before any I/O. Port 1 keeps a skipped DNS stage from reaching a
	// local broker.
	emptyHostBroker = "tcp://:1"
	// fastDisconnectTimeout keeps the cancel quiesce of an aborted connect
	// attempt short (calculateCancelTimeout gives a fifth of it).
	fastDisconnectTimeout = 50 * time.Millisecond
	// refusedConnectTimeout bounds a connect to refusedBroker on hosts that
	// retry a refused loopback connect instead of failing at once.
	refusedConnectTimeout = time.Second
	// listenerWaitBound bounds every wait on a silent listener or a connect
	// result, so a regression fails the test instead of hanging it.
	listenerWaitBound = 5 * time.Second
	// shortConnectTimeout is below MinConnectTimeout, so a connect attempt
	// against a silent listener fails with a timeout error.
	shortConnectTimeout = 100 * time.Millisecond
	// brokerWaitBound and brokerPollInterval bound the wait for a broker
	// callback that paho runs in its own goroutine.
	brokerWaitBound    = 5 * time.Second
	brokerPollInterval = 5 * time.Millisecond
	// cooldownRejectedMsg is the start of the error a manual connect returns
	// inside the reconnect cooldown.
	cooldownRejectedMsg = "connection attempt too recent"
	// longCooldown keeps a test inside the reconnect cooldown however slowly
	// the runner executes it.
	longCooldown = time.Hour
)

// newTestClient builds a client with a long reconnect delay, so an armed
// reconnect timer never fires during a test unless configure shortens it.
// Cleanup stops the reconnect machinery without calling Disconnect, which
// would dereference the nil paho client inside a stubPahoClient. Inside
// synctest.Test, pass the bubble's t so the cleanup runs in the bubble.
func newTestClient(t *testing.T, configure func(*Config)) *client {
	t.Helper()

	config := DefaultConfig()
	config.Broker = testExampleBroker
	config.ClientID = testClientID
	config.ReconnectDelay = time.Hour
	if configure != nil {
		configure(&config)
	}

	// A fresh registry gives the client its own counters without the
	// process-wide setup that observability.NewMetrics performs, so parallel
	// tests and synctest bubbles share no global state through the fixture.
	mqttMetrics, err := metrics.NewMQTTMetrics(prometheus.NewRegistry())
	require.NoError(t, err)

	c := &client{
		config:        config,
		metrics:       mqttMetrics,
		reconnectStop: make(chan struct{}),
	}

	t.Cleanup(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		select {
		case <-c.reconnectStop:
		default:
			close(c.reconnectStop)
		}
		if c.reconnectTimer != nil {
			c.reconnectTimer.Stop()
			c.reconnectTimer = nil
		}
	})

	return c
}

// startSilentListener accepts TCP connections on a loopback port and never
// answers them, so an MQTT handshake against it hangs until its own deadline.
// The returned channel receives a signal when a connection is accepted; it
// holds one pending signal, and accepts made while it is full are not
// signalled. Cleanup closes the listener and every accepted connection.
func startSilentListener(t *testing.T) (broker string, accepted <-chan struct{}) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	acceptedCh := make(chan struct{}, 1)
	var (
		mu    sync.Mutex
		conns []net.Conn
		wg    sync.WaitGroup
	)
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
			select {
			case acceptedCh <- struct{}{}:
			default:
			}
		}
	})

	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})

	return "tcp://" + ln.Addr().String(), acceptedCh
}

// requireAccepted fails the test unless the silent listener behind accepted
// receives a connection within listenerWaitBound.
func requireAccepted(t *testing.T, accepted <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-accepted:
	case <-time.After(listenerWaitBound):
		require.FailNow(t, msg)
	}
}
