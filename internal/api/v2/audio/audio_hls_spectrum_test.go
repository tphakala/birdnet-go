package audio

import (
	"context"
	"encoding/binary"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/api/auth"
	"github.com/tphakala/birdnet-go/internal/api/v2/apitest"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/security/securitytest"
)

func TestSpectrumClockKeepsProgramTimeSeparateFromDrift(t *testing.T) {
	start := time.Unix(100, 0)
	var clock spectrumClock
	first, epoch := clock.advance(start, nativeHLSSampleRate, time.Second, 0)
	assert.Equal(t, start, first)
	assert.Zero(t, epoch)
	second, epoch := clock.advance(start.Add(1050*time.Millisecond), nativeHLSSampleRate, time.Second, 3*time.Millisecond)
	assert.Equal(t, start.Add(time.Second), second)
	assert.Zero(t, epoch)
	restart := start.Add(5 * time.Second)
	third, epoch := clock.advance(restart, nativeHLSSampleRate, time.Second, 3*time.Millisecond)
	assert.Equal(t, restart, third)
	assert.Equal(t, uint64(1), epoch)
}

func TestSpectrumSharesProducerAndStopsAtLastListener(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stream := HLSStreamInfo{ctx: ctx}
		pcm := make([]byte, 2*spectrumFFTSize)
		stream.spectrum.offer(pcm, time.Unix(100, 0), 0)
		assert.Nil(t, stream.spectrum.active.Load())

		first, releaseFirst, err := stream.spectrum.subscribe(ctx)
		require.NoError(t, err)
		defer releaseFirst()
		worker := stream.spectrum.active.Load()
		require.NotNil(t, worker)
		second, releaseSecond, err := stream.spectrum.subscribe(ctx)
		require.NoError(t, err)
		defer releaseSecond()
		assert.Same(t, worker, stream.spectrum.active.Load())

		const toneBin = 64
		for i := range spectrumFFTSize {
			sample := int16(1000 * math.Sin(2*math.Pi*toneBin*float64(i)/spectrumFFTSize))
			binary.LittleEndian.PutUint16(pcm[2*i:], uint16(sample))
		}
		start := time.Unix(100, 0)
		for i := range 5 {
			offset := time.Duration(i*spectrumFFTSize) * time.Second / nativeHLSSampleRate
			stream.spectrum.offer(pcm, start.Add(offset), 0)
			synctest.Wait()
		}
		require.NotEmpty(t, first)
		require.NotEmpty(t, second)
		col := <-first
		assert.Equal(t, col, <-second)
		assert.Positive(t, col.Bins[toneBin])
		assert.Equal(t, start.Add(25*time.Millisecond).UnixMilli(), col.Time)
		releaseFirst()
		assert.Same(t, worker, stream.spectrum.active.Load())
		releaseSecond()
		assert.Nil(t, stream.spectrum.active.Load())
		select {
		case <-worker.done:
		default:
			assert.Fail(t, "worker still running after last listener left")
		}
	})
}

func TestHLSSpectrumRevokesGuestAndRejectsStaleGeneration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, e := newNativeTestHandler(t, apitest.WithSettingsFunc(func(s *conf.Settings) {
			s.Security.PublicAccess.LiveAudio = true
		}))
		const source = "spectrum-auth-fixture"
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stream := &HLSStreamInfo{SourceID: source, ctx: ctx, cancel: cancel, spectrumGeneration: generateStreamToken()}
		c.publishHLSStream(source, stream)
		defer c.stopHLSStream(source, "test cleanup")
		token := getOrCreateStreamToken(source)
		assert.Nil(t, resolveHLSSpectrum(token, generateStreamToken()))

		e.GET(apiV2Prefix+HLSGroupPath+HLSSpectrumPath, c.streamHLSSpectrum, c.publicLiveAudioAuth)
		request := httptest.NewRequest(http.MethodGet, hlsSpectrumURL(token, stream.spectrumGeneration), http.NoBody)
		response := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			e.ServeHTTP(response, request)
		}()
		synctest.Wait()
		worker := stream.spectrum.active.Load()
		require.NotNil(t, worker)

		private := conf.CloneSettings(c.CurrentSettings())
		private.Security.PublicAccess.LiveAudio = false
		apitest.PublishTestSettings(t, private)
		worker.publish(spectrumColumn{Time: 2000, Bins: []byte{42}})
		synctest.Wait()
		<-done
		assert.Contains(t, response.Body.String(), spectrumMetaEvent)
		assert.NotContains(t, response.Body.String(), "pdtMs")
		assert.Nil(t, stream.spectrum.active.Load())
	})
}

func TestSpectrumSlowListenerCannotBlockProducer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var spectrum streamSpectrum
		columns, release, err := spectrum.subscribe(t.Context())
		require.NoError(t, err)
		defer release()
		worker := spectrum.active.Load()
		for index := range 3 * spectrumColumnQueue {
			worker.publish(spectrumColumn{Time: int64(index)})
		}
		require.Len(t, columns, spectrumColumnQueue)
		assert.Equal(t, int64(2*spectrumColumnQueue), (<-columns).Time)
	})
}

