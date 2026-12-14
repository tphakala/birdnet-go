package classifier

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/conf/conftest"
	"github.com/tphakala/birdnet-go/internal/inference"
	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	// Serve the OpenVINO probe child before anything else when this test binary
	// is re-executed as one, then end any other process the probe hook test
	// started (openvino builds only; see openvino_probe_child_test.go).
	serveOVProbeChildIfRequested()
	exitIfOVProbeHookTestChild()

	// Isolate the process-global config path for the whole classifier test
	// package so settings-mutating tests never overwrite the developer's real
	// ~/.config/birdnet-go/config.yaml. Tests call conf.SaveSettings() (via
	// applyConfigForInstall, the primary-variant swap path, or ScanInstalled's
	// Models.Enabled sync); without an isolated conf.ConfigPath, SaveSettings
	// resolves GetDefaultConfigPaths() and clobbers the real config with test
	// data. This is the package-wide backstop that also covers the pre-existing
	// geomodel/perch/bsg tests predating the per-test isolateTestConfig helper.
	// FindConfigFile treats a missing explicit config path as fatal, so an empty
	// file (a valid empty YAML document) is created up front. os.CreateTemp is used
	// rather than t.TempDir() because TestMain has no *testing.T.
	cfgFile, err := os.CreateTemp("", "classifier-test-config-*.yaml")
	if err != nil {
		panic("classifier TestMain: create temp config file: " + err.Error())
	}
	if err := cfgFile.Close(); err != nil {
		panic("classifier TestMain: close temp config file: " + err.Error())
	}
	conf.ConfigPath = cfgFile.Name()

	goleak.VerifyTestMain(m)
}

// TestGetSpeciesOccurrence drives occurrenceAtTime through each exit that precedes
// the cache and scoring path, and through the scored path itself. The backend is a
// fake universal range filter and the exclude list is empty, so no test here pays
// for an exclude matcher or a name resolver rebuild.
func TestGetSpeciesOccurrence(t *testing.T) {
	const (
		species = "Turdus merula_Common Blackbird"
		score   = 0.42
	)

	tests := []struct {
		name               string
		backendLoaded      bool
		locationConfigured bool
		// primeCache scores the species once with the location configured, so a
		// later call that ignores the location setting would be served that score
		// from the occurrence cache.
		primeCache bool
		expected   float64
		why        string
	}{
		{
			name:               "no_backend",
			backendLoaded:      false,
			locationConfigured: true,
			expected:           0.0,
			why:                "no range filter backend is loaded, so there is no occurrence to report",
		},
		{
			name:               "location_not_configured_ignores_cached_scores",
			backendLoaded:      true,
			locationConfigured: false,
			primeCache:         true,
			expected:           0.0,
			why:                "with no location configured the range filter is not active, even when scores for this day are cached",
		},
		{
			name:               "scored_species",
			backendLoaded:      true,
			locationConfigured: true,
			expected:           score,
			why:                "a configured location with a loaded backend returns the species score",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			settings := conftest.GetTestSettings()
			settings.BirdNET.Latitude = 52.5200
			settings.BirdNET.Longitude = 13.4050
			settings.BirdNET.LocationConfigured = true
			settings.BirdNET.RangeFilter.Threshold = 0.01

			var backend inference.RangeFilter
			if tt.backendLoaded {
				backend = &fakeUniversalRangeFilter{
					geoLabels: []string{species},
					scores:    []SpeciesScore{{Label: species, Score: score}},
				}
			}
			// The range filter is owned by the orchestrator's service, so the test
			// installs the backend there directly.
			rfs := newTestRangeFilterService(backend)
			at := time.Date(2026, 5, 14, 12, 0, 0, 0, time.UTC)

			if tt.primeCache {
				primed, valid := rfs.occurrenceAtTime(species, at, settings)
				require.True(t, valid, "priming call must yield a valid score")
				require.InDelta(t, score, primed, 0.001,
					"priming call must score the species and fill the cache")
			}

			settings.BirdNET.LocationConfigured = tt.locationConfigured
			occurrence, _ := rfs.occurrenceAtTime(species, at, settings)
			assert.InDelta(t, tt.expected, occurrence, 0.001, tt.why)
		})
	}
}
