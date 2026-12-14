package processor

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/tphakala/birdnet-go/internal/birdweather"
	"github.com/tphakala/birdnet-go/internal/classifier"
	"github.com/tphakala/birdnet-go/internal/datastore"
)

// detectionFromModel runs createDetection for one Great Tit hit of the model.
func detectionFromModel(p *Processor, item *classifier.Results, confidence float32) Detections {
	res := datastore.Results{Species: mergeTestLabel, Confidence: confidence}
	item.Source = datastore.AudioSource{ID: mergeTestSource}
	item.StartTime = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	item.Results = []datastore.Results{res}
	return p.createDetection(p.Settings, *item, res, mergeTestScientific, mergeTestCommon, "", mergeTestLabel)
}

// TestCreateDetection_SoundscapeRate pins the rate stored with the analysis window for
// every registry model. The rates are literals: deriving them from the model spec would
// repeat the code under test.
func TestCreateDetection_SoundscapeRate(t *testing.T) {
	wantRates := map[string]int{
		classifier.RegistryIDBirdNETV24:    48000,
		classifier.RegistryIDBirdNETV3:     32000,
		classifier.RegistryIDBirdNETPlusV3: 32000,
		classifier.RegistryIDPerchV2:       32000,
		classifier.RegistryIDBSG:           48000,
		classifier.RegistryIDBat:           256000,
		classifier.RegistryIDBSGBat:        384000,
	}
	for id := range classifier.ModelRegistry {
		assert.Contains(t, wantRates, id, "registry model without an expected rate")
	}
	wantRates["unknown-model"] = 0 // never a guessed rate

	for id, want := range wantRates {
		t.Run(id, func(t *testing.T) {
			p := mergeTestProcessor(t)
			p.Bn = &classifier.Orchestrator{}
			pcm := []byte{1, 2, 3, 4}

			det := detectionFromModel(p, &classifier.Results{ModelID: id, PCMdata: pcm}, 0.9)

			assert.Equal(t, birdweather.Soundscape{PCMData: pcm, SampleRate: want}, det.soundscape)
		})
	}
}

// TestMergePendingHit_SoundscapeFollowsWinningModel verifies that the window and the rate
// handed to the BirdWeather action both come from the hit that won the pending detection,
// whichever model scored it.
func TestMergePendingHit_SoundscapeFollowsWinningModel(t *testing.T) {
	type hit struct {
		model      string
		confidence float32
	}
	tests := []struct {
		name     string
		hits     [2]hit
		wantHit  byte
		wantRate int
	}{
		{"v2.4 then a higher Perch", [2]hit{{classifier.RegistryIDBirdNETV24, 0.6}, {classifier.RegistryIDPerchV2, 0.9}}, 1, 32000},
		{"Perch then a higher v2.4", [2]hit{{classifier.RegistryIDPerchV2, 0.6}, {classifier.RegistryIDBirdNETV24, 0.9}}, 1, 48000},
		{"Perch then a lower v2.4", [2]hit{{classifier.RegistryIDPerchV2, 0.9}, {classifier.RegistryIDBirdNETV24, 0.6}}, 0, 32000},
		{"Perch then a tying v2.4", [2]hit{{classifier.RegistryIDPerchV2, 0.9}, {classifier.RegistryIDBirdNETV24, 0.9}}, 0, 32000},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := mergeTestProcessor(t)
			p.Bn = &classifier.Orchestrator{}
			p.BwClient = &birdweather.BwClient{}
			p.EventTracker = NewEventTracker(time.Hour)
			p.Settings.Realtime.Birdweather.Enabled = true

			for i, h := range tt.hits {
				// The first byte identifies the hit the window belongs to.
				item := classifier.Results{ModelID: h.model, PCMdata: []byte{byte(i), 0}}
				det := detectionFromModel(p, &item, h.confidence)
				p.mergePendingHit(&item, &det, item.StartTime, mergeTestWindow)
			}

			pending := onlyPending(t, p)
			action := actionOfType[*BirdWeatherAction](t, p, &pending.Detection, p.Settings)
			assert.Equal(t, birdweather.Soundscape{PCMData: []byte{tt.wantHit, 0}, SampleRate: tt.wantRate}, action.soundscape)
		})
	}
}