func TestSpectrumListenerRetainsEachMaximumPCMBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var spectrum streamSpectrum
		columns, release, err := spectrum.subscribe(t.Context())
		require.NoError(t, err)
		defer release()

		start := time.Unix(100, 0)
		// Leave a window one sample short, so the first sample of the next
		// batch triggers analysis with carried data.
		samples := spectrumFFTSize - 1
		spectrum.offer(make([]byte, samples*nativeHLSBytesPerSample), start, 0)
		synctest.Wait()
		require.Empty(t, columns)

		batch := make([]byte, spectrumPCMLimit)
		expectedTime := start.Add(spectrumInterval / 2)
		for _, count := range []int{13, 14, 13} {
			spectrum.offer(batch, start.Add(spectrumSampleDuration(samples)), 0)
			samples += len(batch) / nativeHLSBytesPerSample
			synctest.Wait()
			require.Len(t, columns, count)
			for range count {
				assert.Equal(t, expectedTime.UnixMilli(), (<-columns).Time)
				expectedTime = expectedTime.Add(spectrumInterval)
			}
		}
	})
}

func TestSpectrumWorkerPanicReleasesListenersWithoutCancellingHLS(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		workerCtx, cancelWorker := context.WithCancel(ctx)
		worker := &spectrumWorker{
			pcm: make(chan spectrumPCM, spectrumPCMQueue), done: make(chan struct{}), cancel: cancelWorker,
			listeners: make(map[chan spectrumColumn]struct{}),
		}
		var spectrum streamSpectrum
		spectrum.active.Store(worker)
		columns, release, err := spectrum.subscribe(ctx)
		require.NoError(t, err)
		defer release()

		// A nil analysis instance deliberately panics on the next PCM offer.
		go worker.run(workerCtx, nil)
		spectrum.offer([]byte{0, 0}, time.Unix(100, 0), 0)
		synctest.Wait()
		select {
		case _, open := <-columns:
			assert.False(t, open)
		default:
			require.FailNow(t, "spectrum subscription stayed open after its worker stopped")
		}
		require.NoError(t, ctx.Err())
		_, _, err = spectrum.subscribe(ctx)
		require.ErrorIs(t, err, errSpectrumWorkerStopped)
		release()

		_, releaseReplacement, err := spectrum.subscribe(ctx)
		require.NoError(t, err)
		defer releaseReplacement()
		assert.NotSame(t, worker, spectrum.active.Load())
	})
}

func TestHLSSpectrumClosesWhenSessionLogsOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, e := newNativeTestHandler(t, apitest.WithSettingsFunc(func(s *conf.Settings) {
			s.Security.PrivateMode = true
			s.Security.PublicAccess.LiveAudio = false
			s.Security.BasicAuth = conf.BasicAuth{
				Enabled: true, ClientID: "spectrum-fixture", Password: "spectrum-fixture-only",
				AuthCodeExp: time.Minute,
			}
		}))
		settings := c.CurrentSettings()
		server := securitytest.NewOAuth2ServerForTesting(t, settings)
		c.authService = auth.NewSecurityAdapter(server)
		c.AuthMiddleware = auth.NewMiddleware(c.authService).Authenticate

		const source = "spectrum-logout-fixture"
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stream := &HLSStreamInfo{SourceID: source, ctx: ctx, cancel: cancel, spectrumGeneration: generateStreamToken()}
		c.publishHLSStream(source, stream)
		defer c.stopHLSStream(source, "test cleanup")
		path := hlsSpectrumURL(getOrCreateStreamToken(source), stream.spectrumGeneration)
		e.GET(apiV2Prefix+HLSGroupPath+HLSSpectrumPath, c.streamHLSSpectrum, c.publicLiveAudioAuth)

		code, err := server.GenerateAuthCode(settings, false)
		require.NoError(t, err)
		token, err := server.ExchangeAuthCode(t.Context(), code)
		require.NoError(t, err)
		login := httptest.NewRequest(http.MethodPost, "/api/v2/auth/login", http.NoBody)
		loginResponse := httptest.NewRecorder()
		require.NoError(t, server.StartSession(loginResponse, login, token))
		request := httptest.NewRequest(http.MethodGet, path, http.NoBody)
		for _, cookie := range loginResponse.Result().Cookies() {
			request.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			e.ServeHTTP(response, request)
		}()
		synctest.Wait()
		worker := stream.spectrum.active.Load()
		require.NotNil(t, worker)
		worker.publish(spectrumColumn{Time: 2000, Bins: []byte{42}})
		synctest.Wait()
		server.EndSession(httptest.NewRecorder(), request.Clone(t.Context()))
		time.Sleep(spectrumAuthInterval)
		synctest.Wait()
		select {
		case <-done:
			assert.Contains(t, response.Body.String(), spectrumMetaEvent)
			assert.Contains(t, response.Body.String(), spectrumColumnEvent)
			assert.Nil(t, stream.spectrum.active.Load())
		default:
			assert.Fail(t, "spectrum stream stayed open after logout")
		}
	})
}
