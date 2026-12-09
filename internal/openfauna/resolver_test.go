package openfauna

import (
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/logger/logtest"
)

// TestMapLocale_Table pins the birdnet-go -> openfauna locale mapping. Results are
// derived from Locales() (no hardcoded override table), so the cases cover exact
// passthrough, region-strip (pt-br -> pt), region-expand (zh -> zh_cn, lv -> lv_lv),
// uncovered languages (-> en), and trimming/casing.
func TestMapLocale_Table(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want string
	}{
		// Exact / underscore swap.
		{"en-uk", "en_uk"},
		{"en-us", "en_us"},
		{"de", "de"},
		{"fi", "fi"},
		{"es", "es"},
		{"et", "et"}, // base "et" present; must NOT expand to et_ee
		{"ja", "ja"},
		{"pt", "pt"},
		{"pt-pt", "pt_pt"},
		// Region strip: pt-br has no pt_br, falls back to base pt.
		{"pt-br", "pt"},
		// Region expand: no bare zh/lv, but a single regional variant exists.
		{"zh", "zh_cn"},
		{"lv", "lv_lv"},
		// Code-convention alias: the UI uses ISO 639-1 "nb"/"nn" for Norwegian, but
		// OpenFauna ships it under the macrolanguage code "no". Without the alias these
		// would fall through to English.
		{"nb", "no"},
		{"nn", "no"},
		{"no", "no"}, // dataset code passes through unchanged
		// Languages present in the dataset resolve to their own code (exact, or
		// "-" -> "_"); coverage level is irrelevant to the mapping.
		{"af", "af"},
		{"ar", "ar"},
		{"he", "he"},
		{"ko", "ko"},
		{"th", "th"},
		{"id", "id"},
		{"ml", "ml"},
		{"hi-in", "hi_in"},
		{"vi-vn", "vi_vn"},
		// Only codes with no exact, base, or regional match fall back to English.
		// Use reserved/unassigned codes so this stays correct as the dataset grows.
		{"zz", "en"},
		{"qaa-x", "en"},
		// Trimming and casing.
		{"  FI  ", "fi"},
		{"EN-UK", "en_uk"},
		// Degenerate input.
		{"", "en"},
		{"not-a-locale", "en"},
	}

	available := Locales()
	require.Contains(t, available, localeFallback, "the English fallback must be a dataset locale")
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()
			got := mapLocale(tc.in)
			assert.Equal(t, tc.want, got)
			// Every result must be the English fallback or a real openfauna locale.
			if got != localeFallback {
				assert.True(t, slices.Contains(available, got),
					"mapLocale must return a code present in Locales(), got %q", got)
			}
		})
	}
}

func TestResolver_RebuildResolvesFromIndexAndHotSwaps_Embedded(t *testing.T) {
	t.Parallel()

	// Start from a de state with an empty working set: names come from the slow path
	// and are memoized in that state.
	r := NewResolver()
	require.NoError(t, r.Rebuild(nil, "de"))
	assert.Equal(t, "Amsel", r.Resolve("Turdus merula", ""))
	assert.Equal(t, "Rotkehlchen", r.Resolve("Erithacus rubecula", ""))

	// Locale change (hot reload): Rebuild swaps in a fi state built from an index.
	require.NoError(t, r.Rebuild([]string{"Turdus merula", "Barbastella barbastellus", enOnlySpecies}, "fi"))
	st := r.cur.Load()
	require.NotNil(t, st)
	assert.Equal(t, "fi", st.locale, "the swap publishes the new effective locale with the new index")
	_, inFi := st.index.names[normalizeName(enOnlySpecies)]
	require.False(t, inFi, "precondition: %s must have no fi name; pick another English-only species", enOnlySpecies)

	// A bird and a bat both resolve from the swapped-in index (openfauna covers
	// Chiroptera too). Matching is case-insensitive.
	assert.Equal(t, "mustarastas", r.Resolve("  turdus MERULA ", ""))
	assert.Equal(t, "mopsilepakko", r.Resolve("Barbastella barbastellus", ""))

	// ResolveLocal serves the index, and reports a real species outside the working set
	// as a local miss: the de state's memo did not survive the swap, and ResolveLocal
	// does not run (and memoize) the slow path that Resolve would.
	name, ok := r.ResolveLocal("Turdus merula")
	assert.True(t, ok, "working-set species should resolve from memory")
	assert.Equal(t, "mustarastas", name)
	_, ok = r.ResolveLocal("Erithacus rubecula")
	assert.False(t, ok, "out-of-working-set species must be a local miss")
	_, memoized := st.cache.Load(normalizeName("Erithacus rubecula"))
	assert.False(t, memoized, "ResolveLocal must not consult the dataset")

	// A working-set species fi lacks gets its English name pre-seeded at Rebuild.
	// ResolveLocal never runs the slow path, so a hit before any Resolve proves the pre-seed.
	name, ok = r.ResolveLocal(enOnlySpecies)
	assert.True(t, ok, "an English fallback must be pre-seeded as a local hit")
	assert.Equal(t, enOnlyName, name)
	assert.Equal(t, enOnlyName, r.Resolve(enOnlySpecies, ""))
}

