// connection_probe.go implements the BirdWeather "Test Connection" feature exposed in
// the Settings UI: it probes API connectivity, authentication, soundscape upload, and
// detection posting. This is production code, not Go test helpers (the file is
// deliberately not named *_test.go so it is included in normal builds).
package birdweather

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/httpclient"
	"github.com/tphakala/birdnet-go/internal/logger"
)

// Rate limiting constants
const (
	// Minimum time between test submissions (1 minute)
	minTestInterval = 1 * time.Minute
)

// Test configuration defaults
const (
	// defaultFailureProbability is the default probability for simulated failures
	defaultFailureProbability = 0.5

	// defaultMinDelayMs is the default minimum delay in milliseconds for simulated delays
	defaultMinDelayMs = 500

	// defaultMaxDelayMs is the default maximum delay in milliseconds for simulated delays
	defaultMaxDelayMs = 3000
)

// Audio constants for test data generation
const (
	// testAudioSampleRate is the sample rate for test audio data (48kHz)
	testAudioSampleRate = 48000

	// testAudioBytesPerSample is the number of bytes per audio sample (16-bit = 2 bytes)
	testAudioBytesPerSample = 2

	// testAudioDurationFraction is the fraction of a second for test audio (0.5 seconds)
	testAudioDurationFraction = 2 // sampleRate / 2 = 0.5 seconds
)

// generateTestSoundscape creates a small test soundscape (500ms of silence)
// This is used in multiple test functions to avoid code duplication
func generateTestSoundscape() Soundscape {
	numSamples := testAudioSampleRate / testAudioDurationFraction // 0.5 seconds
	return Soundscape{
		PCMData:    make([]byte, numSamples*testAudioBytesPerSample),
		SampleRate: testAudioSampleRate,
	}
}

// newSecureHTTPClient creates an HTTP client for one-shot connectivity and
// authentication probes (a single HEAD/GET per call). It clones
// http.DefaultTransport (per golang/go#26013) to inherit proxy support, dial
// timeouts, and other production defaults. Keep-alives are disabled: without
// this the probe's persistent connection (and its read/write loops) would
// linger in the idle pool after the request, outliving the probe as leaked
// goroutines.
func newSecureHTTPClient(timeout time.Duration) *http.Client {
	transport := httpclient.CloneDefaultTransport()
	transport.DisableKeepAlives = true
	// Client.Timeout cannot interrupt in-flight dials (transport uses WithoutCancel),
	// so we bound the dial independently to match the probe timeout.
	transport.DialContext = (&net.Dialer{Timeout: timeout}).DialContext
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
	}
}

// HTTP status code constants for testing
const (
	// httpStatusClientError is the threshold for client error status codes
	httpStatusClientError = 400

	// httpStatusUnauthorized is the 401 status code
	httpStatusUnauthorized = 401

	// httpStatusForbidden is the 403 status code
	httpStatusForbidden = 403

	// httpStatusNotFound is the 404 status code
	httpStatusNotFound = 404
)

// DNS Fallback resolvers
var fallbackDNSResolvers = []string{
	"1.1.1.1:53", // Cloudflare
	"8.8.8.8:53", // Google
	"9.9.9.9:53", // Quad9
}

// resultContext is used to pass result IDs through context
type resultContext struct {
	ID string
}

// Define a custom type for the context key to avoid collisions
type contextKey int

// Define the key constant
const resultIDKey contextKey = iota

// Global rate limiter state
var (
	lastTestTime  time.Time
	rateLimiterMu sync.Mutex
)

// maskURLForLogging masks sensitive BirdWeatherID tokens in URLs for safe logging
// This is a package-level function for use in testing code
func maskURLForLogging(urlStr, birdweatherID string) string {
	if birdweatherID == "" {
		return urlStr
	}
	return strings.ReplaceAll(urlStr, birdweatherID, "***")
}

// checkRateLimit returns error if tests are being run too frequently
func checkRateLimit() error {
	rateLimiterMu.Lock()
	defer rateLimiterMu.Unlock()

	// If this is the first test or enough time has passed, allow it
	if lastTestTime.IsZero() || time.Since(lastTestTime) >= minTestInterval {
		// Update the last test time and allow this test
		lastTestTime = time.Now()
		return nil
	}

	// Calculate time until next allowed test
	nextAllowedTime := lastTestTime.Add(minTestInterval)
	expiryTime := nextAllowedTime.Unix()

	return fmt.Errorf("rate limit exceeded: please wait before testing again|%d", expiryTime)
}

