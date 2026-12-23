package audio

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/tphakala/birdnet-go/internal/api/v2/apicore"
	"github.com/tphakala/birdnet-go/internal/errors"
)

const (
	spectrumClientLimit  = 5
	spectrumPeerLimit    = 24
	spectrumGlobalLimit  = 64
	spectrumAuthInterval = time.Second
	spectrumMetaEvent    = "spectrum-meta"
	spectrumColumnEvent  = "spectrum"
)

type spectrumAdmission struct {
	mu      sync.Mutex
	total   int
	clients map[string]int
	peers   map[string]int
}

func (a *spectrumAdmission) acquire(client, peer string) (func(), bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.total >= spectrumGlobalLimit || a.clients[client] >= spectrumClientLimit || a.peers[peer] >= spectrumPeerLimit {
		return nil, false
	}
	if a.clients == nil {
		a.clients = make(map[string]int)
		a.peers = make(map[string]int)
	}
	a.total++
	a.clients[client]++
	if peer != "" {
		a.peers[peer]++
	}
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.total--
		a.clients[client]--
		if a.clients[client] == 0 {
			delete(a.clients, client)
		}
		if peer != "" {
			a.peers[peer]--
			if a.peers[peer] == 0 {
				delete(a.peers, peer)
			}
		}
	}, true
}

func hlsSpectrumURL(token, generation string) string {
	if generation == "" {
		return ""
	}
	params := url.Values{"token": {token}, "generation": {generation}}
	return apiV2Prefix + HLSGroupPath + HLSSpectrumPath + "?" + params.Encode()
}

func resolveHLSSpectrum(token, generation string) *HLSStreamInfo {
	if len(token) != hlsStreamTokenBytes*2 || len(generation) != hlsStreamTokenBytes*2 {
		return nil
	}
	// Read both maps in the same lock order as stream removal. A subscriber
	// must never follow an old token to a newly created stream.
	hlsMgr.streamsMu.RLock()
	defer hlsMgr.streamsMu.RUnlock()
	stream := hlsMgr.streams[resolveStreamToken(token)]
	if stream == nil || stream.spectrumGeneration != generation || stream.ctx.Err() != nil {
		return nil
	}
	return stream
}

func (c *Handler) streamHLSSpectrum(ctx echo.Context) error {
	stream := resolveHLSSpectrum(ctx.QueryParam("token"), ctx.QueryParam("generation"))
	if stream == nil {
		return c.HandleError(ctx, nil, "Live audio stream not found", http.StatusNotFound)
	}
	client, err := c.RateLimitKey(ctx)
	if err != nil {
		return err
	}
	var peer string
	if !c.SkipPeerRateLimit(ctx) {
		peer, err = apicore.PeerRateLimitKey(ctx)
		if err != nil {
			return err
		}
	}
	releaseSlot, ok := c.spectrumClients.acquire(client, peer)
	if !ok {
		return c.HandleError(ctx, nil, "Too many spectrum listeners", http.StatusTooManyRequests)
	}
	defer releaseSlot()
	columns, unsubscribe, err := stream.spectrum.subscribe(stream.ctx)
	if errors.Is(err, errSpectrumCapacity) {
		return c.HandleError(ctx, nil, "Too many spectrum listeners", http.StatusTooManyRequests)
	}
	if errors.Is(err, context.Canceled) {
		return c.HandleError(ctx, nil, "Live audio stream not found", http.StatusNotFound)
	}
	if err != nil {
		return c.HandleError(ctx, err, "Spectrum not available", http.StatusServiceUnavailable)
	}
	defer unsubscribe()

	apicore.SetSSEHeaders(ctx)
	ctx.Response().Header().Set("Cache-Control", "no-store")
	meta := struct {
		SampleRate int   `json:"sampleRate"`
		FFTSize    int   `json:"fftSize"`
		IntervalMS int64 `json:"columnIntervalMs"`
	}{nativeHLSSampleRate, spectrumFFTSize, spectrumInterval.Milliseconds()}
	if err := c.SendSSEMessage(ctx, spectrumMetaEvent, meta); err != nil {
		return nil
	}

	requestCtx, cancel := context.WithTimeout(ctx.Request().Context(), apicore.MaxSSEStreamDuration)
	defer cancel()
	heartbeat := time.NewTicker(apicore.SSEHeartbeatInterval)
	defer heartbeat.Stop()
	auth := time.NewTicker(spectrumAuthInterval)
	defer auth.Stop()

	// A public-to-private transition is checked before the next write.
	// Private listeners are revalidated even when the PCM source is idle.
	var verifiedUntil time.Time
	allowed := func() bool {
		if requestCtx.Err() != nil || stream.ctx.Err() != nil {
			return false
		}
		if c.CurrentSettings().Security.PublicAccess.LiveAudio {
			verifiedUntil = time.Time{}
			return true
		}
		if now := time.Now(); !now.Before(verifiedUntil) {
			if !c.isClientAuthenticated(ctx) {
				return false
			}
			verifiedUntil = now.Add(spectrumAuthInterval)
		}
		return true
	}
	for {
		select {
		case <-requestCtx.Done():
			return nil
		case <-stream.ctx.Done():
			return nil
		case <-c.Context().Done():
			return nil
		case <-auth.C:
			if !allowed() {
				return nil
			}
		case <-heartbeat.C:
			if !allowed() || c.SendSSEMessage(ctx, "heartbeat", nil) != nil {
				return nil
			}
		case col, open := <-columns:
			if !open || !allowed() || c.SendSSEMessage(ctx, spectrumColumnEvent, col) != nil {
				return nil
			}
		}
	}
}