// TestResolver_SlowPath_Embedded covers species outside the working set: the on-demand
// Lookup in the active locale, the per-species English fallback, and the memo of both.
func TestResolver_SlowPath_Embedded(t *testing.T) {
	t.Parallel()

	// An empty working set: every Resolve below takes the on-demand path.
	r := NewResolver()
	require.NoError(t, r.Rebuild(nil, "fi"))
	assert.Equal(t, "fi", r.Locale())

	assert.Equal(t, "punarinta", r.Resolve("Erithacus rubecula", ""), "on-demand Lookup in the active locale")
	assert.Equal(t, enOnlyName, r.Resolve(enOnlySpecies, ""), "English fallback for a species fi lacks")

	st := r.cur.Load()
	for sci, want := range map[string]string{"Erithacus rubecula": "punarinta", enOnlySpecies: enOnlyName} {
		cached, ok := st.cache.Load(normalizeName(sci))
		assert.True(t, ok, "%s must be memoized", sci)
		assert.Equal(t, want, cached)
	}
}

// TestResolver_UnresolvableAndNonexistentSpecies_Embedded covers species OpenFauna cannot
// name. A working set where nothing resolves still rebuilds without error, and its species
// is pre-seeded as a known miss; a species outside the working set takes the slow path once
// and its miss is memoized. English is the active locale, so there is no fallback pass.
// "Gibberish nonexistus" is synthetic, so it stays unresolved across dataset refreshes.
func TestResolver_UnresolvableAndNonexistentSpecies_Embedded(t *testing.T) {
	t.Parallel()

	const unresolvable = "Gibberish nonexistus"
	r := NewResolver()
	require.NoError(t, r.Rebuild([]string{unresolvable}, "en"), "an index with no translations is still valid")
	assert.Equal(t, "en", r.Locale())

	st := r.cur.Load()
	require.NotNil(t, st)
	cached, ok := st.cache.Load(normalizeName(unresolvable))
	assert.True(t, ok, "an unresolvable working-set species must be pre-seeded as a known miss")
	assert.Empty(t, cached)
	assert.Empty(t, r.Resolve(unresolvable, ""))
	_, ok = r.ResolveLocal(unresolvable)
	assert.False(t, ok, "a known miss is not a local hit")

	const missSpecies = "Definitely notaspecies"
	assert.Empty(t, r.Resolve(missSpecies, ""))
	cached, ok = st.cache.Load(normalizeName(missSpecies))
	assert.True(t, ok, "a slow-path miss must be stored in the negative-result memo")
	assert.Empty(t, cached)
}

func TestResolver_NilAndZeroValue_NoPanic(t *testing.T) {
	t.Parallel()

	var nilR *Resolver
	assert.Empty(t, nilR.Resolve("Turdus merula", ""))
	assert.Empty(t, nilR.Locale())
	_, ok := nilR.ResolveLocal("Turdus merula")
	assert.False(t, ok)
	assert.Empty(t, nilR.ResolveLocalizedBatch([]string{"Turdus merula"}))

	// A freshly constructed resolver (no Rebuild yet) resolves nothing.
	r := NewResolver()
	assert.Empty(t, r.Resolve("Turdus merula", ""))
	assert.Empty(t, r.Locale())
	_, ok = r.ResolveLocal("Turdus merula")
	assert.False(t, ok)
	assert.Empty(t, r.ResolveLocalizedBatch([]string{"Turdus merula"}))
}