// tryFallbackResolver attempts DNS resolution using a single fallback resolver.
// Returns resolved IPs and nil error on success, or nil IPs and error on failure.
// Returns nil, nil if no records found (not an error, just empty result).
func tryFallbackResolver(ctx context.Context, hostname, resolver string) ([]net.IP, error) {
	log := GetLogger()

	r := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			d := net.Dialer{Timeout: dnsResolverTimeout}
			return d.DialContext(ctx, network, resolver)
		},
	}

	// Cap per-attempt timeout to remaining context budget
	attemptTimeout := dnsLookupTimeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, ctx.Err()
		}
		if remaining < attemptTimeout {
			attemptTimeout = remaining
		}
	}

	childCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
	fallbackIPs, err := r.LookupIPAddr(childCtx, hostname)
	cancel()

	if err != nil {
		log.Debug("Fallback DNS resolution failed",
			logger.String("resolver", resolver),
			logger.String("hostname", hostname),
			logger.Error(err))
		return nil, err
	}

	if len(fallbackIPs) == 0 {
		log.Debug("Fallback DNS returned no records",
			logger.String("resolver", resolver),
			logger.String("hostname", hostname))
		return nil, nil
	}

	// Convert IPAddr to IP
	result := make([]net.IP, len(fallbackIPs))
	for i, addr := range fallbackIPs {
		result[i] = addr.IP
	}
	log.Info("Successfully resolved using fallback DNS",
		logger.String("hostname", hostname),
		logger.String("resolver", resolver),
		logger.Any("ips", result))
	return result, nil
}

// resolveDNSWithFallback attempts to resolve a hostname using fallback DNS servers if the OS resolver fails.
// It uses shorter timeouts per DNS server to avoid long waits when multiple servers are unreachable.
// The provided context allows callers to control overall timeout and cancellation.
func resolveDNSWithFallback(ctx context.Context, hostname string) ([]net.IP, error) {
	log := GetLogger()

	// First try the standard resolver with context-based timeout
	// Create a child context with systemDNSTimeout, but respect parent cancellation
	dnsCtx, cancel := context.WithTimeout(ctx, systemDNSTimeout)
	defer cancel()

	// Use net.DefaultResolver.LookupIP which supports context cancellation
	ips, err := net.DefaultResolver.LookupIP(dnsCtx, "ip", hostname)
	if err == nil && len(ips) > 0 {
		return ips, nil
	}

	// Log the error with appropriate context
	// Go 1.23+: Better timeout detection via errors.Is(err, context.DeadlineExceeded)
	if err != nil {
		if isDNSTimeout(err) {
			log.Warn("Standard DNS resolution timed out (likely multiple unreachable DNS servers)",
				logger.String("hostname", hostname),
				logger.Duration("timeout", systemDNSTimeout))
		} else {
			log.Warn("Standard DNS resolution failed",
				logger.String("hostname", hostname),
				logger.Error(err))
		}
	}

	log.Info("Attempting to resolve using fallback DNS servers", logger.String("hostname", hostname))

	// Try each fallback resolver with shorter, independent timeouts
	var lastErr error
	for _, resolver := range fallbackDNSResolvers {
		// Check context before attempting
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		ips, err := tryFallbackResolver(ctx, hostname, resolver)
		if err != nil {
			lastErr = err
			continue
		}
		if ips != nil {
			return ips, nil
		}
	}

	// Preserve context error if that's why we failed
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// Return with root cause if available for better diagnostics
	if lastErr != nil {
		return nil, fmt.Errorf("failed to resolve %s with all DNS resolvers (system + %d fallback servers): %w", hostname, len(fallbackDNSResolvers), lastErr)
	}
	return nil, fmt.Errorf("failed to resolve %s with all DNS resolvers (system + %d fallback servers)", hostname, len(fallbackDNSResolvers))
}

// TestConfig encapsulates test configuration for artificial delays and failures
type TestConfig struct {
	// Set to true to enable artificial delays and random failures
	Enabled bool
	// Internal flag to enable random failures (for testing UI behavior)
	RandomFailureMode bool
	// Probability of failure for each stage (0.0 - 1.0)
	FailureProbability float64
	// Min and max artificial delay in milliseconds
	MinDelay int
	MaxDelay int
	// Thread-safe random number generator
	rng *rand.Rand
	mu  sync.Mutex
}

// Default test configuration instance
var testConfig = &TestConfig{
	Enabled:            false,
	RandomFailureMode:  false,
	FailureProbability: defaultFailureProbability,
	MinDelay:           defaultMinDelayMs,
	MaxDelay:           defaultMaxDelayMs,
	rng:                rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(time.Now().UnixNano()))), //nolint:gosec // G404: weak randomness acceptable for test utilities, not security-critical
}

