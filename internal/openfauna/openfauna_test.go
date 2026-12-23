package openfauna

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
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
// locale filter, the species filter, and case-insensitive keys and queries. The literal
// names are dataset facts.
func TestBuildIndex_Embedded(t *testing.T) {
	t.Parallel()

	ix, err := BuildIndex([]string{"  TURDUS MERULA  ", "Barbastella barbastellus"}, "fi")
	require.NoError(t, err)

	bird, ok := ix.CommonName("turdus merula")
	require.True(t, ok, "a case/space-varying index entry and query must still resolve")
	assert.Equal(t, "mustarastas", bird, "the fi row, not another locale's")
	bat, ok := ix.CommonName("Barbastella barbastellus")
	require.True(t, ok)
	assert.Equal(t, "mopsilepakko", bat)

	_, ok = ix.CommonName("Erithacus rubecula")
	assert.False(t, ok, "sparse index must not contain a species it did not request")
}

func TestLookup_Embedded(t *testing.T) {
	t.Parallel()

	name, ok := Lookup("  turdus MERULA  ", "fi")
	require.True(t, ok, "Lookup must match case-insensitively and trim whitespace")
	assert.Equal(t, "mustarastas", name, "Lookup must honor its locale argument")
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

func TestNilIndex_CommonNameDoesNotPanic(t *testing.T) {
	t.Parallel()

	var ix *Index // e.g. a caller that ignored a BuildIndex error
	name, ok := ix.CommonName("Turdus merula")
	assert.False(t, ok)
	assert.Empty(t, name)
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

// decodeMetaLines decodes synthetic metadata JSONL the way the lookup path does:
// each line's scientific name first, then the full record through decodeMetaRecord.
func decodeMetaLines(t *testing.T, input string) map[string]Meta {
	t.Helper()
	got := map[string]Meta{}
	for line := range strings.Lines(input) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec metadataNameRecord
		require.NoError(t, json.Unmarshal([]byte(line), &rec))
		m, ok := decodeMetaRecord([]byte(line))
		require.True(t, ok, "line must decode: %s", line)
		got[rec.ScientificName] = m
	}
	return got
}

func TestDecodeMetadataJSONL(t *testing.T) {
	t.Parallel()

	const sample = `{"scientific_name":"Aquila chrysaetos","taxonomy":{"class":"Aves","order":"Accipitriformes","family":"Accipitridae","family_common":"Hawks"},"links":{"inaturalist":{"id":"5074"},"wikipedia":{"id":"Q41181"}}}
{"scientific_name":"Turdus merula","taxonomy":{"class":"Aves","order":"Passeriformes","family":"Turdidae","family_common":""},"links":{"wikipedia":{"id":"Q25334","url":"https://en.wikipedia.org/wiki/Common_blackbird"}}}
`
	got := decodeMetaLines(t, sample)
	eagle, ok := got["Aquila chrysaetos"]
	require.True(t, ok, "missing Aquila chrysaetos")
	assert.Equal(t, "Accipitridae", eagle.Family)
	assert.Equal(t, "Hawks", eagle.FamilyCommon)
	assert.Equal(t, "Aves", eagle.Class)
	assert.Equal(t, "5074", eagle.Links["inaturalist"].ID)
	assert.Equal(t, "Q41181", eagle.Links["wikipedia"].ID)
	blackbird := got["Turdus merula"]
	assert.Equal(t, "https://en.wikipedia.org/wiki/Common_blackbird", blackbird.Links["wikipedia"].URL,
		"blackbird wikipedia url override missing")
}

// TestDecodeMetadataJSONL_ExpansionTolerant proves unknown top-level fields (e.g. a
// future "media" array) are ignored, and that an absent family_common or links key
// decodes to its zero value rather than failing.
func TestDecodeMetadataJSONL_ExpansionTolerant(t *testing.T) {
	t.Parallel()

	const input = `{"scientific_name":"Turdus merula","taxonomy":{"class":"Aves","order":"Passeriformes","family":"Turdidae"},"links":{"wikipedia":{"id":"Q25334"}},"media":[{"url":"https://example.com/img.jpg"}]}
`
	m, ok := decodeMetaLines(t, input)["Turdus merula"]
	require.True(t, ok)
	assert.Equal(t, "Aves", m.Class)
	assert.Equal(t, "Passeriformes", m.Order)
	assert.Equal(t, "Turdidae", m.Family)
	assert.Empty(t, m.FamilyCommon, "absent family_common must decode to empty, not error")
	assert.Equal(t, "Q25334", m.Links["wikipedia"].ID)
	assert.Empty(t, m.Links["inaturalist"].ID, "absent links key must decode to zero LinkEntry, not error")
}

// TestEmbeddedMetadata_RecordsDecode is the gate on the vendored metadata's shape:
// the lookup path skips undecodable lines silently, so a schema move (a renamed
// scientific_name key, a re-nested taxonomy) would otherwise strip taxonomy and
// every external link from the app with no failing test.
func TestEmbeddedMetadata_RecordsDecode(t *testing.T) {
	t.Parallel()

	var records, withFamily, withLinks int
	require.NoError(t, streamMetadataNames(func(_ string, line []byte) error {
		m, ok := decodeMetaRecord(line)
		require.True(t, ok, "embedded metadata record must decode: %.120s", line)
		records++
		if m.Family != "" {
			withFamily++
		}
		if len(m.Links) > 0 {
			withLinks++
		}
		return nil
	}))
	require.Positive(t, records, "the embedded metadata must carry records")
	assert.Greater(t, withFamily, records/2, "most embedded records must carry a family")
	assert.Greater(t, withLinks, records/2, "most embedded records must carry link ids")
}

func TestLookupMetaShared_Embedded(t *testing.T) {
	t.Parallel()

	m, ok := lookupMetaShared("Turdus merula")
	require.True(t, ok, "expected metadata for Turdus merula")
	assert.NotEmpty(t, m.Class)
	assert.NotEmpty(t, m.Family)
	assert.NotEmpty(t, m.Links["inaturalist"].ID, "iNaturalist link must be present in Links map")

	// The embedded dataset is immutable, so the memoized lookup (different casing,
	// same normalized key) must return the same metadata.
	again, ok := lookupMetaShared("turdus merula")
	require.True(t, ok)
	assert.Equal(t, m, again, "memoized metadata must match the first lookup")

	_, missA := lookupMetaShared(nonexistentSpecies)
	_, missB := lookupMetaShared(nonexistentSpecies)
	assert.False(t, missA)
	assert.False(t, missB, "an absent name stays absent on the memoized lookup")
}

// TestLookupTaxonomy_MatchesMetadataScalars pins that LookupTaxonomy is a pure
// projection of the shared metadata lookup: same found-ness and scalar fields for a
// present and an absent name alike.
func TestLookupTaxonomy_MatchesMetadataScalars(t *testing.T) {
	t.Parallel()

	for _, sci := range []string{"Turdus merula", nonexistentSpecies} {
		meta, metaOK := lookupMetaShared(sci)
		tax, taxOK := LookupTaxonomy(sci)
		assert.Equal(t, metaOK, taxOK, "found-ness must agree for %q", sci)
		assert.Equal(t, Taxonomy{
			Class:        meta.Class,
			Order:        meta.Order,
			Family:       meta.Family,
			FamilyCommon: meta.FamilyCommon,
		}, tax, "scalar fields must agree for %q", sci)
	}
}

// TestStoreMetaCache_CountMatchesEntriesUnderConcurrency proves the metaCache
// counter stays exact under concurrent inserts of the SAME new key (Sentry flagged
// a claimed overcount here). metaCache is append-only — insert-if-absent via
// LoadOrStore, with no updates or deletes — so the reserve-then-LoadOrStore pattern
// is race-correct: among N racers for one new key, exactly one wins the LoadOrStore
// and keeps its +1 (matching the single stored entry); the rest roll back. The
// invariant "metaCacheCount == live entry count" therefore holds. Not parallel: it
// touches package-global state. Run under -race.
func TestLookupCommonName_Embedded(t *testing.T) {
	t.Parallel()

	// Forward lookup: a present species resolves to a localized common name in its
	// locale. The result must round-trip through the reverse LookupScientificNames,
	// tying the two directions without hardcoding the exact localized string (which
	// upstream data may edit).
	name, found := LookupCommonName("Vulpes vulpes", "fi")
	require.True(t, found, "a present species must resolve a Finnish common name")
	require.NotEmpty(t, name)
	assert.Contains(t, LookupScientificNames([]string{name}, "fi")[name], "Vulpes vulpes",
		"the common name LookupCommonName returned must reverse-resolve to the species")

	// Memoization: a second lookup (different casing → same normalized key) returns the
	// identical cached result. This exercises the commonNameCache hit path.
	name2, found2 := LookupCommonName("VULPES VULPES", "fi")
	assert.Equal(t, found, found2)
	assert.Equal(t, name, name2, "memoized common name must match the first lookup")

	// Absent and blank names memoize as "not found" without resolving; a repeat lookup
	// of an absent name stays absent (negative-result memo path).
	absentA, okA := LookupCommonName("Notarealbird xyzzy", "fi")
	_, okB := LookupCommonName("notarealbird xyzzy", "fi")
	assert.False(t, okA)
	assert.False(t, okB, "an absent name stays absent on the memoized lookup")
	assert.Empty(t, absentA)
	_, okBlank := LookupCommonName("   ", "fi")
	assert.False(t, okBlank, "a blank name must not resolve")
}

func TestStoreCommonNameCache_CountMatchesEntriesUnderConcurrency(t *testing.T) {
	const workers = 16
	const perWorker = 200
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := range perWorker {
				// Distinct keys AND a shared hot key, so both the distinct-key and
				// same-key concurrent-insert paths run (mirrors storeMetaCache).
				storeCommonNameCache(fmt.Sprintf("cncache-conc-%d-%d", w, i), commonNameCacheEntry{found: true})
				storeCommonNameCache("cncache-conc-shared", commonNameCacheEntry{name: "x", found: true})
			}
		}(w)
	}
	wg.Wait()

	// The two counters must together equal the actual number of live entries.
	// Resolved and unresolved entries share the map but are counted against separate
	// caps, so neither counter alone matches the Range total; their sum does.
	// Robust to entries other tests added (all counted the same way); an overcount
	// would exceed the Range total.
	actual := 0
	commonNameCache.Range(func(_, _ any) bool { actual++; return true })
	assert.Equal(t, int64(actual), commonNameCacheCount.Load()+commonNameNegCacheCount.Load(),
		"the resolved+unresolved counters must equal the live entry count (no over/undercount)")
}

