package v2only

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/speciesindex"
)

// fakeResolver is a minimal datastore.SpeciesNameResolver for tests.
type fakeResolver struct{ m map[string]string }

func (f fakeResolver) Resolve(sci, _ string) string { return f.m[sci] }

func (f fakeResolver) ResolveLocal(sci string) (string, bool) {
	v, ok := f.m[sci]
	return v, ok
}

// Note: the name-map construction behaviors previously exercised here through
// buildNameMaps directly (scientific-only labels searchable via a resolver, and
// resolver-localized reverse maps) now live in internal/speciesindex, where the
// shared builder is owned and golden-tested.

func TestResolveCommonName_PerchSoundClass(t *testing.T) {
	ds := &Datastore{
		log: logger.NewConsoleLogger("v2only_test", logger.LogLevelError),
	}
	idx := speciesindex.New(nil)
	idx.Rebuild([]string{"Domestic_sounds_and_home_sounds", "Domestic_animals_and_pets"}, "")
	ds.SetSpeciesIndex(idx)

	tests := []struct {
		name   string
		stored string
		want   string
	}{
		{"domestic sounds", "Domestic_sounds_and_home_sounds", "Domestic sounds and home sounds"},
		{"domestic animals", "Domestic_animals_and_pets", "Domestic animals and pets"},
		{"legacy stored fragment falls back to itself", "Domestic", "Domestic"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ds.resolveCommonName(tt.stored))
		})
	}
}