// simulateDelay adds an artificial delay
func simulateDelay() {
	if !testConfig.Enabled {
		return
	}
	testConfig.mu.Lock()
	delay := testConfig.rng.IntN(testConfig.MaxDelay-testConfig.MinDelay) + testConfig.MinDelay
	testConfig.mu.Unlock()
	time.Sleep(time.Duration(delay) * time.Millisecond)
}

// simulateFailure returns true if the test should fail
func simulateFailure() bool {
	if !testConfig.Enabled || !testConfig.RandomFailureMode {
		return false
	}
	testConfig.mu.Lock()
	defer testConfig.mu.Unlock()
	return testConfig.rng.Float64() < testConfig.FailureProbability
}

// TestResult represents the result of a BirdWeather test
type TestResult struct {
	Success         bool   `json:"success"`
	Stage           string `json:"stage"`
	Message         string `json:"message"`
	Error           string `json:"error,omitempty"`
	IsProgress      bool   `json:"isProgress,omitempty"`
	State           string `json:"state,omitempty"`           // Current state: running, completed, failed, timeout
	Timestamp       string `json:"timestamp,omitempty"`       // ISO8601 timestamp of the result
	ResultID        string `json:"resultId,omitempty"`        // Optional ID for test results like soundscapeID
	RateLimitExpiry int64  `json:"rateLimitExpiry,omitempty"` // Unix timestamp for when rate limit expires
}

// TestStage represents a stage in the BirdWeather test process
type TestStage int

const (
	APIConnectivity TestStage = iota
	Authentication
	SoundscapeUpload
	DetectionPost
)

// String returns the string representation of a test stage
func (s TestStage) String() string {
	switch s {
	case APIConnectivity:
		return "API Connectivity"
	case Authentication:
		return "Authentication"
	case SoundscapeUpload:
		return "Soundscape Upload"
	case DetectionPost:
		return "Detection Post"
	default:
		return "Unknown Stage"
	}
}

// Timeout constants for various test stages
// These timeouts account for potential DNS resolution delays in Docker/containerized environments
// where multiple DNS servers may be configured and the first server(s) might be unreachable,
// causing sequential timeout attempts (typically 5 seconds per DNS server).
const (
	apiTimeout    = 15 * time.Second // Increased to handle multiple DNS server timeouts
	authTimeout   = 15 * time.Second // Increased to handle multiple DNS server timeouts
	uploadTimeout = 30 * time.Second // Increased for encoding + DNS resolution
	postTimeout   = 15 * time.Second // Increased to handle multiple DNS server timeouts

	// DNS-specific timeouts
	// Linux default DNS timeout is 5s per server. With multiple DNS servers configured,
	// total time can be 5s × N servers. We allow time for 2 server attempts (10s).
	systemDNSTimeout = 10 * time.Second // Maximum wait for system DNS (allows 2 × 5s server attempts)

	// Per-server timeouts for fallback DNS resolution
	// Set to 5s to match Linux default and allow each DNS server a full timeout attempt
	dnsResolverTimeout = 5 * time.Second // Per-server connection timeout: matches Linux DNS default
	dnsLookupTimeout   = 5 * time.Second // Per-lookup timeout: allows one full DNS server attempt
)

// networkTest represents a generic network test function
type birdweatherTest func(context.Context) error

// runTest executes a BirdWeather test with proper timeout and cleanup
func runTest(ctx context.Context, stage TestStage, test birdweatherTest) TestResult {
	// Add simulated delay if enabled
	simulateDelay()

	// Check for simulated failure
	if simulateFailure() {
		return TestResult{
			Success: false,
			Stage:   stage.String(),
			Error:   fmt.Sprintf("simulated %s failure", stage),
			Message: fmt.Sprintf("Failed to perform %s", stage),
		}
	}

	// Create buffered channel for test result
	resultChan := make(chan error, 1)

	// Create a context with a value to pass back the result ID
	ctx = context.WithValue(ctx, resultIDKey, &resultContext{})

	// Run the test in a goroutine
	go func() {
		resultChan <- test(ctx)
	}()

	// Wait for either test completion or context cancellation
	select {
	case <-ctx.Done():
		// Provide more helpful timeout error message
		timeoutMsg := fmt.Sprintf("%s operation timed out. If using Docker, this may be caused by DNS resolution delays from unreachable DNS servers in /etc/resolv.conf", stage)
		return TestResult{
			Success: false,
			Stage:   stage.String(),
			Error:   "operation timeout",
			Message: timeoutMsg,
		}
	case err := <-resultChan:
		if err != nil {
			return TestResult{
				Success: false,
				Stage:   stage.String(),
				Error:   err.Error(),
				Message: fmt.Sprintf("Failed to perform %s", stage),
			}
		}
	}

	// Get any result ID from the context
	var resultID string
	if rc, ok := ctx.Value(resultIDKey).(*resultContext); ok && rc != nil {
		resultID = rc.ID
	}

	// Create appropriate success message based on the stage
	var message string
	switch stage {
	case SoundscapeUpload:
		message = fmt.Sprintf("Successfully uploaded test soundscape (0.5 second silent audio) to BirdWeather. This recording should appear on your BirdWeather station at %s.", time.Now().Format("Jan 2, 2006 at 15:04:05"))
	case DetectionPost:
		message = "Successfully posted test detection to BirdWeather: Whooper Swan (Cygnus cygnus) with unlikely confidence."
	default:
		message = fmt.Sprintf("Successfully completed %s", stage)
	}

	return TestResult{
		Success:  true,
		Stage:    stage.String(),
		Message:  message,
		ResultID: resultID,
	}
}

