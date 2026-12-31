package ffmpeg

import (
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/audiocore"
)

// arrival is audio that becomes readable at once, at a time after the start.
type arrival struct {
	at     time.Duration
	length time.Duration
}

// arrivalReader stands in for the FFmpeg pipe: a read blocks until the next
// arrival and then returns as much of it as fits.
type arrivalReader struct {
	start    time.Time
	arrivals []arrival
	left     int // unread bytes of arrivals[0]
}

func newArrivalReader(arrivals ...arrival) *arrivalReader {
	return &arrivalReader{start: time.Now(), arrivals: arrivals, left: pcmBytes(arrivals[0].length)}
}

func (r *arrivalReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		if len(r.arrivals) == 1 {
			return 0, io.EOF
		}
		r.arrivals = r.arrivals[1:]
		r.left = pcmBytes(r.arrivals[0].length)
	}
	time.Sleep(time.Until(r.start.Add(r.arrivals[0].at)))
	n := min(len(p), r.left)
	r.left -= n
	return n, nil
}

func (r *arrivalReader) Close() error { return nil }

const pacerTestBytesPerSecond = 48000 * 2 // mono s16le, as newTestConfig sets

func pcmBytes(length time.Duration) int {
	return int(length * pacerTestBytesPerSecond / time.Second)
}

func pcmLength(bytes int) time.Duration {
	return time.Duration(bytes) * time.Second / pacerTestBytesPerSecond
}

// TestStreamPacing pins when the audio of a stream is dispatched, and with it
// the timestamps of its frames, for audio that arrives in bursts.
func TestStreamPacing(t *testing.T) {
	t.Parallel()

	// Real time, less the thousandth by which the schedule is faster.
	scheduled := func(audio time.Duration) time.Duration { return audio - audio/1000 }

	tests := []struct {
		name       string
		sourceType audiocore.SourceType
		arrivals   []arrival
		// want is when audio is due that has this much audio before it.
		want func(before time.Duration) time.Duration
	}{
		{
			name:       "HLS source is dispatched in real time",
			sourceType: audiocore.SourceTypeHLS,
			arrivals:   []arrival{{0, 18 * time.Second}, {6 * time.Second, 6 * time.Second}, {12 * time.Second, 6 * time.Second}},
			want:       scheduled,
		},
		{
			name:       "late audio is made up",
			sourceType: audiocore.SourceTypeHLS,
			arrivals:   []arrival{{0, 2 * time.Second}, {2200 * time.Millisecond, 4 * time.Second}},
			want: func(before time.Duration) time.Duration {
				if before >= 2*time.Second {
					return max(scheduled(before), 2200*time.Millisecond)
				}
				return scheduled(before)
			},
		},
		{
			name:       "backlog after a stall is dispatched in real time",
			sourceType: audiocore.SourceTypeHLS,
			// The second arrival is 306 ms late, just more than is made up.
			arrivals: []arrival{{0, 6 * time.Second}, {6300 * time.Millisecond, 12 * time.Second}},
			want: func(before time.Duration) time.Duration {
				if before >= 6*time.Second {
					return 6300*time.Millisecond + scheduled(before-6*time.Second)
				}
				return scheduled(before)
			},
		},
		{
			name:       "other sources are dispatched on arrival",
			sourceType: audiocore.SourceTypeRTSP,
			arrivals:   []arrival{{0, 6 * time.Second}, {6 * time.Second, 6 * time.Second}},
			want: func(before time.Duration) time.Duration {
				return before.Truncate(6 * time.Second)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				dispatched := 0 // bytes
				cfg := newTestConfig()
				cfg.Type = string(tt.sourceType)
				s := NewStream(&cfg, func(frame audiocore.AudioFrame) {
					before := pcmLength(dispatched)
					assert.WithinDuration(t, start.Add(tt.want(before)), frame.Timestamp, time.Millisecond,
						"frame after %s of audio", before)
					dispatched += len(frame.Data)
				}, nil, nil, nil)
				s.ctx = t.Context()
				s.stdout = newArrivalReader(tt.arrivals...)

				require.NoError(t, s.processAudio())

				var total time.Duration
				for _, a := range tt.arrivals {
					total += a.length
				}
				assert.Equal(t, total, pcmLength(dispatched), "all audio must be dispatched")
			})
		})
	}
}

// TestReadStdoutStopsWaiting verifies that a reader that waits for the next
// chunk to be due ends as soon as the stream stops.
func TestReadStdoutStopsWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := newTestConfig()
		cfg.Type = string(audiocore.SourceTypeHLS)
		s := NewStream(&cfg, nil, nil, nil, nil)

		readCh := make(chan readResult)
		readerDone := make(chan struct{})
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			s.readStdout(newArrivalReader(arrival{0, 18 * time.Second}), readCh, readerDone)
		}()

		<-readCh // the first chunk is due at once
		synctest.Wait()
		select {
		case <-readCh:
			assert.Fail(t, "the second chunk must wait until it is due")
		default:
		}

		stop := time.Now()
		close(readerDone)
		<-stopped
		assert.Zero(t, time.Since(stop), "the wait must end with the stream")
	})
}