// TestStoreMetaCache_NegativeEntriesCannotCrowdOutPresentOnes pins the separate
// negative cap. The guide routes are reachable without auth and take any
// syntactically valid name, and the memo is append-only, so before the split a
// stream of unknown names could fill the single shared cap and permanently stop
// real species from being memoized - every later lookup then re-scanned the
// embedded dataset for the life of the process.
//
// Pushing well past metaNegCacheMaxEntries must stop admitting absent entries while
// leaving the present-entry budget untouched. Not parallel: it asserts on the
// package-global counters.
func TestStoreMetaCache_NegativeEntriesCannotCrowdOutPresentOnes(t *testing.T) {
	const flood = metaNegCacheMaxEntries + 500

	presentBefore := metaCacheCount.Load()
	negBefore := metaNegCacheCount.Load()

	// The memo and its counters are package globals, and this test deliberately
	// exhausts the negative cap. Registered before the flood so it also runs on
	// failure; without it a later test that expects an absent name to memoize
	// (TestPrimeCaches_MatchesPerNameLookups) fails depending on test order.
	t.Cleanup(func() {
		for i := range flood {
			metaCache.Delete(fmt.Sprintf("negflood-%d", i))
		}
		metaCache.Delete("negflood-present-probe")
		metaNegCacheCount.Store(negBefore)
		metaCacheCount.Store(presentBefore)
	})

	for i := range flood {
		storeMetaCache(fmt.Sprintf("negflood-%d", i), &metaCacheEntry{found: false})
	}

	assert.LessOrEqual(t, metaNegCacheCount.Load(), int64(metaNegCacheMaxEntries),
		"absent entries must stay within their own cap")
	assert.Equal(t, presentBefore, metaCacheCount.Load(),
		"a flood of unknown names must not consume any of the present-entry budget")

	// The present budget still admits a real species after the flood.
	storeMetaCache("negflood-present-probe", &metaCacheEntry{found: true})
	_, ok := metaCache.Load("negflood-present-probe")
	assert.True(t, ok, "a present entry must still be memoizable after a negative flood")
}