// testAPIConnectivity tests basic connectivity to the BirdWeather API
//
//nolint:gocognit // Complexity justified: connectivity testing requires multiple fallback attempts and error handling paths
func (b *BwClient) testAPIConnectivity(ctx context.Context) TestResult {
	log := GetLogger()

	apiCtx, apiCancel := context.WithTimeout(ctx, apiTimeout)
	defer apiCancel()

	return runTest(apiCtx, APIConnectivity, func(ctx context.Context) error {
		// Define the API endpoint URL
		apiEndpoint := "https://app.birdweather.com/api/v1"

		// Parse URL to extract the hostname
		parsedURL, err := url.Parse(apiEndpoint)
		if err != nil {
			return fmt.Errorf("invalid API endpoint URL: %w", err)
		}
		hostname := parsedURL.Hostname()

		// First attempt: Use standard HTTP client
		log.Info("Testing connectivity to BirdWeather API", logger.String("endpoint", apiEndpoint))
		err = tryAPIConnection(ctx, apiEndpoint)

		// If first attempt fails with DNS error, try fallback DNS resolution
		if err != nil {
			if isDNSError(err) {
				log.Warn("DNS resolution failed, attempting fallback", logger.Error(err))

				// Attempt DNS resolution with fallback resolvers
				ips, resolveErr := resolveDNSWithFallback(ctx, hostname)
				if resolveErr != nil {
					return fmt.Errorf("failed to connect to BirdWeather API: %w - could not resolve the BirdWeather API hostname", err)
				}

				// If fallback DNS succeeded, it means the system DNS is incorrectly configured
				// We don't connect directly with IP as that would cause HTTPS certificate validation issues
				log.Info("Fallback DNS successfully resolved while system DNS failed",
					logger.String("hostname", hostname))
				log.Warn("This indicates your system DNS is incorrectly configured")

				// Log the resolved IPs for debugging
				ipStrings := make([]string, len(ips))
				for i, ip := range ips {
					ipStrings[i] = ip.String()
				}
				log.Debug("Resolved IPs using fallback DNS", logger.String("ips", strings.Join(ipStrings, ", ")))

				// Try connecting again with the original FQDN - this may work if the DNS
				// resolution failure was transient or if the fallback resolution affected DNS cache
				log.Info("Retrying connection with original hostname after fallback DNS resolution")
				retryErr := tryAPIConnection(ctx, apiEndpoint)
				if retryErr == nil {
					log.Info("Successfully connected to BirdWeather API after fallback DNS resolution")
					return nil
				}

				// Both attempts failed
				return fmt.Errorf("failed to connect to BirdWeather API: %w - System DNS failed but fallback DNS resolved the hostname. This indicates your system DNS resolver is misconfigured or has unreachable DNS servers. If using Docker, check /etc/resolv.conf for unreachable nameservers. Consider removing unreachable DNS servers or increasing timeout values", err)
			}

			// Not a DNS error, return the original error
			return err
		}

		return nil
	})
}

// Helper function to check if an error is DNS-related
// Go 1.23+ improvement: DNSError now wraps timeout and cancellation errors,
// so we can use errors.Is for more reliable detection
func isDNSError(err error) bool {
	if err == nil {
		return false
	}

	// Check if it's a DNSError type
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return true
	}

	// Check for URL errors with lookup operation
	if urlErr, ok := errors.AsType[*url.Error](err); ok && strings.HasPrefix(urlErr.Op, "lookup") {
		return true
	}

	// Minimal fallback to string matching only for clear DNS-specific patterns
	// Avoid broad matches like "network" or "dial tcp" that can match non-DNS errors
	s := err.Error()
	return strings.Contains(s, "no such host") || strings.Contains(s, "lookup ")
}

