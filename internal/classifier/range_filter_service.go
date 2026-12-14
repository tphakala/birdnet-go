// range_filter_service.go
//
// rangeFilterService owns the range-filter backend, its lifecycle, prediction,
// scoring, occurrence cache and coverage/status, decoupled from the primary
// classifier instance. This state previously lived on the primary *BirdNET instance
// (bn.rangeFilter, bn.speciesCache); moving it to an orchestrator-owned service is a
// behavior-preserving refactor:
// the backend is selected from the same settings, scored identically, and the
// occurrence cache keys are unchanged. See internal/classifier/range_filter.go for
// the shared scoring helpers (scoreProbableSpecies, addUserOverrideSpeciesScores) that
// this service's predict path and BuildRangeFilter both use.
//
// Concurrency model (the load-bearing part):
//   - state is an immutable *rangeFilterState published behind an atomic.Pointer.
//     Non-predicting readers (runtime state, coverage, the mapped view) load it
//     lock-free.
//   - mu is a LEAF mutex. It is held only across a backend prediction (the
//     ONNX/TFLite session is not goroutine-safe) and the reload pointer swap.
//     Nothing acquires o.mu, entry.mu or bn.mu while holding mu, so mu can never
//     participate in a lock inversion. Reload builds the new backend fully unlocked
//     against a classifier-label snapshot the caller took under o.mu.RLock and
//     released first, then takes mu only for the swap and the old-backend Close().
package classifier

import (
	"fmt"
	"maps"
	"math"
	"os"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/inference"
	onnx "github.com/tphakala/birdnet-go/internal/inference/onnx"
	"github.com/tphakala/birdnet-go/internal/inference/tflite"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/wallclock"
)

// debugFunc gates a formatted debug line the way BirdNET.Debug does, so relocated
// range-filter log lines stay byte-identical. It is nil-safe via the service's
// Debug helper.
type debugFunc = func(format string, v ...any)

// participantLabels pairs a range-filter-participating classifier's registry ID
// with a snapshot of its label set. The labels are captured under the model lock
// and the lock released before the snapshot is used, so a build that consumes them
// runs entirely unlocked (see Orchestrator.rangeFilterView).
type participantLabels struct {
	id     string
	labels []string
}

// rangeFilterView is the immutable snapshot the service needs to build a
// range-filter backend independent of which acoustic classifier is loaded. It
// supersedes classifierView's single-anchor identity: instead of one classifier,
// it carries every loaded classifier that participates in range filtering
// (ParticipatesInRangeFilter), so an install running Perch v2, BirdNET v3.0 or
// BirdNET+ v3.0 without BirdNET v2.4 loaded builds a real backend with the v3.0
// geomodel rather than an empty one.
//
// participants lead with BirdNET v2.4 (when loaded) and are otherwise byte-sorted
// by registry ID, mirroring orderedEntryRefs so label unions resolve
// deterministically regardless of Go's randomized map iteration. The caller
// snapshots each label set under the model locks and releases them before the
// build, keeping buildMetaModel fully unlocked.
type rangeFilterView struct {
	// modelsDir is the gallery models directory, for geomodel auto-selection.
	modelsDir string
	// participants is every loaded classifier that participates in range filtering,
	// with its label snapshot, in the order described above.
	participants []participantLabels
	// v24Labels is BirdNET v2.4's label set when v2.4 is loaded, else nil. It gates
	// the v2.4-specific backend paths (embedded/strict MData, arm64 ONNX default,
	// TFLite fallback), which are byte-identical to the classifierView era whenever
	// v2.4 is loaded.
	v24Labels []string
	// wantsGeomodel is true when any participant's label space fits the mapped
	// geomodel v3 backend (rangeFilterCompatGeomodel: Perch v2, BirdNET v3.0, BirdNET+ v3.0). A
	// v2.4-only install leaves this false and stays on MData.
	wantsGeomodel bool
}

// classifierMapping is one participant's geomodel coverage: its registry ID, the
// label snapshot the coverage was computed from, and how many of those labels the
// loaded geomodel backend can score (mapped) versus cannot (unmapped). It is the
// per-participant unit the status surface reports and, from Phase 4 PR A2 onward,
// the inclusion-list build consumes. When no geomodel backend is loaded, mapped and
// unmapped are both zero (coverage is not computed), matching the pre-view status
// behavior of leaving the counters at zero.
type classifierMapping struct {
	id       string
	labels   []string
	mapped   int
	unmapped int
}

// buildClassifierViews computes per-participant geomodel coverage for every
// classifier in view, against the loaded backend's geomodel label set (geoLabels).
// It reuses ComputeGeomodelCoverage, so a participant's counts are byte-identical to
// the per-model coverage the status surface computed inline before. geoLabels is the
// mappedRangeFilter's geomodelLabels, or nil/empty when the backend is not a mapped
// geomodel (legacy MData, strict ONNX, or none), in which case coverage stays zero.
func buildClassifierViews(view rangeFilterView, geoLabels []string) []classifierMapping {
	views := make([]classifierMapping, 0, len(view.participants))
	for _, p := range view.participants {
		cm := classifierMapping{id: p.id, labels: p.labels}
		if len(geoLabels) > 0 {
			cm.mapped, cm.unmapped = ComputeGeomodelCoverage(p.labels, geoLabels)
		}
		views = append(views, cm)
	}
	return views
}

// rangeFilterBackendKind names which range-filter backend a rangeFilterState holds.
// It is surfaced (as its string value) on the status and health surfaces so a mixed
// classifier set is honest about which backend, if any, is filtering.
type rangeFilterBackendKind string

const (
	// rfKindNone means no range-filter backend is loaded (no geomodel and no v2.4
	// MData): filtering is off.
	rfKindNone rangeFilterBackendKind = "none"
	// rfKindGeomodelV3 is the universal mapped BirdNET geomodel v3, applied to every
	// participant regardless of which acoustic classifier is loaded.
	rfKindGeomodelV3 rangeFilterBackendKind = "geomodel_v3"
	// rfKindMDataV2 is the legacy BirdNET v2.4 MData range filter (embedded TFLite or
	// strict ONNX). It only works while v2.4 is loaded.
	rfKindMDataV2 rangeFilterBackendKind = "mdata_v2"
	// rfKindMDataV1 is the v1 legacy MData model (rangefilter.model=legacy), v2.4 only.
	rfKindMDataV1 rangeFilterBackendKind = "mdata_v1"
)

// coveredLabels is the classifier-side label space the range-filter backend maps
// onto: BirdNET v2.4's labels when v2.4 is loaded (so existing v2.4 installs stay
// byte-identical, and legacy MData, which only maps the 6522 v2.4 labels, always uses
// them), otherwise the union of the loaded participants' labels (so an install running
// Perch v2, BirdNET v3.0 or BirdNET+ v3.0 without BirdNET v2.4 loaded maps and fails
// open over its own species). Returns nil when no participant is loaded (N=0).
func (v rangeFilterView) coveredLabels(settings *conf.Settings) []string {
	if v.v24Labels != nil {
		// v2.4 loaded: prefer the PUBLISHED v2.4 label set (settings.BirdNET.Labels), not
		// the view's bn.Labels() clone. The two hold the same species but can differ in
		// order (bn.Settings vs the atomic snapshot), and the pre-decouple fail-open and
		// backfill paths indexed the published slice, so using it keeps the inclusion list
		// and the name-resolver dedup byte-identical (invariant I1). On the post-construction
		// retry path (v2.4 failed at construction, loaded later via LoadModel), the global
		// snapshot never received labels, so fall back to the loaded instance's own labels
		// to avoid an empty covered set that would fail the inclusion list CLOSED.
		if len(settings.BirdNET.Labels) > 0 {
			return settings.BirdNET.Labels
		}
		return v.v24Labels
	}
	if len(v.participants) == 0 {
		return nil
	}
	sets := make([][]string, 0, len(v.participants))
	for _, p := range v.participants {
		sets = append(sets, p.labels)
	}
	return unionLabels(sets...)
}

