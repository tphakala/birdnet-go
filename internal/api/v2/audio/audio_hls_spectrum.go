package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tphakala/go-audio-dsp/stft"

	"github.com/tphakala/birdnet-go/internal/api/v2/apicore"
	"github.com/tphakala/birdnet-go/internal/errors"
)

const (
	spectrumFFTSize  = 1024
	spectrumHopSize  = spectrumFFTSize / 2
	spectrumBins     = spectrumFFTSize / 2
	spectrumInterval = 50 * time.Millisecond
	spectrumMinDB    = -100
	spectrumMaxDB    = -30
	spectrumPCMQueue = 4
	spectrumPCMLimit = 64 * 1024
	// A carried partial window can finish with the first sample. Round up
	// first to FFT hops and then to column intervals for any column alignment.
	spectrumMaxBatchHops = (spectrumPCMLimit/nativeHLSBytesPerSample + spectrumHopSize - 1) / spectrumHopSize
	spectrumColumnQueue  = int((spectrumMaxBatchHops*spectrumHopSize*time.Second +
		nativeHLSSampleRate*spectrumInterval - 1) / (nativeHLSSampleRate * spectrumInterval))
	spectrumSourceLimit = 16
)

var errSpectrumCapacity = errors.NewStd("spectrum subscriber limit reached")
var errSpectrumWorkerStopped = errors.NewStd("spectrum worker stopped")

// spectrumClock follows the muxer's sample-duration program clock. The
// independently drift-corrected projection is used only to detect the same
// discontinuity as the muxer, never as the timestamp for a spectrum column.
type spectrumClock struct {
	program   time.Time
	projected time.Time
	drift     time.Duration
	remainder int64
	epoch     uint64
}

func (clock *spectrumClock) advance(captured time.Time, samples int, stallGap, drift time.Duration) (start time.Time, epoch uint64) {
	gap := captured.Sub(clock.projected)
	switch {
	case clock.projected.IsZero():
		clock.projected, clock.program = captured, captured
	case gap < -stallGap || gap > stallGap:
		clock.projected, clock.program = captured, captured
		clock.epoch++
	default:
		clock.projected = clock.projected.Add(drift - clock.drift)
	}
	clock.drift = drift
	start = clock.program
	ticks := int64(samples)*int64(time.Second) + clock.remainder
	duration := time.Duration(ticks / nativeHLSSampleRate)
	clock.remainder = ticks % nativeHLSSampleRate
	clock.projected = clock.projected.Add(duration)
	clock.program = clock.program.Add(duration)
	return start, clock.epoch
}

type spectrumColumn struct {
	Time  int64  `json:"pdtMs"`
	Epoch uint64 `json:"epoch"`
	Bins  []byte `json:"bins"`
}

type spectrumPCM struct {
	data  []byte
	start time.Time
	epoch uint64
}

type streamSpectrum struct {
	mu     sync.Mutex
	active atomic.Pointer[spectrumWorker]
}

type spectrumWorker struct {
	pcm    chan spectrumPCM
	done   chan struct{}
	cancel context.CancelFunc

	mu        sync.Mutex
	listeners map[chan spectrumColumn]struct{}
}

func (s *streamSpectrum) subscribe(ctx context.Context) (events <-chan spectrumColumn, unsubscribe func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	worker := s.active.Load()
	columns := make(chan spectrumColumn, spectrumColumnQueue)
	if worker == nil {
		analyser, err := newSpectrumAnalysis()
		if err != nil {
			return nil, nil, err
		}
		workerCtx, cancel := context.WithCancel(ctx)
		worker = &spectrumWorker{
			pcm: make(chan spectrumPCM, spectrumPCMQueue), done: make(chan struct{}), cancel: cancel,
			listeners: map[chan spectrumColumn]struct{}{columns: {}},
		}
		go worker.run(workerCtx, analyser)
		s.active.Store(worker)
	} else {
		worker.mu.Lock()
		select {
		case <-worker.done:
			worker.mu.Unlock()
			return nil, nil, errSpectrumWorkerStopped
		default:
		}
		if len(worker.listeners) >= spectrumSourceLimit {
			worker.mu.Unlock()
			return nil, nil, errSpectrumCapacity
		}
		worker.listeners[columns] = struct{}{}
		worker.mu.Unlock()
	}

	release := sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		worker.mu.Lock()
		delete(worker.listeners, columns)
		idle := len(worker.listeners) == 0
		worker.mu.Unlock()
		if idle {
			s.active.Store(nil)
			worker.cancel()
			// The worker only takes worker.mu. The lifecycle lock prevents a
			// new subscriber starting a second worker before this one exits.
			<-worker.done
		}
	})
	return columns, release, nil
}