// isDNSTimeout checks if a DNS error was caused by a timeout
// Go 1.23+ feature: DNSError now wraps context.DeadlineExceeded
func isDNSTimeout(err error) bool {
	if err == nil {
		return false
	}

	// Go 1.23+: DNSError wraps timeout errors
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}

	// Also check for net.Error timeout
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return true
	}

	return false
}

// Helper function to replace hostname with IP in URL
func replaceHostWithIP(urlStr, ip string) string {
	parsedURL, err := url.Parse(urlStr)
	if err != nil {
		return urlStr // return original if parsing fails
	}

	// Keep track of original port if specified
	port := parsedURL.Port()
	if port != "" {
		parsedURL.Host = ip + ":" + port
	} else {
		parsedURL.Host = ip
	}

	return parsedURL.String()
}

// tryAPIConnection attempts to connect to the API endpoint
func tryAPIConnection(ctx context.Context, apiEndpoint string, hostHeader ...string) error {
	log := GetLogger()

	req, err := http.NewRequestWithContext(ctx, "HEAD", apiEndpoint, http.NoBody)
	if err != nil {
		return err
	}

	// Set User-Agent
	req.Header.Set("User-Agent", "BirdNET-Go")

	// If host header is provided (for IP direct connections), set it
	if len(hostHeader) > 0 && hostHeader[0] != "" {
		req.Host = hostHeader[0]
	}

	// Create a temporary HTTP client with a shorter timeout for this test
	client := newSecureHTTPClient(apiTimeout)
	defer client.CloseIdleConnections() // golang/go#26563: eagerly tear down transport goroutines so goleak doesn't flag them

	resp, err := client.Do(req)
	if err != nil {
		if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
			return fmt.Errorf("API connectivity test timed out: %w", err)
		}
		// Check if this is a DNS error
		if isDNSError(err) {
			return fmt.Errorf("failed to connect to BirdWeather API: %w - could not resolve the BirdWeather API hostname", err)
		}
		return fmt.Errorf("failed to connect to BirdWeather API: %w", err)
	}
	defer closeResponseBody(resp)

	if resp.StatusCode >= httpStatusClientError {
		// Special handling for 404 Not Found errors
		if resp.StatusCode == httpStatusNotFound {
			log.Warn("BirdWeather API endpoint not found", logger.Int("status_code", resp.StatusCode))
			return fmt.Errorf("API endpoint not found (404)")
		}
		log.Warn("BirdWeather API returned error status", logger.Int("status_code", resp.StatusCode))
		return fmt.Errorf("API returned error status: %d", resp.StatusCode)
	}

	// Successfully connected to the API
	log.Info("Successfully connected to BirdWeather API", logger.Int("status_code", resp.StatusCode))
	return nil
}

// testAuthentication tests authentication with the BirdWeather API
//
//nolint:gocognit // Complexity justified: authentication testing requires DNS fallback and multiple verification paths
func (b *BwClient) testAuthentication(ctx context.Context) TestResult {
	log := GetLogger()

	authCtx, authCancel := context.WithTimeout(ctx, authTimeout)
	defer authCancel()

	return runTest(authCtx, Authentication, func(ctx context.Context) error {
		// Check if the station ID is valid by attempting to retrieve station details
		stationURL := fmt.Sprintf("https://app.birdweather.com/api/v1/stations/%s", b.BirdweatherID)

		// Try primary authentication method
		err := tryAuthentication(ctx, b, stationURL)
		if err != nil {
			// If it's a DNS or network error, try with alternative methods
			if isDNSError(err) || isNetworkError(err) {
				log.Warn("Primary authentication failed with network error", logger.Error(err))

				// Try to resolve the hostname with fallback DNS
				parsedURL, parseErr := url.Parse(stationURL)
				if parseErr != nil {
					return fmt.Errorf("invalid station URL: %w", parseErr)
				}

				hostname := parsedURL.Hostname()
				ips, resolveErr := resolveDNSWithFallback(ctx, hostname)
				if resolveErr != nil {
					return fmt.Errorf("all DNS resolution attempts failed during authentication: %w", resolveErr)
				}

				// Try each resolved IP
				for _, ip := range ips {
					ipEndpoint := replaceHostWithIP(stationURL, ip.String())
					log.Debug("Attempting authentication with fallback DNS", logger.String("endpoint", ipEndpoint))

					// Use the original hostname for Host header
					authErr := tryAuthenticationWithHostOverride(ctx, b, ipEndpoint, hostname)
					if authErr == nil {
						log.Info("Successfully authenticated with BirdWeather via fallback DNS")
						return nil
					}
				}

				// All fallback attempts failed
				return fmt.Errorf("authentication failed using both standard and fallback methods: %w", err)
			}

			// Not a network error, return original error
			return err
		}

		return nil
	})
}

