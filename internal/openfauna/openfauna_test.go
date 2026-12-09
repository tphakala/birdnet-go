package openfauna

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// enOnlySpecies has an English common name and no Finnish row in the embedded dataset.
// TestResolver_RebuildResolvesFromIndexAndHotSwaps_Embedded asserts that precondition
// from the fi index, so a dataset refresh that adds a Finnish row fails loudly there
// instead of leaving the English-fallback tests green without reaching their branch.
const (
	enOnlySpecies = "Muscicapa tyrrhenica"
	enOnlyName    = "Mediterranean Flycatcher"
)

// unresolvableSpecies and nonexistentSpecies are synthetic binomials with no row in any
// locale, so they stay unresolved across dataset refreshes.
const (
	unresolvableSpecies = "Gibberish nonexistus"
	nonexistentSpecies  = "Definitely notaspecies"
)

// TestBuildIndex_Embedded builds one sparse index over the embedded dataset and checks the
// locale filter, the species filter, case-insensitive keys and queries, and the attached
// metadata. The literal names are dataset facts.
func TestBuildIndex_Embedded(t *testing.T) {
	t.Parallel()

	ix, err := BuildIndex([]string{"  TURDUS MERULA  ", "Barbastella barbastellus"}, "fi")
	require.NoError(t, err)
	assert.Equal(t, "fi", ix.Locale())

	bird, ok := ix.CommonName("turdus merula")
	require.True(t, ok, "a case/space-varying index entry and query must still resolve")
	assert.Equal(t, "mustarastas", bird, "the fi row, not another locale's")
	bat, ok := ix.CommonName("Barbastella barbastellus")
	require.True(t, ok)
	assert.Equal(t, "mopsilepakko", bat)

	_, ok = ix.CommonName("Erithacus rubecula")
	assert.False(t, ok, "sparse index must not contain a species it did not request")
	_, ok = ix.Meta("Erithacus rubecula")
	assert.False(t, ok)

	m, ok := ix.Meta("Turdus Merula")
	require.True(t, ok, "metadata lookup is case-insensitive")
	assert.Equal(t, "Aves", m.Class)
	assert.Equal(t, "Turdidae", m.Family)
}

func TestBuildIndex_EmptyInput_NoError(t *testing.T) {
	t.Parallel()

	ix, err := BuildIndex(nil, "fi")
	require.NoError(t, err)
	assert.Equal(t, "fi", ix.Locale())
	_, ok := ix.CommonName("Turdus merula")
	assert.False(t, ok)
}

func TestLookup_Embedded(t *testing.T) {
	t.Parallel()

	name, ok := Lookup("  turdus MERULA  ", "fi")
	require.True(t, ok, "Lookup must match case-insensitively and trim whitespace")
	assert.Equal(t, "mustarastas", name, "Lookup must honor its locale argument")
}

func TestLookupMeta_Embedded(t *testing.T) {
	t.Parallel()

	m, ok := LookupMeta("TURDUS MERULA")
	require.True(t, ok, "LookupMeta must match case-insensitively")
	assert.Equal(t, "Turdidae", m.Family)

	_, ok = LookupMeta(nonexistentSpecies)
	assert.False(t, ok)
}

func TestDataVersion_Embedded(t *testing.T) {
	t.Parallel()

	v := DataVersion()
	assert.NotEmpty(t, v)
	assert.Contains(t, v, "openfauna@", "data version should record the openfauna source commit")
}

// TestDecodeTranslationRows_NoReuseRecordAliasing pins the decoder's contract:
// values yielded to the callback may be retained (stored in a map) and must not
// be aliased to a buffer that later rows overwrite. With encoding/csv this holds
// because each row's fields are a fresh allocation; the test exists to catch a
// future refactor that decoded into a manually reused buffer and broke the
// contract the production code (BuildIndex storing fields into maps) depends on.
func TestDecodeTranslationRows_NoReuseRecordAliasing(t *testing.T) {
	t.Parallel()

	var b strings.Builder
	b.WriteString("scientific_name,locale,common_name\n")
	b.WriteString("First species,en,FirstCommonName\n")
	for i := range 200 {
		fmt.Fprintf(&b, "Other species %d,en,OtherCommonNameLongerToForceOverwrite%d\n", i, i)
	}

	stored := map[string]string{}
	err := decodeTranslationRows(strings.NewReader(b.String()), func(sci, loc, common string) error {
		stored[sci] = common
		return nil
	})
	require.NoError(t, err)
	require.Len(t, stored, 201, "every distinct row must be retained, not collapsed by aliasing")
	assert.Equal(t, "FirstCommonName", stored["First species"],
		"value stored from the first row must survive reading 200 later rows")
	assert.Equal(t, "OtherCommonNameLongerToForceOverwrite199", stored["Other species 199"])
}

func TestNilIndex_MethodsDoNotPanic(t *testing.T) {
	t.Parallel()

	var ix *Index // e.g. a caller that ignored a BuildIndex error
	name, ok := ix.CommonName("Turdus merula")
	assert.False(t, ok)
	assert.Empty(t, name)

	m, ok := ix.Meta("Turdus merula")
	assert.False(t, ok)
	assert.Empty(t, m.Family)

	assert.Empty(t, ix.Locale())
}