// offer is called by the single HLS feed goroutine. The muxer can reuse its
// scratch memory after this call, so take ownership of a copy only when there
// is a listener and room. Missing chunks are detected by timestamp downstream.
func (s *streamSpectrum) offer(pcm []byte, start time.Time, epoch uint64) {
	worker := s.active.Load()
	if worker == nil || len(pcm) > spectrumPCMLimit || len(worker.pcm) == cap(worker.pcm) {
		return
	}
	select {
	case worker.pcm <- spectrumPCM{data: bytes.Clone(pcm), start: start, epoch: epoch}:
	default:
	}
}

func (w *spectrumWorker) run(ctx context.Context, analyser *spectrumAnalysis) {
	defer func() {
		if recover() != nil {
			// The panic payload may contain input data. Log the bounded failure
			// without exposing it or cancelling the HLS source.
			apicore.GetLogger().Error("HLS spectrum worker panicked; closing spectrum subscriptions")
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		for listener := range w.listeners {
			close(listener)
		}
		close(w.done)
	}()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case pcm := <-w.pcm:
			analyser.accept(pcm, w.publish)
		}
	}
}

func (w *spectrumWorker) publish(column spectrumColumn) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for listener := range w.listeners {
		select {
		case listener <- column:
		default:
			select {
			case <-listener:
			default:
			}
			// This worker is the only sender. Either we or the receiver
			// just made room, so this send cannot block.
			listener <- column
		}
	}
}

type spectrumAnalysis struct {
	plan          *stft.Plan
	frame         [spectrumFFTSize]float32
	power         [spectrumBins + 1]float32
	peak          [spectrumBins]float32
	filled        int
	windowStart   time.Time
	hopRemainder  int64
	nextColumnEnd time.Time
	nextChunk     time.Time
	epoch         uint64
}

func newSpectrumAnalysis() (*spectrumAnalysis, error) {
	window := make([]float32, spectrumFFTSize)
	for i := range window {
		phase := 2 * math.Pi * float64(i) / spectrumFFTSize
		// Periodic Blackman with the same coefficients as Web Audio.
		window[i] = float32(0.42 - 0.5*math.Cos(phase) + 0.08*math.Cos(2*phase))
	}
	plan, err := stft.New(stft.Config{FrameSize: spectrumFFTSize, HopSize: spectrumHopSize, CustomWindow: window})
	if err != nil {
		return nil, err
	}
	return &spectrumAnalysis{plan: plan}, nil
}

func spectrumSampleDuration(samples int) time.Duration {
	return time.Duration(samples) * time.Second / nativeHLSSampleRate
}

func (a *spectrumAnalysis) accept(chunk spectrumPCM, emit func(spectrumColumn)) {
	// Integer sample duration rounding can differ from the feed's
	// carried remainder by a nanosecond.
	if a.epoch != chunk.epoch || chunk.start.Sub(a.nextChunk).Abs() > time.Nanosecond {
		a.filled = 0
		clear(a.peak[:])
		a.windowStart = chunk.start
		a.hopRemainder = 0
		a.nextColumnEnd = chunk.start.Add(spectrumInterval)
		a.epoch = chunk.epoch
	}
	const sampleBytes = nativeHLSBytesPerSample
	a.nextChunk = chunk.start.Add(spectrumSampleDuration(len(chunk.data) / sampleBytes))
	for offset := 0; offset < len(chunk.data); offset += sampleBytes {
		sample := int16(binary.LittleEndian.Uint16(chunk.data[offset:]))
		a.frame[a.filled] = float32(sample) / 32768
		a.filled++
		if a.filled == spectrumFFTSize {
			a.analyse(emit)
		}
	}
}

func (a *spectrumAnalysis) analyse(emit func(spectrumColumn)) {
	center := a.windowStart.Add(spectrumSampleDuration(spectrumFFTSize / 2))
	if !center.Before(a.nextColumnEnd) {
		bins := make([]byte, spectrumBins)
		for i, power := range &a.peak {
			db := 10 * math.Log10(float64(power)/(spectrumFFTSize*spectrumFFTSize))
			bins[i] = byte(math.Round(255 * min(1, max(0, (db-spectrumMinDB)/(spectrumMaxDB-spectrumMinDB)))))
		}
		emit(spectrumColumn{Time: a.nextColumnEnd.Add(-spectrumInterval / 2).UnixMilli(), Epoch: a.epoch, Bins: bins})
		clear(a.peak[:])
		a.nextColumnEnd = a.nextColumnEnd.Add(spectrumInterval)
	}
	a.plan.PowerInto(a.power[:], a.frame[:], stft.NoPad)
	for i := range a.peak {
		a.peak[i] = max(a.peak[i], a.power[i])
	}
	copy(a.frame[:], a.frame[spectrumHopSize:])
	a.filled -= spectrumHopSize
	ticks := int64(spectrumHopSize)*int64(time.Second) + a.hopRemainder
	a.windowStart = a.windowStart.Add(time.Duration(ticks / nativeHLSSampleRate))
	a.hopRemainder = ticks % nativeHLSSampleRate
}