// checkAuthenticationStatus evaluates the HTTP status code and returns an appropriate error
func checkAuthenticationStatus(statusCode int) error {
	log := GetLogger()

	switch statusCode {
	case httpStatusUnauthorized, httpStatusForbidden:
		log.Error("BirdWeather authentication failed: invalid station ID")
		return fmt.Errorf("authentication failed: invalid station ID")
	case httpStatusNotFound:
		log.Error("BirdWeather station not found", logger.Int("status_code", statusCode))
		return fmt.Errorf("station not found (404)")
	default:
		if statusCode >= httpStatusClientError {
			log.Error("BirdWeather authentication failed",
				logger.Int("status_code", statusCode))
			return fmt.Errorf("authentication failed: server returned status code %d", statusCode)
		}
	}
	return nil
}

// tryAuthentication attempts to authenticate with the station URL
func tryAuthentication(ctx context.Context, b *BwClient, stationURL string) error {
	log := GetLogger()

	maskedURL := maskURLForLogging(stationURL, b.BirdweatherID)
	req, err := http.NewRequestWithContext(ctx, "GET", stationURL, http.NoBody)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "BirdNET-Go")

	resp, err := b.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to authenticate with BirdWeather at %s: %w", maskedURL, err)
	}
	defer closeResponseBody(resp)

	if err := checkAuthenticationStatus(resp.StatusCode); err != nil {
		return err
	}

	// Successfully authenticated - don't log the actual token
	log.Info("Successfully authenticated with BirdWeather", logger.Int("status_code", resp.StatusCode))
	return nil
}

// tryAuthenticationWithHostOverride attempts to authenticate with a provided host override
func tryAuthenticationWithHostOverride(ctx context.Context, b *BwClient, stationURL, hostOverride string) error {
	log := GetLogger()

	req, err := http.NewRequestWithContext(ctx, "GET", stationURL, http.NoBody)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "BirdNET-Go")

	// Set host header for direct IP connection
	if hostOverride != "" {
		req.Host = hostOverride
	}

	// Create a client with custom transport to handle direct IP connection
	client := newSecureHTTPClient(authTimeout)
	defer client.CloseIdleConnections() // golang/go#26563: eagerly tear down transport goroutines so goleak doesn't flag them

	maskedURL := maskURLForLogging(stationURL, b.BirdweatherID)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to authenticate with BirdWeather at %s (host: %s): %w", maskedURL, hostOverride, err)
	}
	defer closeResponseBody(resp)

	if err := checkAuthenticationStatus(resp.StatusCode); err != nil {
		return err
	}

	// Successfully authenticated
	log.Info("Successfully authenticated with BirdWeather", logger.Int("status_code", resp.StatusCode))
	return nil
}

// Helper function to check if error is network-related
func isNetworkError(err error) bool {
	if err == nil {
		return false
	}

	errStr := err.Error()
	return strings.Contains(errStr, "connection refused") ||
		strings.Contains(errStr, "i/o timeout") ||
		strings.Contains(errStr, "network") ||
		strings.Contains(errStr, "unreachable") ||
		strings.Contains(errStr, "reset by peer") ||
		strings.Contains(errStr, "connection closed")
}

// testSoundscapeUpload tests uploading a small soundscape to BirdWeather
func (b *BwClient) testSoundscapeUpload(ctx context.Context) TestResult {
	log := GetLogger()

	uploadCtx, uploadCancel := context.WithTimeout(ctx, uploadTimeout)
	defer uploadCancel()

	return runTest(uploadCtx, SoundscapeUpload, func(ctx context.Context) error {
		// Generate a small test soundscape (500ms of silence)
		testSoundscape := generateTestSoundscape()

		// Generate current timestamp in the required format
		timestamp := time.Now().Format("2006-01-02T15:04:05.000-0700")

		// Attempt to upload the test soundscape
		soundscapeID, err := b.UploadSoundscape(timestamp, testSoundscape)
		if err != nil {
			log.Error("BirdWeather soundscape upload failed", logger.Error(err))
			return fmt.Errorf("failed to upload soundscape: %w", err)
		}

		// Successfully uploaded soundscape
		log.Info("Successfully uploaded test soundscape to BirdWeather",
			logger.String("soundscape_id", soundscapeID))

		// Store the soundscapeID in the context
		if rc, ok := ctx.Value(resultIDKey).(*resultContext); ok && rc != nil {
			rc.ID = soundscapeID
		}

		return nil
	})
}