func TestStoreMetaCache_CountMatchesEntriesUnderConcurrency(t *testing.T) {
	const workers = 16
	const perWorker = 200
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := range perWorker {
				// Distinct keys AND a shared hot key, so both the distinct-key and
				// same-key concurrent-insert paths run.
				storeMetaCache(fmt.Sprintf("metacache-conc-%d-%d", w, i), &metaCacheEntry{found: true})
				storeMetaCache("metacache-conc-shared", &metaCacheEntry{found: true})
			}
		}(w)
	}
	wg.Wait()

	// The two counters must together equal the actual number of live entries.
	// Present and absent entries share the map but are counted against separate caps,
	// so neither counter alone matches the Range total; their sum does. Robust to
	// entries other tests added (all counted the same way); an overcount would make
	// the sum exceed the Range total.
	actual := 0
	metaCache.Range(func(_, _ any) bool { actual++; return true })
	assert.Equal(t, int64(actual), metaCacheCount.Load()+metaNegCacheCount.Load(),
		"the present+absent counters must equal the live entry count (no over/undercount)")
}

// TestExternalLinks_EmbeddedDataResolvesToExpectedHosts is the end-to-end guard the
// suite was missing: it resolves a real species' embedded link ids through the real
// embedded sources registry and asserts each URL points at that source's own host.
//
// Every other test either checks embedded ids without resolving them, or resolves
// hand-written registries. That left the pairing untested, so swapping two entries
// in data/sources.json — or the ids under those keys in metadata.jsonl — would ship
// green while sending users who click "Wikipedia" to iNaturalist.
func TestExternalLinks_EmbeddedDataResolvesToExpectedHosts(t *testing.T) {
	t.Parallel()

	const species = "Turdus merula"

	meta, ok := lookupMetaShared(species)
	require.True(t, ok, "the embedded dataset must carry metadata for a common species")
	require.NotEmpty(t, meta.Links, "the embedded metadata must carry link ids")

	links := ExternalLinks(species, "en", false)
	require.NotEmpty(t, links, "the embedded dataset must resolve links for a common species")

	// Every resolved URL must be parseable and absolute. A template that lost its
	// scheme renders a relative href that silently navigates within the dashboard.
	byName := make(map[string]string, len(links))
	for _, l := range links {
		parsed, err := url.Parse(l.URL)
		require.NoErrorf(t, err, "%s produced an unparseable URL: %q", l.Name, l.URL)
		assert.Truef(t, parsed.IsAbs(), "%s must produce an absolute URL, got %q", l.Name, l.URL)
		assert.NotEmptyf(t, parsed.Host, "%s must produce a URL with a host, got %q", l.Name, l.URL)
		byName[l.Name] = l.URL
	}

	// The anti-swap guard: each source's resolved URL must carry the id that the
	// metadata lists under THAT source's key. Swapping two entries in
	// data/sources.json, or the ids under those keys in metadata.jsonl, otherwise
	// ships green while sending users who click one source to another's page.
	reg := Sources()
	var checked int
	for sourceID, entry := range meta.Links {
		src, known := reg[sourceID]
		if !known || entry.ID == "" || entry.URL != "" {
			// Unknown to the registry, id-less, or carrying a verbatim override:
			// none of those resolve the id into the template, so there is no
			// pairing to check here.
			continue
		}
		resolved, present := byName[src.Name]
		require.Truef(t, present, "source %q (%s) resolved no link", sourceID, src.Name)
		assert.Containsf(t, resolved, entry.ID,
			"the %q link must embed that source's own id %q, got %q",
			sourceID, entry.ID, resolved)
		checked++
	}
	require.Positive(t, checked, "expected at least one id-resolved source in the embedded links")
}
