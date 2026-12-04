package classifier

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBirdNETLabelResolver_Resolve(t *testing.T) {
	t.Parallel()

	labels := []string{
		"Abroscopus albogularis_Rufous-faced Warbler",
		"Turdus merula_Eurasian Blackbird",
		"Parus major_Great Tit",
	}

	tests := []struct {
		name       string
		labels     []string
		scientific string
		want       string
	}{
		{"first label", labels, "Abroscopus albogularis", "Rufous-faced Warbler"},
		{"middle label", labels, "Turdus merula", "Eurasian Blackbird"},
		{"last label", labels, "Parus major", "Great Tit"},
		{"unknown species", []string{"Turdus merula_Eurasian Blackbird"}, "Nonexistent species", ""},
		{"lower case query", labels, "turdus merula", "Eurasian Blackbird"},
		{"upper case query", labels, "TURDUS MERULA", "Eurasian Blackbird"},
		{"no labels", nil, "Turdus merula", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			resolver := NewBirdNETLabelResolver(tt.labels)
			assert.Equal(t, tt.want, resolver.Resolve(tt.scientific, "en"))
		})
	}
}

// Compile-time check that BirdNETLabelResolver implements NameResolver.
var _ NameResolver = (*BirdNETLabelResolver)(nil)