// rangeFilterState is the immutable, atomically published snapshot of the loaded
// range-filter backend. A new one is built unlocked on reload and swapped under
// rfs.mu. A non-nil *rangeFilterState whose backend is nil represents "no range
// filter loaded", so readers never dereference a nil pointer.
type rangeFilterState struct {
	// backend is the active range-filter implementation: a *mappedRangeFilter for
	// the geomodel path, a plain ONNX range filter for the strict path, a TFLite
	// range filter for the legacy path, or nil when none is loaded. It is NOT
	// goroutine-safe and frees native resources in Close(); a prediction reads it
	// and runs the native call under rfs.mu, and reload Close()s the replaced
	// backend under rfs.mu, so a swap can never free a backend mid-prediction.
	backend inference.RangeFilter
	// fellBack is true when the configured ONNX geomodel could not be loaded and the
	// classifier fell back to its embedded TFLite range filter. Reported for health.
	fellBack bool
	// generation is a monotonic counter bumped on every backend swap, written only
	// under rfs.mu and read lock-free via loadState() elsewhere. It makes the
	// swap+cache-invalidate atomic to the occurrence-cache readers, which take
	// speciesCacheMu rather than rfs.mu: a speciesCacheEntry is tagged with the
	// generation it was computed under and served only while that generation is still
	// current, so an entry produced against a superseded backend is rejected the instant
	// the swap publishes a new generation, without waiting for clearSpeciesCache to run.
	generation uint64
	// kind names which range-filter backend this state holds (geomodel_v3, mdata_v2,
	// mdata_v1, or none). Surfaced on the status/health API so a mixed set is honest
	// about which backend is filtering, and decides whether the geomodel serves the
	// loaded models (RangeFilterStatus).
	kind rangeFilterBackendKind
	// coveredLabels is the classifier-side label space the backend maps onto: BirdNET
	// v2.4's labels when v2.4 is loaded (byte-identical to the pre-decouple behavior),
	// otherwise the union of the loaded participants' labels. The synthetic-zero
	// fail-open path and scoreProbableSpecies index this slice, so an install running
	// Perch v2, BirdNET v3.0 or BirdNET+ v3.0 without BirdNET v2.4 loaded fails open over
	// its own species instead of an empty v2.4 list.
	coveredLabels []string
	// participants is the participant snapshot (registry ID + label set) this state's
	// backend was actually built over, in rangeFilterView order. The status surface and
	// the inclusion-list backfill read it instead of the live view, so a failed rebuild
	// that kept the previous backend (rollback) cannot report a just-loaded participant
	// as covered, and the display and gate lists are built from the same set (the
	// display/gate reconciliation in Phase 4 PR B2). Empty on a torn-down or fresh service.
	participants []participantLabels
	// anchoredOnV24 records that coveredLabels is BirdNET v2.4's label space because v2.4
	// was loaded at build time; false means coveredLabels is the participant union. It
	// lets the coverage and backfill rules key on what the backend was built over rather
	// than re-reading the live view (which can have drifted since the build).
	anchoredOnV24 bool
	// reloadFailed is true only on a state published by a failed reload (a fresh no-backend
	// state, or a copy of the retained state). Every other publication leaves it false.
	reloadFailed bool
}

// rangeFilterService owns the range-filter backend and occurrence cache.
type rangeFilterService struct {
	// buildMu serializes reloads with each other. It is held across the whole
	// reload (the unlocked build AND the swap), because reload is reachable
	// concurrently: ReloadModel runs on the monitor goroutine while
	// ReloadForVariantSwap and ReloadRangeFilter run on API HTTP goroutines
	// (model install/uninstall/variant-swap). Serializing here replaces the bn.mu
	// hold that previously serialized every range-filter rebuild, without blocking
	// predictions (which take mu, not buildMu). Lock order: buildMu is taken before
	// mu during the swap and never the other way, and predictions never take buildMu,
	// so no inversion is possible.
	buildMu sync.Mutex
	// closed is set by close() under buildMu and checked by reload() under buildMu.
	// It prevents a reload that raced an orchestrator teardown (both run unlocked
	// relative to o.mu) from building a fresh native backend AFTER close() already
	// tore the service down, which would leak that backend's native session forever.
	closed bool
	// mu is a leaf lock held across a backend prediction and the reload swap; see
	// the file header. It is a plain Mutex, not an RWMutex: non-predicting readers
	// use state.Load() lock-free, so the only holders are prediction and reload.
	mu    sync.Mutex
	state atomic.Pointer[rangeFilterState]

	// speciesCache memoizes occurrence-index maps keyed by date+lat/lon+model, moved
	// verbatim from *BirdNET. Guarded by its own RWMutex, independent of mu.
	speciesCacheMu sync.RWMutex
	speciesCache   map[string]*speciesCacheEntry

	// debug gates debug log lines like BirdNET.Debug (on the globally published
	// settings). May be nil in tests; use the Debug helper.
	debug debugFunc

	// afterReload, when set, runs after every reload returns (success, failure or the
	// closed early return) and after buildMu is released, so it may read the status that
	// takes locks reload holds. Set once before the service is shared; may be nil.
	afterReload func()
}

// newRangeFilterService returns a service with an empty (no-backend) state.
func newRangeFilterService(debug debugFunc) *rangeFilterService {
	rfs := &rangeFilterService{
		speciesCache: make(map[string]*speciesCacheEntry),
		debug:        debug,
	}
	rfs.state.Store(&rangeFilterState{})
	return rfs
}

// Debug mirrors BirdNET.Debug for relocated log lines.
func (rfs *rangeFilterService) Debug(format string, v ...any) {
	if rfs.debug != nil {
		rfs.debug(format, v...)
	}
}

// loadState returns the current immutable state (never nil).
func (rfs *rangeFilterService) loadState() *rangeFilterState {
	if s := rfs.state.Load(); s != nil {
		return s
	}
	return &rangeFilterState{}
}

// hasParticipant reports whether id is in the participant set this state's backend was
// built over. Coverage is reported only for participants the active backend actually
// mapped, so a participant loaded after a failed rebuild (which kept the old backend) is
// not falsely reported as covered.
func (s *rangeFilterState) hasParticipant(id string) bool {
	for i := range s.participants {
		if s.participants[i].id == id {
			return true
		}
	}
	return false
}

// backendKind returns the loaded backend kind, mapping the zero value (an unpublished
// initial state or a torn-down service, whose kind is the empty string) to rfKindNone.
// The status/health surfaces and the participation log report this as the JSON "backend"
// field, whose contract is one of "geomodel_v3", "mdata_v2", "mdata_v1", or "none": the
// empty string is never a valid value, so it must be normalized here rather than leaked.
func (rfs *rangeFilterService) backendKind() rangeFilterBackendKind {
	if k := rfs.loadState().kind; k != "" {
		return k
	}
	return rfKindNone
}

