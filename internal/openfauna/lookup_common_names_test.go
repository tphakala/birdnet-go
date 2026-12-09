package openfauna

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLookupCommonNames_ResolvesSecondaryModelScientificLabel(t *testing.T) {
	t.Parallel()

	// Barbastella barbastellus is a bat: scientific-only label, localized in Finnish.
	got := LookupCommonNames([]string{"Barbastella barbastellus"}, "fi")

	require.Contains(t, got, "Barbastella barbastellus")
	assert.Equal(t, "mopsilepakko", got["Barbastella barbastellus"])
}

func TestLookupCommonNames_EmptyInputReturnsEmptyMap(t *testing.T) {
	t.Parallel()

	got := LookupCommonNames(nil, "fi")
	assert.Empty(t, got)
}

func TestLookupCommonNames_FinnishTranslationForKnownSpecies(t *testing.T) {
	t.Parallel()

	// Turdus merula has a genuine Finnish translation; this test pins the exact value.
	got := LookupCommonNames([]string{"Turdus merula"}, "fi")
	require.Contains(t, got, "Turdus merula")
	assert.Equal(t, "mustarastas", got["Turdus merula"])
}

func TestLookupCommonNames_EnglishFallbackForUntranslatedLocale(t *testing.T) {
	t.Parallel()

	// enOnlySpecies has no fi row, so its name comes from the English branch of
	// lookupCommonNamesEffective (eff != localeFallback && loc == localeFallback).
	got := LookupCommonNames([]string{enOnlySpecies}, "fi")
	assert.Equal(t, map[string]string{enOnlySpecies: enOnlyName}, got)
}

func TestResolver_ResolveLocalizedBatch_UsesBuiltLocale(t *testing.T) {
	t.Parallel()

	// A scientific-only bat label outside the working set must resolve at the locale the
	// resolver was built for, English included. An empty working set publishes each state
	// without a dataset pass; only the batch scans.
	tests := []struct {
		locale string
		want   string
	}{
		{"fi", "mopsilepakko"},
		{"en", "Western Barbastelle"},
	}
	for _, tt := range tests {
		t.Run(tt.locale, func(t *testing.T) {
			t.Parallel()
			r := NewResolver()
			require.NoError(t, r.Rebuild(nil, tt.locale))
			got := r.ResolveLocalizedBatch([]string{"Barbastella barbastellus"})
			assert.Equal(t, map[string]string{"Barbastella barbastellus": tt.want}, got)
		})
	}
}

func TestResolver_ResolveLocalizedBatch_NilResolverSafe(t *testing.T) {
	t.Parallel()

	var r *Resolver
	assert.Empty(t, r.ResolveLocalizedBatch([]string{"Turdus merula"}))
}
