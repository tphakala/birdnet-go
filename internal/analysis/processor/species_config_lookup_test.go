package processor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/tphakala/birdnet-go/internal/conf"
)

func TestLookupSpeciesConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		configMap      map[string]conf.SpeciesConfig
		commonName     string
		scientificName string
		wantConfig     conf.SpeciesConfig
		wantFound      bool
	}{
		{
			name: "match by lowercase common name (fast path)",
			configMap: map[string]conf.SpeciesConfig{
				"american robin": {Threshold: 0.8, Interval: 30},
			},
			commonName:     "American Robin",
			scientificName: "Turdus migratorius",
			wantConfig:     conf.SpeciesConfig{Threshold: 0.8, Interval: 30},
			wantFound:      true,
		},
		{
			name: "match by scientific name (fallback)",
			configMap: map[string]conf.SpeciesConfig{
				"turdus migratorius": {Threshold: 0.75, Interval: 60},
			},
			commonName:     "American Robin",
			scientificName: "Turdus migratorius",
			wantConfig:     conf.SpeciesConfig{Threshold: 0.75, Interval: 60},
			wantFound:      true,
		},
		{
			name: "scientific name case insensitive",
			configMap: map[string]conf.SpeciesConfig{
				"Turdus Migratorius": {Threshold: 0.7},
			},
			commonName:     "American Robin",
			scientificName: "turdus migratorius",
			wantConfig:     conf.SpeciesConfig{Threshold: 0.7},
			wantFound:      true,
		},
		{
			name: "no match",
			configMap: map[string]conf.SpeciesConfig{
				"house sparrow": {Threshold: 0.9},
			},
			commonName:     "American Robin",
			scientificName: "Turdus migratorius",
			wantConfig:     conf.SpeciesConfig{},
			wantFound:      false,
		},
		{
			name:           "nil config map",
			configMap:      nil,
			commonName:     "American Robin",
			scientificName: "Turdus migratorius",
			wantConfig:     conf.SpeciesConfig{},
			wantFound:      false,
		},
		{
			name:           "empty config map",
			configMap:      map[string]conf.SpeciesConfig{},
			commonName:     "American Robin",
			scientificName: "Turdus migratorius",
			wantConfig:     conf.SpeciesConfig{},
			wantFound:      false,
		},
		{
			name: "empty common name still checks scientific",
			configMap: map[string]conf.SpeciesConfig{
				"turdus migratorius": {Threshold: 0.65},
			},
			commonName:     "",
			scientificName: "Turdus migratorius",
			wantConfig:     conf.SpeciesConfig{Threshold: 0.65},
			wantFound:      true,
		},
		{
			name: "empty scientific name still checks common",
			configMap: map[string]conf.SpeciesConfig{
				"american robin": {Threshold: 0.85},
			},
			commonName:     "American Robin",
			scientificName: "",
			wantConfig:     conf.SpeciesConfig{Threshold: 0.85},
			wantFound:      true,
		},
		{
			name: "both names empty returns not found",
			configMap: map[string]conf.SpeciesConfig{
				"american robin": {Threshold: 0.8},
			},
			commonName:     "",
			scientificName: "",
			wantConfig:     conf.SpeciesConfig{},
			wantFound:      false,
		},
		{
			name: "common name takes precedence over scientific name",
			configMap: map[string]conf.SpeciesConfig{
				"american robin":     {Threshold: 0.8, Interval: 30},
				"turdus migratorius": {Threshold: 0.75, Interval: 60},
			},
			commonName:     "American Robin",
			scientificName: "Turdus migratorius",
			wantConfig:     conf.SpeciesConfig{Threshold: 0.8, Interval: 30}, // common name wins (fast path)
			wantFound:      true,
		},
		{
			name: "config with actions",
			configMap: map[string]conf.SpeciesConfig{
				"american robin": {
					Threshold: 0.8,
					Interval:  30,
					Actions: []conf.SpeciesAction{
						{Type: "ExecuteCommand", Command: "/usr/local/bin/notify.sh"},
					},
				},
			},
			commonName:     "American Robin",
			scientificName: "Turdus migratorius",
			wantConfig: conf.SpeciesConfig{
				Threshold: 0.8,
				Interval:  30,
				Actions: []conf.SpeciesAction{
					{Type: "ExecuteCommand", Command: "/usr/local/bin/notify.sh"},
				},
			},
			wantFound: true,
		},
		{
			name: "unicode species name",
			configMap: map[string]conf.SpeciesConfig{
				"pájaro azul": {Threshold: 0.6},
			},
			commonName:     "Pájaro Azul",
			scientificName: "Sialia sialis",
			wantConfig:     conf.SpeciesConfig{Threshold: 0.6},
			wantFound:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			config, found := lookupSpeciesConfig(tt.configMap, tt.commonName, tt.scientificName)

			assert.Equal(t, tt.wantFound, found, "found mismatch")
			assert.Equal(t, tt.wantConfig, config, "config mismatch")
		})
	}
}