// reload rebuilds the range-filter backend from settings and swaps it in
// transactionally. The new backend is built entirely UNLOCKED; rfs.mu is taken
// only for the atomic swap and to Close the replaced backend. On a build failure
// with a backend already loaded, nothing is swapped and the previous backend keeps
// serving (the rollback contract that BirdNET.ReloadRangeFilter provided); on a
// build failure with NO backend loaded, the fresh participant covered labels are
// published with kind none so the service fails open (see the error branch below).
// The species cache is cleared on a successful swap because the backend changed.
// Every return path, including the already-closed one, runs afterReload once buildMu
// is released.
func (rfs *rangeFilterService) reload(settings *conf.Settings, viewFn func() rangeFilterView) error {
	// Registered before the buildMu defer below so it runs after the unlock.
	if rfs.afterReload != nil {
		defer rfs.afterReload()
	}
	// Serialize reloads: concurrent build+swap from the monitor and API goroutines
	// would otherwise race the atomic swap (late-writer-wins) and double-Close.
	rfs.buildMu.Lock()
	defer rfs.buildMu.Unlock()

	// If the service was already torn down (a reload racing an orchestrator Delete,
	// both of which run unlocked relative to o.mu), do not build a fresh backend: it
	// would never be closed and its native session would leak. close() sets this flag
	// under the same buildMu, so the check and the teardown are serialized.
	if rfs.closed {
		return nil
	}

	// Snapshot the participant topology INSIDE buildMu, not before it. If the caller
	// evaluated the view first, two reloads racing a model install against an uninstall
	// could enter buildMu in the opposite order to how they read the topology, and the
	// loser would publish a stale participant set. Reading the view here makes the
	// reload that wins buildMu last also the one that read the newest topology.
	//
	// Lock edge: viewFn (Orchestrator.rangeFilterView) takes o.mu.RLock then entry.mu
	// (releasing each before Labels()), so this adds buildMu -> o.mu -> entry.mu -> bn.mu
	// to the hierarchy. It is deadlock-free because NO path holds o.mu (or a lock above
	// it) while acquiring buildMu: every reload/close caller releases o.mu first
	// (NewOrchestrator and ReloadRangeFilter hold nothing; reloadEntry step 7 holds only
	// o.reloadMu; LoadModel/UnloadModel call in after releasing o.mu; Delete likewise).
	// Do not call reload or close while holding o.mu.
	view := viewFn()

	backend, kind, fellBack, err := buildMetaModel(settings, view, rfs.debug)
	if err != nil {
		// Rollback contract: a build failure keeps a previously-loaded backend serving, so
		// a transient reload error never tears down a working range filter. But when NO
		// backend is currently loaded (the initial build failed, or a prior build produced
		// none), the published state still carries the OLD covered-label space (nil on a
		// fresh service). The fail-open paths score over coveredLabels, so leaving it nil
		// would synthesize an EMPTY inclusion list and drop every detection on a
		// location-configured install running Perch v2, BirdNET v3.0 or BirdNET+ v3.0
		// without BirdNET v2.4 loaded: the exact fail-closed regression this decoupling
		// exists to prevent. Running those models with no range-filter backend is a flawed
		// state, not a supported mode; failing open is its degraded path. Publish the fresh
		// covered labels with no backend (kind none) so the service fails OPEN over the
		// loaded participants, while still returning the error so the caller surfaces and
		// logs the build failure.
		rfs.mu.Lock()
		if cur := rfs.loadState(); cur.backend == nil {
			rfs.state.Store(&rangeFilterState{
				kind:          rfKindNone,
				coveredLabels: view.coveredLabels(settings),
				participants:  view.participants,
				anchoredOnV24: view.v24Labels != nil,
				generation:    cur.generation + 1,
				reloadFailed:  true,
			})
			rfs.mu.Unlock()
			rfs.clearSpeciesCache()
		} else {
			// Keep the retained backend and generation; only mark the failure.
			marked := *cur
			marked.reloadFailed = true
			rfs.state.Store(&marked)
			rfs.mu.Unlock()
		}
		return errors.New(err).
			Component("classifier.rangefilter").
			Category(errors.CategoryModelInit).
			Context("operation", "reload_range_filter").
			Build()
	}
	covered := view.coveredLabels(settings)

	rfs.mu.Lock()
	old := rfs.loadState()
	// Bump the generation with the swap so cache entries computed against the old
	// backend become logically stale to readers the moment this store is published,
	// even before clearSpeciesCache runs below. Every generation write (this swap, the
	// no-backend fail-open publish above, close, and swapTestBackend) happens under
	// rfs.mu, so the increment cannot race another writer.
	newGen := old.generation + 1
	rfs.state.Store(&rangeFilterState{
		backend:       backend,
		kind:          kind,
		fellBack:      fellBack,
		coveredLabels: covered,
		participants:  view.participants,
		anchoredOnV24: view.v24Labels != nil,
		generation:    newGen,
	})
	// Close the replaced backend under rfs.mu: every prediction is serialized by the
	// same lock, so none is using the old backend at close time (issue #3336). A full
	// rebuild always produces a distinct backend (or nil), so the pointer compare is
	// sufficient; there is no shared-session aliasing to guard against.
	if old.backend != nil && old.backend != backend {
		old.backend.Close()
	}
	rfs.mu.Unlock()

	rfs.clearSpeciesCache()
	rfs.Debug("range filter backend swapped; occurrence cache invalidated (generation %d, kind=%s, fell_back=%t)", newGen, kind, fellBack)
	return nil
}

// close releases the backend and clears the cache. Called on orchestrator teardown.
// Serialized against reload via buildMu so a teardown racing an in-flight reload
// cannot double-Close or leak a just-built backend.
func (rfs *rangeFilterService) close() {
	rfs.buildMu.Lock()
	defer rfs.buildMu.Unlock()

	// Mark closed under buildMu so a reload that raced this teardown aborts before
	// building instead of leaking a fresh native backend into a dead service.
	rfs.closed = true

	rfs.mu.Lock()
	old := rfs.loadState()
	// Bump the generation on teardown too, so any cache entry that outlives the clear
	// below is rejected by a concurrent reader on generation mismatch.
	rfs.state.Store(&rangeFilterState{generation: old.generation + 1})
	if old.backend != nil {
		old.backend.Close()
	}
	rfs.mu.Unlock()
	rfs.clearSpeciesCache()
}

// runtimeState reports whether a backend is loaded and whether it is the embedded
// TFLite fallback. Lock-free.
func (rfs *rangeFilterService) runtimeState() (active, fellBack bool) {
	s := rfs.loadState()
	return s.backend != nil, s.fellBack
}

// mappedView returns the active backend as a *mappedRangeFilter (the geomodel
// path), lock-free. ok is false when no geomodel range filter is loaded. Its
// build-time fields (geomodelLabels, geomodelIndex, vocab, classifierToGeo) are
// immutable after publication, so the lock-free callers here (GeomodelSpeciesInfo
// and the heatmap service) may read them without a lock; a concurrent reload swaps
// the whole state pointer rather than mutating those fields. The one exception is
// unmappedScore, which predict updates under rfs.mu on the BuildRangeFilter path; no
// lock-free caller reads it, so this accessor stays lock-free.
func (rfs *rangeFilterService) mappedView() (mrf *mappedRangeFilter, ok bool) {
	mrf, ok = rfs.loadState().backend.(*mappedRangeFilter)
	return mrf, ok
}

// lockedBatchFilter returns the mapped backend for batch inference together with a
// release func, holding rfs.mu across the caller's batch prediction because the
// backend session is not goroutine-safe. The caller MUST call the release func.
func (rfs *rangeFilterService) lockedBatchFilter() (*mappedRangeFilter, func(), error) {
	rfs.mu.Lock()
	backend := rfs.loadState().backend
	// Keep the two error cases distinct (as the former lockedMappedRangeFilter did):
	// "not loaded" for a nil backend versus "not batch-capable" for a non-mapped one,
	// so callers can tell a missing range filter from a legacy/strict one.
	if backend == nil {
		rfs.mu.Unlock()
		return nil, func() {}, errors.Newf("range filter not loaded").
			Component("classifier.rangefilter").
			Category(errors.CategoryValidation).
			Build()
	}
	mrf, ok := backend.(*mappedRangeFilter)
	if !ok {
		rfs.mu.Unlock()
		return nil, func() {}, errors.Newf("range filter does not support batch inference").
			Component("classifier.rangefilter").
			Category(errors.CategoryValidation).
			Build()
	}
	return mrf, rfs.mu.Unlock, nil
}

// invalidateSpeciesCache bumps the generation and then clears the occurrence cache,
// for an invalidation that is NOT a backend swap: a settings rebuild, where the
// exclude list or the location changed the scores the index is built from while the
// backend stayed the same.
//
// The bump is what makes the invalidation atomic to cache readers. clearSpeciesCache
// alone leaves a window: a reader already past its cache miss, scoring against the
// superseded settings snapshot, publishes its index after the clear, and the write
// path accepts it because genBefore == genNow. The entry is keyed only on day,
// location and model, so it would then answer every lookup until the day rolled over.
// Bumping first makes that late write carry a stale generation, so it is rejected.
func (rfs *rangeFilterService) invalidateSpeciesCache() {
	rfs.mu.Lock()
	// Copy the published state and bump only the generation: the backend, its kind and
	// the label space are unchanged by a settings rebuild, and the backend must not be
	// closed here. Every generation write happens under rfs.mu, so the increment cannot
	// race another writer.
	next := *rfs.loadState()
	next.generation++
	rfs.state.Store(&next)
	rfs.mu.Unlock()

	rfs.clearSpeciesCache()
}

// clearSpeciesCache clears the occurrence cache. Called on backend change, model
// reload, node delete, or location update.
func (rfs *rangeFilterService) clearSpeciesCache() {
	rfs.speciesCacheMu.Lock()
	clear(rfs.speciesCache)
	rfs.speciesCacheMu.Unlock()
}

// probableSpecies filters and sorts species by their range-filter scores for the
// supplied settings snapshot. It is the service-owned port of the former
// BirdNET.getProbableSpecies: same universal/legacy split, same single-lock hold
// across the prediction triple, same synthetic-override tagging.
//
// The lock (rfs.mu) covers only the prediction triple: loading the backend, the
// nil/location checks, the UniversalSpeciesPredictor assertion and
// PredictSpeciesScores. It is released before the exclude/override/pass-unmapped
// scoring, exactly where BirdNET.getProbableSpecies released bn.mu, so scoring
// never blocks a reload.
//
// Returns (scores, geomodel vocabulary, filterActive, state, err). geomodel is
// non-nil only on the universal path; filterActive is false when the scores are the
// synthetic all-zero fallback (no backend, or no location), so a caller never
// reports a synthetic zero as "very rare" (#3935). state is the immutable range-filter
// snapshot the scores were computed against (never nil); a caller that also needs the
// covered labels, participants or generation must read them from this state rather than
// a fresh loadState(), so scores and those fields cannot straddle a concurrent reload.
//
// It builds the exclude matcher from settings on every call (one OpenFauna dataset
// pass when the exclude list is not empty). A caller that already holds a matcher
// built from the same settings uses probableSpeciesExcluding instead.
func (rfs *rangeFilterService) probableSpecies(date time.Time, week float32, settings *conf.Settings) (probableSpecies []SpeciesScore, geomodel *LabelVocabulary, filterActive bool, state *rangeFilterState, err error) {
	// The matcher reverse-resolves localized common-name exclude entries through
	// OpenFauna a single time so the per-score matches() in the scoring below (and
	// zeroScoresForAllLabels) stay off the dataset scan.
	excluder := newExcludeMatcher(settings.Realtime.Species.Exclude, settings.BirdNET.Locale)
	return rfs.probableSpeciesExcluding(date, week, settings, excluder)
}