// Inputs of TestResolver_ConcurrentResolveDuringRebuild_NoRace. raceLocale is the first
// locale of the locale-sorted dataset and raceSpecies are among its first rows, so a
// slow-path Lookup for them stops after a few rows and the test makes no full pass.
const (
	raceLocale = "af"
	// raceReaders resolve concurrently with the swaps and with each other.
	raceReaders = 2
	// raceMinSwaps and raceMinReads keep the writer swapping until the readers have
	// run alongside it, so the overlap does not depend on goroutine scheduling.
	raceMinSwaps = 50
	raceMinReads = 200
	// raceSwapBudget bounds the swap loop. A healthy run needs well under a second; a
	// slow-path regression or dataset drift fails at the budget instead of spinning
	// until the package timeout.
	raceSwapBudget = 10 * time.Second
)

var raceSpecies = []string{"Accipiter badius", "Accipiter melanoleucus", "Accipiter minullus", "Accipiter ovampensis"}

// TestResolver_ConcurrentResolveDuringRebuild_NoRace fails under -race if the state swap
// is not atomic, a published state is changed in place, or the lookup cache is not safe
// for concurrent use. Empty working sets keep every Rebuild free of dataset passes.
// Not parallel: Rebuild logs one INFO line per call, so the test swaps the global
// logger for a WARN-level capture to keep thousands of swaps out of the test output.
func TestResolver_ConcurrentResolveDuringRebuild_NoRace(t *testing.T) {
	logtest.CaptureBufferAt(t, slog.LevelWarn)
	for _, sci := range raceSpecies {
		_, ok := Lookup(sci, raceLocale)
		require.True(t, ok, "precondition: %s must have an %s row near the start of the dataset; pick species from the first %s rows",
			sci, raceLocale, raceLocale)
	}

	swapsOverlapped := t.Run("resolve during swaps", func(t *testing.T) {
		r := NewResolver()
		require.NoError(t, r.Rebuild(nil, raceLocale))
		var reads atomic.Int64
		done := make(chan struct{})
		var wg sync.WaitGroup
		for k := range raceReaders {
			wg.Go(func() {
				for i := k; ; i += raceReaders {
					select {
					case <-done:
						return
					default:
					}
					sci := raceSpecies[i%len(raceSpecies)]
					_ = r.Resolve(sci, "")
					_, _ = r.ResolveLocal(sci)
					reads.Add(1)
				}
			})
		}
		// Only reads made after the first swap count, so reads the readers finished
		// before the writer started cannot satisfy the overlap.
		deadline := time.Now().Add(raceSwapBudget)
		var readsAtFirstSwap int64
		var swapErr error
		swaps := 0
		for ; time.Now().Before(deadline) && (swaps < raceMinSwaps || reads.Load()-readsAtFirstSwap < raceMinReads); swaps++ {
			if swapErr = r.Rebuild(nil, raceLocale); swapErr != nil {
				break
			}
			if swaps == 0 {
				readsAtFirstSwap = reads.Load()
			}
		}
		overlapped := reads.Load() - readsAtFirstSwap
		close(done)
		wg.Wait()
		// Checked only after the readers stop, so a failed Rebuild cannot leave them spinning.
		require.NoError(t, swapErr)
		assert.GreaterOrEqual(t, swaps, raceMinSwaps,
			"an empty-set Rebuild makes no dataset pass; only %d swaps fit in %v", swaps, raceSwapBudget)
		assert.GreaterOrEqual(t, overlapped, int64(raceMinReads),
			"the readers must run alongside the swaps; %d swaps overlapped only %d reads", swaps, overlapped)
	})
	if !swapsOverlapped {
		return // the cache-fill half would only repeat a slow or broken slow path
	}

	t.Run("concurrent cache fill", func(t *testing.T) {
		r := NewResolver()
		require.NoError(t, r.Rebuild(nil, raceLocale))
		var wg sync.WaitGroup
		for k := range raceReaders {
			wg.Go(func() {
				for i := range raceSpecies {
					sci := raceSpecies[(i+k)%len(raceSpecies)]
					_ = r.Resolve(sci, "")
					_, _ = r.ResolveLocal(sci)
				}
			})
		}
		wg.Wait()
	})
}