// testDetectionPost tests posting a test detection to BirdWeather
func (b *BwClient) testDetectionPost(ctx context.Context, soundscapeID string) TestResult {
	log := GetLogger()

	postCtx, postCancel := context.WithTimeout(ctx, postTimeout)
	defer postCancel()

	return runTest(postCtx, DetectionPost, func(ctx context.Context) error {
		// Generate current timestamp in the required format
		timestamp := time.Now().Format("2006-01-02T15:04:05.000-0700")

		// Use a test detection with 0% confidence to avoid contaminating real data
		commonName := "Whooper Swan"
		scientificName := "Cygnus cygnus"
		confidence := 0.3 // 30% confidence to indicate this is not a real detection

		// Post the test detection
		err := b.PostDetection(soundscapeID, timestamp, commonName, scientificName, confidence, generateTestSoundscape().Duration())
		if err != nil {
			// Check if this is a CategoryNotFound error (species not recognized)
			if errors.IsNotFound(err) {
				log.Debug("BirdWeather detection post skipped: species not recognized", logger.Error(err))
			} else {
				log.Error("BirdWeather detection post failed", logger.Error(err))
			}
			return fmt.Errorf("failed to post detection: %w", err)
		}

		// Successfully posted detection
		log.Info("Successfully posted test detection to BirdWeather",
			logger.String("common_name", commonName),
			logger.String("scientific_name", scientificName),
			logger.Float64("confidence", confidence))

		return nil
	})
}

// testResultSender handles sending test results with proper state management.
type testResultSender struct {
	ctx        context.Context
	resultChan chan<- TestResult
	log        logger.Logger
}

// isProgressMessage checks if the message indicates a progress state.
func isProgressMessage(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "running") ||
		strings.Contains(lower, "testing") ||
		strings.Contains(lower, "establishing") ||
		strings.Contains(lower, "initializing")
}

// determineState determines the appropriate state for a test result.
func determineState(result *TestResult) {
	switch {
	case result.State != "":
		// Keep existing state if explicitly set
	case strings.Contains(strings.ToLower(result.Error), "timeout") ||
		strings.Contains(strings.ToLower(result.Error), "deadline exceeded"):
		result.State = "timeout"
		result.Success = false
		result.IsProgress = false
	case result.Error != "":
		result.State = "failed"
		result.Success = false
		result.IsProgress = false
	case result.IsProgress:
		result.State = "running"
	case result.Success:
		result.State = "completed"
	default:
		result.State = "failed"
	}
}

// send sends a test result to the channel with proper state management.
func (s *testResultSender) send(result *TestResult) {
	result.IsProgress = isProgressMessage(result.Message)
	determineState(result)
	result.Timestamp = time.Now().Format(time.RFC3339)

	// Log the result
	if result.Success {
		s.log.Info("Test stage completed",
			logger.String("stage", result.Stage),
			logger.String("message", result.Message))
	} else {
		s.log.Warn("Test stage failed",
			logger.String("stage", result.Stage),
			logger.String("message", result.Message),
			logger.String("error", result.Error))
	}

	// Send result to channel
	select {
	case <-s.ctx.Done():
		return
	case s.resultChan <- *result:
	}
}

// runStage executes a test stage and sends progress/result messages.
func (s *testResultSender) runStage(stage TestStage, test func() TestResult) bool {
	// Mark "Starting Test" stage as completed if we're on the first real test
	if stage == APIConnectivity {
		s.send(&TestResult{
			Success:    true,
			Stage:      "Starting Test",
			Message:    "Initialization complete, starting tests",
			State:      "completed",
			IsProgress: false,
		})
	}

	// Send progress message for current stage
	s.send(&TestResult{
		Success:    true,
		Stage:      stage.String(),
		Message:    fmt.Sprintf("Running %s test...", stage.String()),
		State:      "running",
		IsProgress: true,
	})

	// Execute the test
	result := test()
	s.send(&result)
	return result.Success
}