// probableSpeciesExcluding is probableSpecies with the exclude matcher supplied by
// the caller. excluder must have been built from settings (newExcludeMatcher with
// settings.Realtime.Species.Exclude and settings.BirdNET.Locale), so the scores and
// the matcher that filters them describe one settings snapshot; the scoring and the
// return values are otherwise exactly those documented on probableSpecies.
func (rfs *rangeFilterService) probableSpeciesExcluding(date time.Time, week float32, settings *conf.Settings, excluder excludeMatcher) (probableSpecies []SpeciesScore, geomodel *LabelVocabulary, filterActive bool, state *rangeFilterState, err error) {
	return rfs.probableSpeciesAtThreshold(date, week, settings, excluder, true)
}

// probableSpeciesAtThreshold is the body of probableSpeciesExcluding. applyThreshold
// selects the inclusion threshold: true applies BirdNET.RangeFilter.Threshold (the
// inclusion list), false scores every geomodel species (threshold 0). The occurrence
// index uses false so a species' rarity band never depends on the inclusion
// threshold: a user-included species scored below it keeps its genuine geomodel score.
func (rfs *rangeFilterService) probableSpeciesAtThreshold(date time.Time, week float32, settings *conf.Settings, excluder excludeMatcher, applyThreshold bool) (probableSpecies []SpeciesScore, geomodel *LabelVocabulary, filterActive bool, state *rangeFilterState, err error) {
	rfs.Debug("Applying range filter")

	// coveredLabels is the classifier label space the loaded backend maps onto: v2.4's
	// labels on a v2.4 install (byte-identical to the former settings.BirdNET.Labels),
	// the loaded-participant union otherwise. The fail-open paths score over it so an
	// install running Perch v2, BirdNET v3.0 or BirdNET+ v3.0 without BirdNET v2.4 loaded
	// fails open over its own species instead of the empty v2.4 label set (which would
	// drop every detection). st is this pre-predict snapshot; the post-predict paths
	// return predict's own snapshot (res.state) so a caller's participant backfill stays
	// on the same generation as the geomodel.
	st := rfs.loadState()
	covered := st.coveredLabels

	// Skip filtering if location is not configured. This reads only the settings
	// snapshot, so it needs no lock and is checked before acquiring rfs.mu. A nil
	// backend and an unconfigured location both return identical synthetic zero
	// scores, so the order between the two checks is not observable beyond which
	// debug line is logged when both hold.
	if !settings.BirdNET.LocationConfigured {
		rfs.Debug("Location not configured, not using location based prediction filter")
		return failOpenScores(covered, excluder, settings, rfs.debug), nil, false, st, nil
	}

	threshold := settings.BirdNET.RangeFilter.Threshold
	if threshold < 0 || threshold > 1 {
		GetLogger().Warn("Invalid LocationFilterThreshold value, using default",
			logger.Float64("invalid_value", float64(threshold)),
			logger.Float64("default_value", 0.01))
		threshold = 0.01
	}
	if !applyThreshold {
		threshold = occurrenceScoreFloor
	}

	if week == 0 {
		week = getWeekForFilter(date)
	}

	// Run the shared universal-path prediction under a SINGLE lock hold (see predict).
	// syncUnmappedScore is false on the read path: it must not mutate the published
	// backend's batch-inference unmappedScore.
	res, predErr := rfs.predict(settings, week, threshold, false)
	switch res.kind {
	case predictNotLoaded:
		rfs.Debug("Range filter model not loaded, returning zero scores for all covered labels (fail open)")
		return failOpenScores(covered, excluder, settings, rfs.debug), nil, false, res.state, nil

	case predictLegacy:
		// Legacy path: map geomodel scores to the classifier's label set. predictFilter
		// re-acquires rfs.mu and re-checks nil itself, so a reload racing between
		// predict's unlock and that re-lock still returns a "range filter was closed
		// during prediction" error for the legacy TFLite backend. That residual race is
		// accepted: this path is not the default (the universal geomodel path is).
		filters, ferr := rfs.predictFilter(date, week, settings, threshold)
		if ferr != nil {
			return nil, nil, false, res.state, errors.New(ferr).
				Category(errors.CategoryValidation).
				Context("date", date.Format(time.DateOnly)).
				Context("week", week).
				Context("model", settings.BirdNET.RangeFilter.Model).
				Build()
		}

		var speciesScores []SpeciesScore
		for _, filter := range filters {
			if !excluder.matches(filter.Label) {
				speciesScores = append(speciesScores, SpeciesScore{Score: float64(filter.Score), Label: filter.Label})
			} else {
				rfs.Debug("Excluding species from range filter: %s", filter.Label)
			}
		}

		// Apply user overrides through the shared resolver so the legacy path
		// canonicalizes localized common names identically to the universal path. The
		// legacy path has no geomodel label set, so resolution falls to the classifier
		// labels and the reverse lookup.
		addUserOverrideSpeciesScores(rfs.debug, &speciesScores, settings, nil)

		sort.Sort(ByScore(speciesScores))
		return speciesScores, nil, true, res.state, nil

	case predictUniversal:
		if predErr != nil {
			return nil, nil, false, res.state, errors.New(predErr).
				Category(errors.CategoryValidation).
				Context("date", date.Format(time.DateOnly)).
				Context("week", week).
				Context("model", settings.BirdNET.RangeFilter.Model).
				Build()
		}

		// Shared scoring tail (exclude, user overrides, pass-unmapped backfill over
		// coveredLabels); the read path then sorts by score. The synthetic-override
		// tagging is applied here so the species endpoint and occurrence index see the
		// same rows as before.
		speciesScores, _ := scoreProbableSpecies(rfs.debug, excluder, res.scores, res.allGeoLabels, res.cachedMapping, res.coveredLabels, settings)
		sort.Sort(ByScore(speciesScores))
		return speciesScores, res.geomodel, true, res.state, nil
	}

	// Unreachable: predict returns only the three kinds handled above. The switch has no
	// default on purpose, so the exhaustive linter flags a new predictKind that lacks a
	// case here (failing golangci-lint in CI, not the Go compiler) rather than letting it
	// silently fall into the universal scoring path. Fail safe to "no filter" if it is
	// ever reached anyway.
	return failOpenScores(covered, excluder, settings, rfs.debug), nil, false, res.state, nil
}

// occurrenceScoreFloor is the threshold used when scoring for the occurrence index:
// zero admits every geomodel species, whatever the inclusion threshold.
const occurrenceScoreFloor float32 = 0

// occurrenceScores scores targetDate for the occurrence index. Unlike probableSpecies
// it ignores the inclusion threshold, so a species the user includes despite a
// below-threshold geomodel score still carries that genuine score.
func (rfs *rangeFilterService) occurrenceScores(targetDate time.Time, settings *conf.Settings) (scores []SpeciesScore, filterActive bool, state *rangeFilterState, err error) {
	excluder := newExcludeMatcher(settings.Realtime.Species.Exclude, settings.BirdNET.Locale)
	scores, _, filterActive, state, err = rfs.probableSpeciesAtThreshold(targetDate, 0.0, settings, excluder, false)
	return scores, filterActive, state, err
}

// predictKind classifies the outcome of the shared locked prediction so each caller
// reproduces its own fallback: probableSpecies returns zero scores for
// predictNotLoaded, runs the legacy predictFilter path for predictLegacy, and scores
// the geomodel rows for predictUniversal; BuildRangeFilter treats anything but
// predictUniversal as its probableSpeciesExcluding fallback.
type predictKind int

