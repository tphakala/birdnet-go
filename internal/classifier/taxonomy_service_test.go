package classifier

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/conf/conftest"
)

func TestNewTaxonomyService_EmbeddedLoads(t *testing.T) {
	t.Parallel()
	svc, err := newTaxonomyService("")
	require.NoError(t, err)
	require.NotNil(t, svc)
	assert.NotEmpty(t, svc.taxonomyMap, "embedded taxonomy map must be populated")
	assert.NotEmpty(t, svc.sciIndex, "scientific index must be populated")
}

func TestNewTaxonomyService_CustomPathMissingFails(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "does-not-exist-taxonomy.json")
	svc, err := newTaxonomyService(missing)
	require.Error(t, err)
	assert.Nil(t, svc)
	assert.Contains(t, err.Error(), "does-not-exist-taxonomy", "error must name the unreadable taxonomy file")
}

// TestTaxonomyService_MatchesFreeFunctions pins that the service returns the same
// code, name and found flags as the free GetSpeciesCodeFromName and
// GetSpeciesNameFromCode it delegates to. The labels cover a species the taxonomy
// knows, a legacy code that is remapped, and a species absent from the taxonomy
// (a placeholder code that maps back to no name); an unknown code covers the
// not-found answer of nameFromCode.
func TestTaxonomyService_MatchesFreeFunctions(t *testing.T) {
	t.Parallel()
	freeMap, freeIndex, err := LoadTaxonomyData("")
	require.NoError(t, err)
	svc, err := newTaxonomyService("")
	require.NoError(t, err)

	tests := []struct {
		name      string
		label     string
		wantFound bool
	}{
		{"known species", "Turdus merula_Eurasian Blackbird", true},
		{"legacy code remapped", "Larus argentatus_Herring Gull", true}, // "hergul" -> "amhgul1"
		{"species absent from the taxonomy", "Definitely Notaspecies_Placeholder Only", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wantCode, wantOK := GetSpeciesCodeFromName(freeMap, freeIndex, tt.label)
			require.Equal(t, tt.wantFound, wantOK, "the label must take the intended path in the free function")

			gotCode, gotOK := svc.speciesCode(tt.label)
			assert.Equal(t, wantOK, gotOK, "found flag must match")
			assert.Equal(t, wantCode, gotCode, "code must match")

			wantName, wantNameOK := GetSpeciesNameFromCode(freeMap, wantCode)
			gotName, gotNameOK := svc.nameFromCode(wantCode)
			assert.Equal(t, wantNameOK, gotNameOK, "found flag must match for code %q", wantCode)
			assert.Equal(t, wantName, gotName, "name must match for code %q", wantCode)
		})
	}

	_, ok := svc.nameFromCode("definitely-not-a-code")
	assert.False(t, ok, "an unknown code must report not-found")
}

// TestOrchestrator_TaxonomyAccessors_AfterDelete documents the intentional
// post-Delete behavior change: the taxonomy is orchestrator-owned and immutable, so
// the taxonomy accessors still answer after the primary model is released, where
// they previously returned empty. No running install can observe this (Delete runs
// only at shutdown).
func TestOrchestrator_TaxonomyAccessors_AfterDelete(t *testing.T) {
	settings := conftest.GetTestSettings()
	enableBirdNETV24(settings) // models.enabled is authoritative (Phase 4); name v2.4 so it loads
	o, err := NewOrchestrator(settings)
	if err != nil {
		t.Skipf("Skipping: model not available in test environment: %v", err)
	}
	requireV24Loaded(t, o) // skip when the embedded model is compiled out (noembed)

	const label = "Turdus merula_Eurasian Blackbird"
	wantCode, wantCodeOK := o.GetSpeciesCode(label)
	require.True(t, wantCodeOK, "a known species must resolve to a real code, not a placeholder")
	wantName, wantNameOK := o.GetSpeciesNameFromCode(wantCode)
	require.True(t, wantNameOK, "the resolved code must round-trip to a name before Delete")

	o.Delete()

	gotCode, gotCodeOK := o.GetSpeciesCode(label)
	assert.Equal(t, wantCodeOK, gotCodeOK, "GetSpeciesCode must still answer after Delete")
	assert.Equal(t, wantCode, gotCode, "GetSpeciesCode must return the same code after Delete")

	gotName, gotNameOK := o.GetSpeciesNameFromCode(wantCode)
	assert.Equal(t, wantNameOK, gotNameOK, "GetSpeciesNameFromCode must still answer after Delete")
	assert.Equal(t, wantName, gotName, "GetSpeciesNameFromCode must return the same name after Delete")
}