// TestDecodeMetadataRows_MapsTaxonomyPerRecord proves the JSON Lines decoder maps
// the nested taxonomy, ignores keys it does not read (links, media, and a
// hypothetical future key), and does not leak one record's taxonomy into the next
// record that has none.
func TestDecodeMetadataRows_MapsTaxonomyPerRecord(t *testing.T) {
	t.Parallel()

	jsonl := `{"scientific_name":"Turdus merula","taxonomy":{"class":"Aves","order":"Passeriformes","family":"Turdidae","family_common":"Thrushes"},"links":{"wikipedia":{"id":"Q25234"}},"media":[{"url":"https://m/1"}],"future_key":{"a":1}}` + "\n" +
		`{"scientific_name":"Bare species"}` + "\n" +
		`{"scientific_name":"Class only","taxonomy":{"class":"Mammalia"}}` + "\n"

	var order []string
	got := map[string]Meta{}
	err := decodeMetadataRows(strings.NewReader(jsonl), func(sci string, m Meta) error {
		order = append(order, sci)
		got[sci] = m
		return nil
	})
	require.NoError(t, err)

	assert.Equal(t, []string{"Turdus merula", "Bare species", "Class only"}, order)
	assert.Equal(t, Meta{Class: "Aves", Order: "Passeriformes", Family: "Turdidae", FamilyCommon: "Thrushes"}, got["Turdus merula"])
	assert.Equal(t, Meta{}, got["Bare species"], "a record without taxonomy must not inherit the previous record's")
	assert.Equal(t, Meta{Class: "Mammalia"}, got["Class only"])
}

// TestDecodeMetadataRows_RejectsBadRecords proves a corrupt artifact is an error
// rather than a silently shorter dataset.
func TestDecodeMetadataRows_RejectsBadRecords(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		jsonl string
	}{
		{"missing scientific_name", `{"taxonomy":{"class":"Aves"}}` + "\n"},
		{"truncated mid-record", `{"scientific_name":"Turdus merula","taxonomy":{"class":"Av`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := decodeMetadataRows(strings.NewReader(tt.jsonl), func(string, Meta) error { return nil })
			require.Error(t, err)
		})
	}
}

// TestLookupScientificNames_Embedded reverse-resolves localized common names in one pass:
// Finnish hits keyed by the caller's exact input (trimmed, case-insensitive), an English
// name fi lacks rescued by the English fallback, a name two species share after a genus
// split (both returned, sorted), and a German name, a non-fauna string and blanks that
// must be absent.
func TestLookupScientificNames_Embedded(t *testing.T) {
	t.Parallel()

	got := LookupScientificNames([]string{
		"Kettu", "  kETTu  ", "Ilves", "mopsilepakko", enOnlyName, "Hairy Woodpecker", "Amsel", "drone", "", "   ",
	}, "fi")

	assert.Contains(t, got["Kettu"], "Vulpes vulpes", "fox")
	assert.Contains(t, got["  kETTu  "], "Vulpes vulpes", "trimmed, case-insensitive, keyed by the exact input")
	assert.Contains(t, got["Ilves"], "Lynx lynx", "lynx")
	assert.Contains(t, got["mopsilepakko"], "Barbastella barbastellus", "bat")
	assert.Equal(t, []string{enOnlySpecies}, got[enOnlyName], "a name fi lacks resolves through English")
	assert.Equal(t, []string{"Dryobates villosus", "Leuconotopicus villosus"}, got["Hairy Woodpecker"],
		"every species carrying the name, sorted")
	for _, miss := range []string{"Amsel", "drone", "", "   "} {
		assert.NotContains(t, got, miss, "another locale's name, a non-fauna string or a blank must be absent")
	}
}

func TestReverseResolveToScientificNames_Embedded(t *testing.T) {
	t.Parallel()

	got := ReverseResolveToScientificNames([]string{"mopsilepakko", "Hairy Woodpecker", "drone"}, "fi")
	assert.Contains(t, got["mopsilepakko"], "barbastella barbastellus", "bat, lower-cased")
	assert.Equal(t, []string{"dryobates villosus", "leuconotopicus villosus"}, got["Hairy Woodpecker"],
		"every resolved scientific name is lower-cased, not just the first")
	assert.NotContains(t, got, "drone", "an unmatched name must be absent from the result")

	empty := ReverseResolveToScientificNames(nil, "fi")
	assert.NotNil(t, empty, "must return an empty, non-nil map for empty input")
	assert.Empty(t, empty)
}

// TestReverseResolveToScientificSet_Embedded flattens every entry's names into one
// lower-cased set. It runs with English as the active locale, which no other reverse test
// covers.
func TestReverseResolveToScientificSet_Embedded(t *testing.T) {
	t.Parallel()

	got := ReverseResolveToScientificSet([]string{"Eurasian Blackbird", "Hairy Woodpecker"}, "en")
	for _, sci := range []string{"turdus merula", "dryobates villosus", "leuconotopicus villosus"} {
		assert.Contains(t, got, sci, "every entry's names, flattened and lower-cased")
	}

	empty := ReverseResolveToScientificSet(nil, "en")
	assert.NotNil(t, empty, "must return an empty, non-nil set for empty input")
	assert.Empty(t, empty)
}