const (
	// predictNotLoaded: no backend is loaded, or the location is unconfigured. It is the
	// zero value on purpose, so an unset predictResult{} degrades to this safe fallback
	// rather than to the scoring path. The location check is folded in here so
	// predictLegacy strictly means "a legacy backend with a configured location", the
	// only state that should run predictFilter.
	predictNotLoaded predictKind = iota
	// predictLegacy: a non-universal backend is loaded; the caller runs predictFilter.
	predictLegacy
	// predictUniversal: a universal (geomodel) backend produced the raw scores.
	predictUniversal
)

// predictResult carries the output of the shared locked prediction. kind selects the
// path each caller then takes; scores, allGeoLabels and cachedMapping are populated
// only for predictUniversal, and geomodel only when that prediction also succeeded.
type predictResult struct {
	kind          predictKind
	scores        []SpeciesScore
	allGeoLabels  []string
	cachedMapping []int
	// coveredLabels is the classifier label space the cachedMapping was built against
	// (the backend's mrf.classifierLabels: v2.4's labels when v2.4 is loaded, else the
	// participant union). scoreProbableSpecies indexes the PassUnmapped backfill over
	// this slice rather than settings.BirdNET.Labels, which is stale for a non-v2.4
	// install.
	coveredLabels []string
	geomodel      *LabelVocabulary
	// state is the immutable range-filter snapshot predict read under rfs.mu. The whole
	// inclusion-list calculation must use this ONE snapshot: uncoveredParticipantSpecies
	// reads its participants and anchoredOnV24, and the fail-open branch its coveredLabels,
	// so a concurrent reload cannot swap the generation between predict and the participant
	// backfill and publish a list that mixes two states. Never nil (loadState never returns
	// nil).
	state *rangeFilterState
}

// predict runs the universal-geomodel prediction triple under a SINGLE rfs.mu hold
// (load the backend, classify it, read GeomodelLabels, capture the classifier->geomodel
// mapping, run PredictSpeciesScores) and returns with the lock released. It is the one
// locked path shared by the probableSpecies read path and the BuildRangeFilter
// rebuild; holding rfs.mu across PredictSpeciesScores is mandatory because the backend is not
// goroutine-safe and reload Close()s it under the same lock (#3935/#4298).
//
// week and threshold are resolved by the caller (each clamps threshold its own way and
// derives week from its date). syncUnmappedScore mirrors mappedRangeFilter.unmappedScore
// with the current PassUnmappedSpecies setting under the lock so the legacy Predict path
// (batch inference) sees the right value without a full reload; only BuildRangeFilter
// does this (as it did under bn.mu), so the read path passes false and never mutates the
// published backend. The returned geomodel vocabulary and cachedMapping are read from the
// backend captured under the lock but dereferenced after release, which is safe because
// those fields are immutable for the backend's lifetime and Close() frees only the inner
// session (mappedView relies on the same invariant).
func (rfs *rangeFilterService) predict(settings *conf.Settings, week, threshold float32, syncUnmappedScore bool) (predictResult, error) {
	rfs.mu.Lock()
	st := rfs.loadState()
	rf := st.backend
	if rf == nil || !settings.BirdNET.LocationConfigured {
		rfs.mu.Unlock()
		return predictResult{kind: predictNotLoaded, state: st}, nil
	}
	up, isUniversal := rf.(UniversalSpeciesPredictor)
	if !isUniversal {
		rfs.mu.Unlock()
		return predictResult{kind: predictLegacy, state: st}, nil
	}

	allGeoLabels := up.GeomodelLabels()
	// Sync unmappedScore with PassUnmappedSpecies and capture the pre-computed mapping
	// plus the classifier label space it was built against, so the caller can build the
	// unmapped set after the lock is released and index it over the right slice.
	var cachedMapping []int
	var coveredLabels []string
	if mrf, mok := rf.(*mappedRangeFilter); mok {
		if syncUnmappedScore {
			var score float32
			if settings.BirdNET.RangeFilter.PassUnmappedSpecies {
				score = 1.0
			}
			mrf.unmappedScore = score
		}
		cachedMapping = mrf.classifierToGeo
		coveredLabels = mrf.classifierLabels
	}
	scores, err := up.PredictSpeciesScores(
		float32(settings.BirdNET.Latitude),
		float32(settings.BirdNET.Longitude),
		week,
		threshold,
	)
	rfs.mu.Unlock()

	res := predictResult{
		kind:          predictUniversal,
		scores:        scores,
		allGeoLabels:  allGeoLabels,
		cachedMapping: cachedMapping,
		coveredLabels: coveredLabels,
		state:         st,
	}
	// Wrap the geomodel vocabulary so the species endpoint answers coverage from a
	// precomputed canonical-key memo instead of an openfauna.CanonicalName scan per
	// label. Gate on a non-nil label slice so the vocabulary is nil exactly when the
	// raw labels were nil, preserving the "isUniversal := geomodel != nil" check at
	// every caller. Skipped on error, matching the pre-dedup read path. Only
	// *mappedRangeFilter implements UniversalSpeciesPredictor today, so this is the cheap
	// mrf.vocab field read; the NewLabelVocabulary fallback is defensive. If a non-mapped
	// universal backend is ever added, the BuildRangeFilter path (which discards geomodel)
	// should gate this so it does not pay for a full vocab build it never reads.
	if err == nil && allGeoLabels != nil {
		if mrf, mok := rf.(*mappedRangeFilter); mok {
			res.geomodel = mrf.vocab
		} else {
			res.geomodel = NewLabelVocabulary(allGeoLabels)
		}
	}
	return res, err
}

// predictFilter applies the legacy (non-universal) range-filter backend to predict
// species by location and date. Ported from BirdNET.predictFilter: it re-acquires
// rfs.mu and re-checks the backend (the caller released the lock before calling), so
// a reload racing in between returns a clean error instead of using a freed backend.
func (rfs *rangeFilterService) predictFilter(date time.Time, week float32, settings *conf.Settings, threshold float32) ([]Filter, error) {
	start := time.Now()

	if week == 0 {
		week = getWeekForFilter(date)
	}

	// Lock across the native call: the TFLite interpreter is not goroutine-safe.
	// Re-check nil under lock in case a reload raced between the caller's nil check
	// and this point.
	rfs.mu.Lock()
	st := rfs.loadState()
	backend := st.backend
	if backend == nil {
		rfs.mu.Unlock()
		return nil, fmt.Errorf("range filter was closed during prediction")
	}
	scores, err := backend.Predict(
		float32(settings.BirdNET.Latitude),
		float32(settings.BirdNET.Longitude),
		week,
	)
	rfs.mu.Unlock()

	if err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryModelInit).
			Context("model_type", "range_filter").
			Context("latitude", settings.BirdNET.Latitude).
			Context("longitude", settings.BirdNET.Longitude).
			Context("week", week).
			Timing("range-filter-invoke", time.Since(start)).
			Build()
	}

	// Label the MData scores from the backend's covered-label space, not settings.BirdNET.Labels
	// directly: the two match byte-for-byte on a normal v2.4 install (coveredLabels prefers the
	// published label set), but on the post-construction retry path the published set is empty,
	// so reading it here would drop every species (fail closed). coveredLabels falls back to the
	// loaded v2.4 instance's labels, which are in the same order as the MData scores.
	covered := st.coveredLabels
	var results []Filter
	for i, score := range scores {
		if score >= threshold && i < len(covered) {
			results = append(results, Filter{Score: score, Label: covered[i]})
		}
	}

	sort.Slice(results, func(i, j int) bool {
		return results[i].Score > results[j].Score
	})

	return results, nil
}