// TestMissingFromIndex checks that only species absent from the active-locale index
// are reported missing, in input order, and that names normalizing to the same key
// (duplicates, casing variants) are returned at most once so the unresolved count and
// rebuild WARN log are not inflated.
func TestMissingFromIndex(t *testing.T) {
	t.Parallel()
	// Index keys are stored normalized (lowercased/trimmed) by BuildIndex.
	active := &Index{locale: "fi", names: map[string]string{"parus major": "talitiainen"}}
	missing := missingFromIndex(
		[]string{"Parus major", "Corvus corax", "Apus apus", "Corvus corax", "corvus corax"}, active)
	assert.Equal(t, []string{"Corvus corax", "Apus apus"}, missing)
}

// TestClassifyMissing separates English-rescued species from species OpenFauna cannot
// localize at all. The input is the active-locale-missing set (see missingFromIndex);
// the unresolved group is the diagnostic the rebuild WARN log names.
func TestClassifyMissing(t *testing.T) {
	t.Parallel()
	// English has Corvus corax but not Accipiter gentilis (a taxonomy-reclassified
	// miss: OpenFauna carries fi/en only under the new name Astur gentilis).
	en := &Index{locale: "en", names: map[string]string{"corvus corax": "Northern Raven"}}

	enFallback, unresolved := classifyMissing([]string{"Corvus corax", "Accipiter gentilis"}, en)

	require.Len(t, enFallback, 1)
	assert.Equal(t, "Northern Raven", enFallback["Corvus corax"])
	assert.Equal(t, []string{"Accipiter gentilis"}, unresolved)
}

// TestClassifyMissing_EnglishActiveLocale treats every missing species as unresolved
// when English is already the active locale (en == nil, nothing wider to fall back to).
func TestClassifyMissing_EnglishActiveLocale(t *testing.T) {
	t.Parallel()
	enFallback, unresolved := classifyMissing([]string{"Corvus corax", "Gibberish nonexistus"}, nil)
	assert.Empty(t, enFallback)
	assert.Equal(t, []string{"Corvus corax", "Gibberish nonexistus"}, unresolved)
}

// TestCapJoinSpecies bounds the rendered unresolved-species log line.
func TestCapJoinSpecies(t *testing.T) {
	t.Parallel()
	assert.Empty(t, capJoinSpecies(nil, 3))
	assert.Equal(t, "a, b", capJoinSpecies([]string{"a", "b"}, 5))
	assert.Equal(t, "a, b", capJoinSpecies([]string{"a", "b"}, 2))
	assert.Equal(t, "a, b (+1 more)", capJoinSpecies([]string{"a", "b", "c"}, 2))
}

// TestRebuild_LogsUnresolvedSpecies locks the diagnostic wiring: Rebuild logs the INFO
// summary and a WARN naming each working-set species OpenFauna cannot localize, so an
// INFO-level support dump can pinpoint a "wrong name" report. Finnish is the active
// locale and enOnlySpecies is in the working set, so the log must tell an English
// fallback apart from a species with no name at all. "Gibberish nonexistus" is
// synthetic, so it stays unresolved across dataset refreshes. The capture is at INFO,
// so a record moved to debug fails. Not parallel: it swaps the global logger.
func TestRebuild_LogsUnresolvedSpecies(t *testing.T) {
	const unresolvable = "Gibberish nonexistus"
	buf := logtest.CaptureBufferAt(t, slog.LevelInfo)
	require.NoError(t, NewResolver().Rebuild([]string{"Turdus merula", enOnlySpecies, unresolvable}, "fi"))
	out := buf.String()

	assert.Contains(t, out, "openfauna name resolver rebuilt", "INFO rebuild summary must be logged")
	assert.Contains(t, out, "english_fallbacks=1", "INFO summary must count the English fallback")
	assert.Contains(t, out, "unresolved=1", "INFO summary must count only the unresolvable species")
	assert.Contains(t, out, `level=WARN msg="openfauna could not localize`, "WARN diagnostic must fire for unresolved species")
	assert.Contains(t, out, unresolvable, "WARN must name the unresolvable species")
	assert.NotContains(t, out, enOnlySpecies, "a species with an English fallback must not be flagged")
	assert.NotContains(t, out, "Turdus merula", "a species resolved in the active locale must not be flagged")
}
