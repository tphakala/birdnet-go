package birdweather

import (
	"fmt"
	"time"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
)

// Soundscape is the audio of one upload: 16-bit mono PCM and the rate it was
// sampled at. They travel as one value so that audio is never paired with the
// rate of another model.
type Soundscape struct {
	PCMData    []byte // 16-bit little-endian mono PCM
	SampleRate int    // Hz
}

// Duration returns the length of the audio, or 0 when the sample rate is not positive.
func (s Soundscape) Duration() time.Duration {
	if s.SampleRate <= 0 {
		return 0
	}
	samples := len(s.PCMData) / (conf.BytesPerSample * conf.NumChannels)
	return time.Duration(samples) * time.Second / time.Duration(s.SampleRate)
}

// validate reports why the soundscape cannot be uploaded, or nil.
func (s Soundscape) validate() error {
	if len(s.PCMData) == 0 {
		return errors.NewStd("pcmData is empty")
	}
	if s.SampleRate <= 0 {
		return fmt.Errorf("soundscape sample rate must be positive, got %d Hz", s.SampleRate)
	}
	return nil
}