// cachedSpeciesIndex returns the occurrence index for targetDate, served from the
// per-day cache when a current-generation entry exists and computed (and cached)
// otherwise.
//
// The returned map is the cached instance itself, NOT a copy: an index is built before
// it is published and is never written again (only the outer speciesCache map is
// mutated, under speciesCacheMu), so reading it after the lock is released is safe, and
// an entry evicted meanwhile stays alive and valid for whoever holds it. Callers must
// treat it as read-only. This matters because the index spans the whole geomodel
// vocabulary (scored at occurrenceScoreFloor), so copying it per detection — which is
// what the occurrence path did — dominated the cost of reading a single species.
//
// active reports whether the scores are a genuine prediction; it is false for the
// synthetic fail-open fallback, which is never cached or served (those scores are all
// zero and would read as genuine "extremely rare" occurrences).
// The caller supplies the settings snapshot so the cache key and the scored
// prediction use one consistent generation.
func (rfs *rangeFilterService) cachedSpeciesIndex(targetDate time.Time, settings *conf.Settings) (scores map[string]float64, active bool, err error) {
	// Composite cache key: date + rounded lat/lon + model.
	day := targetDate.Format(time.DateOnly)
	cacheKey := fmt.Sprintf("%s|%.4f,%.4f|%s",
		day,
		settings.BirdNET.Latitude,
		settings.BirdNET.Longitude,
		settings.BirdNET.RangeFilter.Model,
	)

	// FAST PATH: read under RLock and return the cached index itself. Serve an entry only
	// while its generation matches the currently-published backend generation. reload
	// swaps the backend into a new *rangeFilterState (bumping generation) under rfs.mu,
	// then clears the cache OUTSIDE rfs.mu; cache readers take speciesCacheMu, not
	// rfs.mu, so widening the backend lock cannot exclude them. Tagging entries with
	// their generation and rejecting a mismatch closes the window between the swap and
	// the clear: an entry computed against the superseded backend carries the old
	// generation and is skipped the instant the swap publishes. Reading
	// the generation via loadState (an atomic load) gives the needed happens-before: a
	// reader that observes the new state also observes the new generation.
	curGen := rfs.loadState().generation
	rfs.speciesCacheMu.RLock()
	if entry, ok := rfs.speciesCache[cacheKey]; ok && entry.key == cacheKey && entry.generation == curGen {
		cached := entry.scores
		rfs.speciesCacheMu.RUnlock()
		return cached, true, nil
	}
	rfs.speciesCacheMu.RUnlock()

	// MISS PATH: use the same settings snapshot as the cache key. probableSpecies scores
	// against its own locked snapshot; take genBefore FROM that snapshot rather than a
	// separate pre-call loadState, so the write-path genBefore == genNow check reflects the
	// exact generation the scores were computed against and cannot spuriously reject a valid
	// cache write when a reload lands between a pre-call sample and the prediction.
	speciesScores, filterActive, rfState, err := rfs.occurrenceScores(targetDate, settings)
	if err != nil {
		return nil, false, err
	}
	// Never cache or serve the synthetic fail-open scores (a backend unloaded, or a
	// reload published no backend, after the caller's checks): they are all zero and
	// would read as genuine "extremely rare" occurrences. Reporting them as not active
	// makes the caller treat the score as not valid instead.
	if !filterActive {
		return nil, false, nil
	}
	genBefore := rfState.generation
	scores = buildOccurrenceIndex(speciesScores)

	// WRITE PATH: double-check, evict old entries, publish new results.
	rfs.speciesCacheMu.Lock()
	genNow := rfs.loadState().generation
	if entry, ok := rfs.speciesCache[cacheKey]; ok && entry.key == cacheKey && entry.generation == genNow {
		cached := entry.scores
		rfs.speciesCacheMu.Unlock()
		return cached, true, nil
	}
	// Cache only when no reload swapped the backend across the prediction. generation is
	// monotonic and written only under rfs.mu, so genBefore == genNow proves
	// probableSpecies scored against exactly the genNow backend and the entry is safe to
	// tag with genNow. If a reload intervened, the fresh scores may reflect a superseded
	// backend, so hand them to this caller without caching (they are never served again).
	if genBefore == genNow {
		// Keep cache bounded: evict one arbitrary entry when limit is reached. Each key
		// encodes date+lat+lon+model, so a small limit is sufficient.
		const maxSpeciesCacheEntries = 8
		if len(rfs.speciesCache) >= maxSpeciesCacheEntries {
			for k := range rfs.speciesCache {
				delete(rfs.speciesCache, k)
				break
			}
		}
		rfs.speciesCache[cacheKey] = &speciesCacheEntry{
			key:        cacheKey,
			scores:     scores,
			generation: genNow,
		}
	}
	rfs.speciesCacheMu.Unlock()
	return scores, true, nil
}

// getCachedSpeciesScores returns a copy of the occurrence index for targetDate, which
// the caller may keep or modify. No production path uses it: the occurrence lookup
// reads cachedSpeciesIndex directly and avoids copying an index that spans the whole
// vocabulary. It is kept for the tests that assert the cache's hit, eviction and
// generation-guard behavior through a value they own, and it keeps the original
// contract of an empty map, never nil, for the synthetic fail-open fallback.
func (rfs *rangeFilterService) getCachedSpeciesScores(targetDate time.Time, settings *conf.Settings) (map[string]float64, error) {
	cached, active, err := rfs.cachedSpeciesIndex(targetDate, settings)
	if err != nil {
		return nil, err
	}
	if !active {
		return map[string]float64{}, nil
	}
	out := make(map[string]float64, len(cached))
	maps.Copy(out, cached)
	return out, nil
}

// occurrenceAtTime returns the occurrence probability for a species at a specific
// time, ported from BirdNET.GetSpeciesOccurrenceAtTime. The caller supplies the
// settings snapshot (the orchestrator's current settings).
//
// valid reports whether occurrence is a genuine range-filter prediction for this
// species. It is false, with occurrence 0, when no backend is loaded, no location is
// configured, the prediction failed or was the synthetic fail-open fallback, or the
// species has no geomodel score (including PassUnmappedSpecies backfill), so a caller
// never mistakes a fallback zero for an "extremely rare" score (the same distinction
// GetRarityContext's FilterActive makes, #3935).
func (rfs *rangeFilterService) occurrenceAtTime(species string, detectionTime time.Time, settings *conf.Settings) (occurrence float64, valid bool) {
	// Fast-path: no backend loaded, occurrence is 0. Lock-free read.
	if rfs.loadState().backend == nil {
		return 0.0, false
	}

	// If location not configured, the range filter is not active.
	if !settings.BirdNET.LocationConfigured {
		return 0.0, false
	}

	// cachedSpeciesIndex serves the index for the day, computing it when the cache
	// cannot. It never returns (or caches) the synthetic fail-open scores, so active
	// means this is a genuine prediction. Anchor to the local calendar day, matching
	// its cache key, which uses the local DateOnly of detectionTime.
	scores, active, err := rfs.cachedSpeciesIndex(wallclock.Noon(detectionTime), settings)
	if err != nil {
		rfs.Debug("Error getting probable species for occurrence: %v", err)
		return 0.0, false
	}
	// A backend unloaded between the fast-path check and the prediction yields the
	// synthetic fail-open scores; those are not genuine predictions.
	if !active {
		return 0.0, false
	}

	// The index is scored at occurrenceScoreFloor over the whole geomodel vocabulary,
	// so a species absent from it has no geomodel score at all. Recomputing the
	// prediction would build the very same index and miss again, so answer from this
	// one: a cache hit and a cache miss cannot disagree for the same species.
	if occurrence, found := lookupOccurrence(scores, species); found {
		return indexedOccurrence(occurrence)
	}

	return 0.0, false
}

// indexedOccurrence converts an occurrence-index value to the (occurrence, valid)
// pair occurrenceAtTime returns. unscoredOccurrence and NaN are not genuine scores, so
// they report 0 and not valid; anything else is clamped to [0, 1] and valid.
func indexedOccurrence(indexed float64) (occurrence float64, valid bool) {
	if indexed == unscoredOccurrence || math.IsNaN(indexed) {
		return 0.0, false
	}
	return clampOccurrence(indexed), true
}

// ----- backend builders (moved from birdnet.go / model_onnx.go, converted from
// mutate-in-place methods to build-and-return functions so reload can build the new
// backend fully unlocked and swap it in atomically) -----