// TestOrchestrator_TaxonomyWrappers exercises the orchestrator's taxonomy accessors
// end to end on a real orchestrator, so a regression in the delegation to the
// taxonomy service, the placeholder-code path, or the ResolveName override is caught
// (the service-level parity tests cover speciesCode/nameFromCode directly, but not
// the public wrappers).
func TestOrchestrator_TaxonomyWrappers(t *testing.T) {
	settings := conftest.GetTestSettings()
	enableBirdNETV24(settings) // models.enabled is authoritative (Phase 4); name v2.4 so it loads
	o, err := NewOrchestrator(settings)
	if err != nil {
		t.Skipf("Skipping: model not available in test environment: %v", err)
	}
	requireV24Loaded(t, o) // skip when the embedded model is compiled out (noembed)
	t.Cleanup(func() { o.Delete() })

	// A species present in the taxonomy splits correctly and resolves to a code; a
	// real (non-placeholder) code round-trips through GetSpeciesNameFromCode.
	const known = "Turdus merula_Eurasian Blackbird"
	sci, _, code := o.EnrichResultWithTaxonomy(known)
	assert.Equal(t, "Turdus merula", sci, "scientific name must be split from the label")
	require.NotEmpty(t, code, "a known species must resolve to a code")
	name, ok := o.GetSpeciesNameFromCode(code)
	require.True(t, ok, "a known species's code must round-trip through GetSpeciesNameFromCode")
	assert.NotEmpty(t, name, "a resolvable code must map to a non-empty name")

	// A species absent from the taxonomy still splits and gets the deterministic
	// placeholder code (never empty), matching the free function.
	const unknown = "Zzz notaspecies_Placeholder Only"
	usci, _, ucode := o.EnrichResultWithTaxonomy(unknown)
	assert.Equal(t, "Zzz notaspecies", usci)
	assert.Equal(t, GeneratePlaceholderCode(unknown), ucode, "an unknown species must get the placeholder code")
}

// TestTaxonomyService_LogMissingCodes exercises the debug-logging branches directly:
// the orchestrator path only reaches logMissingCodes with a complete corpus and, by
// default, debug off, so the missing-species loop and the ">N more" truncation are
// otherwise untested. The log output is debug-only; this asserts the branch logic
// runs without panicking for both phrasings and both debug states.
func TestTaxonomyService_LogMissingCodes(t *testing.T) {
	t.Parallel()
	// A tiny taxonomy that knows one species, so every other label is "missing".
	svc := &taxonomyService{
		taxonomyMap: TaxonomyMap{"Turdus merula_Eurasian Blackbird": "eurbla"},
		sciIndex:    ScientificNameIndex{"Turdus merula": "eurbla"},
	}
	labels := make([]string, 0, 1+maxMissingSpeciesLogged+5)
	labels = append(labels, "Turdus merula_Eurasian Blackbird")
	for i := range maxMissingSpeciesLogged + 5 {
		labels = append(labels, fmt.Sprintf("Genus species%d_Common %d", i, i))
	}
	// Both phrasings with debug on exercise the loop and the truncation branch.
	assert.NotPanics(t, func() { svc.logMissingCodes(labels, true, true) })
	assert.NotPanics(t, func() { svc.logMissingCodes(labels, false, true) })
	// Debug off is the early-return path (no scan, no logging).
	assert.NotPanics(t, func() { svc.logMissingCodes(labels, false, false) })
}