// TestConnection performs a multi-stage test of the BirdWeather connection and functionality.
func (b *BwClient) TestConnection(ctx context.Context, resultChan chan<- TestResult) {
	sender := &testResultSender{
		ctx:        ctx,
		resultChan: resultChan,
		log:        GetLogger(),
	}

	// Check context before starting
	if err := ctx.Err(); err != nil {
		sender.send(&TestResult{
			Success: false,
			Stage:   "Test Setup",
			Message: "Test cancelled",
			Error:   err.Error(),
			State:   "timeout",
		})
		return
	}

	// Start with the explicit "Starting Test" stage
	sender.send(&TestResult{
		Success:    true,
		Stage:      "Starting Test",
		Message:    "Initializing BirdWeather Connection Test...",
		State:      "running",
		IsProgress: true,
	})

	// Check rate limiting
	if err := checkRateLimit(); err != nil {
		sender.send(&TestResult{
			Success: false,
			Stage:   "Starting Test",
			Message: "Rate limit check failed",
			Error:   err.Error(),
			State:   "failed",
		})
		return
	}

	// Stage 1: API Connectivity
	if !sender.runStage(APIConnectivity, func() TestResult {
		return b.testAPIConnectivity(ctx)
	}) {
		return
	}

	// Stage 2: Authentication
	if !sender.runStage(Authentication, func() TestResult {
		return b.testAuthentication(ctx)
	}) {
		return
	}

	// Stage 3: Soundscape Upload
	var soundscapeID string
	uploadResult := sender.runStage(SoundscapeUpload, func() TestResult {
		result := b.testSoundscapeUpload(ctx)
		if result.Success {
			soundscapeID = result.ResultID
		}
		return result
	})

	if !uploadResult || soundscapeID == "" {
		soundscapeID = "test123"
	}

	// Stage 4: Detection Post
	sender.runStage(DetectionPost, func() TestResult {
		return b.testDetectionPost(ctx, soundscapeID)
	})
}

// UploadTestSoundscape uploads a test soundscape for testing purposes
func (b *BwClient) UploadTestSoundscape(ctx context.Context) TestResult {
	simulateDelay()

	if simulateFailure() {
		return TestResult{
			Success: false,
			Stage:   SoundscapeUpload.String(),
			Error:   "simulated soundscape upload failure",
			Message: "Failed to upload test soundscape",
		}
	}

	// Generate a small test soundscape (500ms of silence)
	testSoundscape := generateTestSoundscape()

	// Generate current timestamp in the required format
	timestamp := time.Now().Format("2006-01-02T15:04:05.000-0700")

	// Create a channel for the upload result
	resultChan := make(chan struct {
		id  string
		err error
	}, 1)

	go func() {
		id, err := b.UploadSoundscape(timestamp, testSoundscape)
		resultChan <- struct {
			id  string
			err error
		}{id, err}
	}()

	// Wait for either the context to be done or the upload to complete
	select {
	case <-ctx.Done():
		return TestResult{
			Success: false,
			Stage:   SoundscapeUpload.String(),
			Error:   "Soundscape upload timeout",
			Message: "Soundscape upload timed out",
		}
	case result := <-resultChan:
		if result.err != nil {
			return TestResult{
				Success: false,
				Stage:   SoundscapeUpload.String(),
				Error:   result.err.Error(),
				Message: "Failed to upload test soundscape",
			}
		}
		return TestResult{
			Success: true,
			Stage:   SoundscapeUpload.String(),
			Message: fmt.Sprintf("Successfully uploaded test soundscape (0.5 second silent audio). <span class=\"text-info\">This recording should appear on your BirdWeather station at %s with ID: %s</span>", time.Now().Format("Jan 2, 2006 at 15:04:05"), result.id),
		}
	}
}

// PostTestDetection posts a test detection for testing purposes
func (b *BwClient) PostTestDetection(ctx context.Context, soundscapeID string) TestResult {
	simulateDelay()

	if simulateFailure() {
		return TestResult{
			Success: false,
			Stage:   DetectionPost.String(),
			Error:   "simulated detection post failure",
			Message: "Failed to post test detection",
		}
	}

	// Generate current timestamp in the required format
	timestamp := time.Now().Format("2006-01-02T15:04:05.000-0700")

	// Use a test detection with 0% confidence to avoid contaminating real data
	commonName := "Whooper Swan"
	scientificName := "Cygnus cygnus"
	confidence := 0.3 // 30% confidence to indicate this is not a real detection

	// Create a channel for the post result
	resultChan := make(chan error, 1)

	go func() {
		err := b.PostDetection(soundscapeID, timestamp, commonName, scientificName, confidence, generateTestSoundscape().Duration())
		resultChan <- err
	}()

	// Wait for either the context to be done or the post to complete
	select {
	case <-ctx.Done():
		return TestResult{
			Success: false,
			Stage:   DetectionPost.String(),
			Error:   "Detection post timeout",
			Message: "Detection post timed out",
		}
	case err := <-resultChan:
		if err != nil {
			return TestResult{
				Success: false,
				Stage:   DetectionPost.String(),
				Error:   err.Error(),
				Message: "Failed to post test detection",
			}
		}
		return TestResult{
			Success: true,
			Stage:   DetectionPost.String(),
			Message: "Successfully posted test detection: Whooper Swan (Cygnus cygnus) with unlikely confidence.",
		}
	}
}