// buildMetaModel selects and builds the range-filter backend for the resolved
// settings, returning the backend and whether it is the embedded TFLite fallback.
// It is the build-and-return port of BirdNET.initializeMetaModel, with routing and
// auto-selection in the numbered rules below; it returns the backend instead of
// assigning bn.rangeFilter, and closes any partial backend on failure so it never
// leaks.
func buildMetaModel(settings *conf.Settings, view rangeFilterView, debug debugFunc) (backend inference.RangeFilter, kind rangeFilterBackendKind, fellBack bool, err error) {
	log := GetLogger()
	rf := settings.BirdNET.RangeFilter
	covered := view.coveredLabels(settings)
	hasV24 := view.v24Labels != nil

	log.Info("Initializing range filter",
		logger.String("model", rf.Model),
		logger.String("model_path", rf.ModelPath),
		logger.String("labels_path", rf.LabelsPath),
		logger.Int("participants", len(view.participants)),
		logger.Bool("v24_loaded", hasV24),
		logger.String("models_dir", view.modelsDir))

	// Rule 1: auto-select the shared v3 geomodel when any loaded participant fits it
	// (view.wantsGeomodel) and the stock files are present, on a config that yields to
	// it: no path, a stock MData path, or a legacy pin (rangeFilterYieldsToGeomodel).
	// Keyed on the participant set instead of a single classifier's compat, so a
	// set with Perch v2, BirdNET v3.0 or BirdNET+ v3.0 auto-selects the geomodel while a
	// v2.4-only set (wantsGeomodel=false) stays on MData exactly as before.
	if view.wantsGeomodel && rangeFilterYieldsToGeomodel(&rf) &&
		geomodelFilesPresent(view.modelsDir) {
		localSettings := conf.CloneSettings(settings)
		applyAutoSelectedGeomodelPaths(localSettings, view.modelsDir)
		settings = localSettings
		rf = settings.BirdNET.RangeFilter
		log.Info("Auto-selected v3.0 geomodel for the loaded participant set",
			logger.String("models_dir", view.modelsDir))
	}

	// Rule 2: on arm64, prefer the ONNX MData range filter as the auto-select default.
	// Gated on v2.4 being loaded (view.v24Labels != nil): MData maps only the v2.4
	// label set, so this is identical to the former cv.id == v2.4 test. Passing the
	// v2.4 registry ID reuses the existing helper's compat check unchanged.
	if hasV24 {
		if path, ok := shouldSelectDefaultONNXRangeFilter(rf.Model, rf.ModelPath, RegistryIDBirdNETV24, runtime.GOARCH, findModelPathInStandardPaths); ok {
			localSettings := conf.CloneSettings(settings)
			localSettings.BirdNET.RangeFilter.ModelPath = path
			settings = localSettings
			rf = settings.BirdNET.RangeFilter
			log.Info("Selected ONNX range filter (arm64 default)",
				logger.String("model_path", path))
		}
	}

	switch resolveRangeFilterBackend(&rf) {
	case rangeFilterBackendMappedGeomodel:
		// Rule 3: the mapped geomodel remaps onto coveredLabels for any participant set,
		// regardless of whether v2.4 is loaded.
		b, onnxErr := buildONNXMetaModel(settings, covered)
		if onnxErr != nil {
			// Rule 5: fall back to the embedded v2.4 MData filter only when v2.4 is loaded
			// and a TFLite backend exists. Otherwise there is nothing to fall back to, so
			// report no backend (fail open over coveredLabels) rather than dropping every
			// detection; a genuine build failure still surfaces via the fallback's error.
			if hasV24 && tfliteBackendAvailable {
				fb, fbErr := fallbackToEmbeddedRangeFilter(settings, onnxErr, debug)
				if fbErr != nil {
					return nil, rfKindNone, false, fbErr
				}
				return fb, rfKindMDataV2, true, nil
			}
			// A CONFIGURED geomodel that fails to load is a genuine build failure, not a
			// "no backend for this config" state: return the error so reload keeps the
			// previously-working backend (its documented rollback contract) and the
			// settings-save API surfaces the failure, instead of silently swapping in a
			// nil backend. The "no geomodel configured at all" case never reaches this
			// switch arm (it resolves to the default MData path below).
			return nil, rfKindNone, false, onnxErr
		}
		return b, rfKindGeomodelV3, false, nil

	case rangeFilterBackendONNXStrict:
		// Rule 4: strict ONNX MData's output dimension must match the v2.4 label count,
		// so it requires v2.4. Without v2.4 there is no valid backend: report none (fail
		// open), not an error.
		if !hasV24 {
			log.Info("Strict ONNX MData range filter requires BirdNET v2.4, which is not loaded; range filtering off (install the BirdNET geomodel v3.0 for non-v2.4 classifiers)")
			return nil, rfKindNone, false, nil
		}
		b, onnxErr := buildONNXMetaModel(settings, covered)
		if onnxErr != nil {
			if tfliteBackendAvailable {
				fb, fbErr := fallbackToEmbeddedRangeFilter(settings, onnxErr, debug)
				if fbErr != nil {
					return nil, rfKindNone, false, fbErr
				}
				return fb, rfKindMDataV2, true, nil
			}
			return nil, rfKindNone, false, onnxErr
		}
		return b, rfKindMDataV2, false, nil

	default:
		// Rule 4: embedded/legacy TFLite MData maps only the v2.4 label set, so it
		// requires v2.4. Without v2.4 report no backend (fail open), not an error.
		if !hasV24 {
			log.Info("MData range filter requires BirdNET v2.4, which is not loaded; range filtering off (install the BirdNET geomodel v3.0 for non-v2.4 classifiers)")
			return nil, rfKindNone, false, nil
		}
		b, tfErr := buildTFLiteMetaModel(settings, debug)
		if tfErr != nil {
			return nil, rfKindNone, false, tfErr
		}
		if rf.Model == conf.RangeFilterModelLegacy {
			return b, rfKindMDataV1, false, nil
		}
		return b, rfKindMDataV2, false, nil
	}
}

// fallbackToEmbeddedRangeFilter recovers from an ONNX geomodel load failure by building
// the embedded BirdNET v2.4 MData (TFLite) range filter. The per-classifier gate was
// hoisted to the caller (buildMetaModel only calls this when v2.4 is loaded and a TFLite
// backend is available), so this no longer re-checks the classifier or propagates the
// original error itself.
func fallbackToEmbeddedRangeFilter(settings *conf.Settings, cause error, debug debugFunc) (inference.RangeFilter, error) {
	// The caller gates this on BirdNET v2.4 being loaded and a TFLite backend being
	// available (view.v24Labels != nil && tfliteBackendAvailable), so the embedded v2.4
	// MData filter is a valid fallback here; there is no longer a per-classifier gate.
	GetLogger().Warn("Range filter (ONNX geomodel) failed to load; falling back to the embedded BirdNET v2.4 MData range filter",
		logger.Error(cause))

	// getMetaModelData honors a non-empty rangefilter.modelpath first and would
	// re-read the failing geomodel file, so force the embedded MData model via empty
	// paths.
	fallbackSettings := conf.CloneSettings(settings)
	fallbackSettings.BirdNET.RangeFilter.Model = ""
	fallbackSettings.BirdNET.RangeFilter.ModelPath = ""
	fallbackSettings.BirdNET.RangeFilter.LabelsPath = ""

	b, tfErr := buildTFLiteMetaModel(fallbackSettings, debug)
	if tfErr != nil {
		// Join the original ONNX geomodel failure so reload and settings-save callers can
		// still inspect why the geomodel load failed, not just why the embedded fallback
		// did. cause is logged above but must also survive on the returned error.
		return nil, errors.New(errors.Join(cause, tfErr)).
			Component("birdnet").
			Category(errors.CategoryModelInit).
			Context("operation", "range_filter_embedded_fallback").
			Build()
	}

	return b, nil
}

// hasNativeRangeFilter reports whether the classifier can fall back to the embedded
// MData range filter (BirdNET v2.4 family only). Build-and-return port keyed on the
// registry ID rather than a *BirdNET receiver.
//
// Kept keyed on the v2.4 family verbatim through Phase 3. Phase 4 (per-classifier
// range-filter views) owns the decision to ungate the MData fallback for other
// classifiers; do not change the gate before then.
func hasNativeRangeFilter(classifierID string) bool {
	// ONNX-only builds (notflite) have no embedded TFLite range filter to fall back to.
	return tfliteBackendAvailable && rangeFilterCompatFor(classifierID) == rangeFilterCompatMDataV24
}

// getMetaModelData returns the range-filter model bytes for the settings. Free
// function port of BirdNET.getMetaModelData (it never touched bn state beyond Debug).
func getMetaModelData(settings *conf.Settings, debug debugFunc) ([]byte, error) {
	rf := settings.BirdNET.RangeFilter

	// External model path.
	if rf.ModelPath != "" {
		modelPath := rf.ModelPath
		modelPath = os.ExpandEnv(modelPath)
		modelPath, err := conf.ExpandTildePath(modelPath)
		if err != nil {
			return nil, errors.New(err).
				Category(errors.CategoryFileIO).
				Context("path", rf.ModelPath).
				Build()
		}

		data, err := os.ReadFile(modelPath) //nolint:gosec // G304: modelPath is from application settings
		if err != nil {
			return nil, errors.New(err).
				Category(errors.CategoryFileIO).
				Context("path", modelPath).
				Context("range_filter_model", rf.Model).
				Build()
		}

		GetLogger().Info("Loaded range filter model", logger.String("path", modelPath))
		return data, nil
	}

	// No model path specified, try standard paths first (for noembed builds).
	if !hasEmbeddedModels {
		modelFileName := DefaultRangeFilterV2ModelName
		if rf.Model == "legacy" {
			modelFileName = DefaultRangeFilterV1ModelName
			GetLogger().Warn("Looking for legacy range filter model")
		}

		data, path, err := tryLoadModelFromStandardPaths(modelFileName, "range filter")
		if err != nil {
			return nil, errors.Wrap(err).
				Context("range_filter_model", rf.Model).
				Build()
		}
		GetLogger().Info("Loaded range filter model from standard path", logger.String("path", path))
		if debug != nil {
			debug("Loaded range filter model from standard path: %s", path)
		}
		return data, nil
	}

	// Fall back to embedded models.
	var data []byte
	if rf.Model == "legacy" {
		GetLogger().Warn("Using legacy range filter model")
		data = metaModelDataV1
	} else {
		data = metaModelDataV2
	}

	if data == nil {
		return nil, errors.Newf("range filter model not available: embedded model is nil").
			Category(errors.CategoryModelLoad).
			Context("embedded_models", hasEmbeddedModels).
			Context("range_filter_model", rf.Model).
			Build()
	}

	return data, nil
}

// buildTFLiteMetaModel builds a TFLite range-filter backend. Build-and-return port
// of BirdNET.initializeTFLiteMetaModel.
func buildTFLiteMetaModel(settings *conf.Settings, debug debugFunc) (inference.RangeFilter, error) {
	start := time.Now()
	log := GetLogger()

	metaModelData, err := getMetaModelData(settings, debug)
	if err != nil {
		return nil, err
	}

	rangeFilter, err := tflite.NewTFLiteRangeFilter(metaModelData, func(msg string) {
		log.Error("TFLite meta model error", logger.String("message", msg))
	})
	if err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryModelInit).
			Context("model_type", "range_filter").
			Context("range_filter_model", settings.BirdNET.RangeFilter.Model).
			Timing("meta-model-init", time.Since(start)).
			Build()
	}

	log.Info("TFLite range filter initialized",
		logger.Int("species", rangeFilter.NumSpecies()),
		logger.String("duration", time.Since(start).String()))

	return rangeFilter, nil
}

// buildONNXMetaModel builds an ONNX range-filter backend. A geomodel-shaped config
// (model=="v3" or an ONNX model path paired with a companion labels file) delegates
// to buildMappedGeoModel; an ONNX model path without a companion labels file uses the
// strict path, where the model output dimension must match the classifier label
// count. Build-and-return port of BirdNET.initializeONNXMetaModel.
func buildONNXMetaModel(settings *conf.Settings, coveredLabels []string) (inference.RangeFilter, error) {
	start := time.Now()
	rf := settings.BirdNET.RangeFilter
	mapped := resolveRangeFilterBackend(&rf) == rangeFilterBackendMappedGeomodel

	modelName := "ONNX range filter"
	modelCtx := "range_filter"
	switch {
	case rf.Model == conf.RangeFilterModelV3:
		modelName = "v3 geomodel"
		modelCtx = "v3_geomodel"
	case mapped:
		modelName = "geomodel range filter"
		modelCtx = "geomodel"
	}
	if err := checkORTOrFail(settings.BirdNET.ONNXRuntimePath, modelName, modelCtx, ""); err != nil {
		return nil, err
	}

	if mapped {
		return buildMappedGeoModel(settings, coveredLabels)
	}

	// Strict path: no companion labels file, so the classifier labels (coveredLabels,
	// the v2.4 label set on this path since strict MData requires v2.4) must match the
	// model output dimension one-to-one.
	if err := inference.InitONNXRuntime(settings.BirdNET.ONNXRuntimePath); err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryModelInit).
			Context("onnx_runtime_path", settings.BirdNET.ONNXRuntimePath).
			Timing("onnx-init", time.Since(start)).
			Build()
	}

	rangeFilter, err := inference.NewONNXRangeFilter(
		rf.ModelPath,
		inference.ONNXRangeFilterOptions{
			Labels: coveredLabels,
		},
	)
	if err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryModelInit).
			Context("model_type", "range_filter").
			Context("range_filter_model", rf.ModelPath).
			Timing("onnx-meta-model-init", time.Since(start)).
			Build()
	}

	return rangeFilter, nil
}

// buildMappedGeoModel loads the geomodel ONNX with its own labels and wraps the raw
// ONNX range filter in a mappedRangeFilter that remaps geomodel scores onto the
// classifier's label order by scientific name. Build-and-return port of
// BirdNET.initializeMappedGeoModel; classifier labels come from the settings snapshot.
func buildMappedGeoModel(settings *conf.Settings, coveredLabels []string) (inference.RangeFilter, error) {
	start := time.Now()
	log := GetLogger()
	rfSettings := settings.BirdNET.RangeFilter

	log.Info("Geomodel range filter: starting initialization",
		logger.String("model", rfSettings.Model),
		logger.String("model_path", rfSettings.ModelPath),
		logger.String("labels_path", rfSettings.LabelsPath),
		logger.Int("classifier_labels", len(coveredLabels)))

	if rfSettings.ModelPath == "" {
		return nil, errors.Newf("geomodel range filter requires rangefilter.modelpath to be set").
			Category(errors.CategoryModelInit).
			Context("model_type", "geomodel").
			Build()
	}
	if rfSettings.LabelsPath == "" {
		return nil, errors.Newf("geomodel range filter requires rangefilter.labelspath to be set").
			Category(errors.CategoryModelInit).
			Context("model_type", "geomodel").
			Build()
	}

	// Expand environment variables and ~ prefix in paths (consistent with getMetaModelData)
	modelPath := os.ExpandEnv(rfSettings.ModelPath)
	modelPath, err := conf.ExpandTildePath(modelPath)
	if err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryFileIO).
			Context("path", rfSettings.ModelPath).
			Build()
	}

	labelsPath := os.ExpandEnv(rfSettings.LabelsPath)
	labelsPath, err = conf.ExpandTildePath(labelsPath)
	if err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryFileIO).
			Context("path", rfSettings.LabelsPath).
			Build()
	}

	// Ensure ONNX Runtime is initialized (ORT availability checked by buildONNXMetaModel)
	log.Debug("Geomodel range filter: initializing ONNX Runtime")
	if err := inference.InitONNXRuntime(settings.BirdNET.ONNXRuntimePath); err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryModelInit).
			Context("onnx_runtime_path", settings.BirdNET.ONNXRuntimePath).
			Timing("onnx-init", time.Since(start)).
			Build()
	}

	// Load geomodel labels from file
	log.Debug("Geomodel range filter: loading labels", logger.String("path", labelsPath))
	geoLabels, err := onnx.LoadLabels(labelsPath)
	if err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryModelInit).
			Context("model_type", "geomodel").
			Context("labels_path", labelsPath).
			Build()
	}

	if len(geoLabels) == 0 {
		return nil, errors.Newf("geomodel labels file is empty: %s", labelsPath).
			Category(errors.CategoryModelInit).
			Context("model_type", "geomodel").
			Build()
	}

	log.Debug("Geomodel range filter: loaded labels",
		logger.Int("count", len(geoLabels)),
		logger.String("first", geoLabels[0]))

	// Create ONNX range filter using the geomodel's own labels
	log.Debug("Geomodel range filter: creating ONNX range filter", logger.String("model_path", modelPath))
	innerFilter, err := inference.NewONNXRangeFilter(
		modelPath,
		inference.ONNXRangeFilterOptions{
			Labels: geoLabels,
		},
	)
	if err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryModelInit).
			Context("model_type", "geomodel").
			Context("range_filter_model", modelPath).
			Timing("onnx-geomodel-init", time.Since(start)).
			Build()
	}

	// Map onto coveredLabels: BirdNET v2.4's labels when v2.4 is loaded (byte-identical
	// to the pre-decouple mapping), otherwise the union of the loaded participants'
	// labels, so the geomodel also remaps onto the classifier set of an install running
	// Perch v2, BirdNET v3.0 or BirdNET+ v3.0 without BirdNET v2.4 loaded.
	classifierLabels := coveredLabels
	var unmappedScore float32
	if rfSettings.PassUnmappedSpecies {
		unmappedScore = 1.0
	}
	mapped := newMappedRangeFilter(innerFilter, classifierLabels, geoLabels, unmappedScore)

	if mapped.mappedCount == 0 && len(classifierLabels) > 0 {
		log.Warn("Geomodel range filter: no species matched classifier labels, range filter will filter out all detections (check labels file)",
			logger.Int("classifier_species", len(classifierLabels)),
			logger.String("labels_path", labelsPath))
	}
	log.Info("Geomodel range filter initialized with species mapping",
		logger.Int("geomodel_species", len(geoLabels)),
		logger.Int("classifier_species", len(classifierLabels)),
		logger.Int("mapped_species", mapped.mappedCount),
		logger.Int("unmapped_species", len(classifierLabels)-mapped.mappedCount),
		logger.String("duration", time.Since(start).String()))

	return mapped, nil
}
