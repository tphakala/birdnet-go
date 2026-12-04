package classifier

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/conf/conftest"
	"github.com/tphakala/birdnet-go/internal/openfauna"
	"github.com/tphakala/birdnet-go/internal/speciesindex"
)

// Iteration counts for the concurrent species-index tests.
const (
	// loadUnloadCycles is the number of LoadModel/UnloadModel pairs a writer runs in
	// the concurrent load/unload tests.
	loadUnloadCycles = 50
	// concurrentPublishIterations is how often
	// TestSpeciesIndex_ConcurrentTriggersPublishNewest repeats its sequence. Each
	// iteration orders the load after the resolver rebuild has sampled the model set;
	// a repeat starts from a model that was really unloaded and gives a missing lock
	// one more chance to show. Each iteration pays one RebuildNameResolver, which
	// decompresses the embedded OpenFauna dataset, so keep it low.
	concurrentPublishIterations = 2
)

// labelReadSignal is a model instance that sends on reads each time its labels are
// read. AllLabels takes its snapshot of the loaded models (orderedEntryRefs) before
// it reads the labels of any instance in it, so a signal means the AllLabels call
// behind it has already sampled the model set.
type labelReadSignal struct {
	*mockModelInstance
	reads chan struct{}
}

// Labels signals on reads without blocking (a signal already pending is enough),
// then returns the labels of the wrapped mock.
func (m *labelReadSignal) Labels() []string {
	select {
	case m.reads <- struct{}{}:
	default:
	}
	return m.mockModelInstance.Labels()
}

// newSpeciesIndexTestOrchestrator builds an Orchestrator wired with the
// orchestrator-owned species-name index and its OpenFauna resolver, seeded from
// the given mock models, without any real model files. It performs the initial
// rebuild so SpeciesSnapshot() reflects the mocks' labels immediately.
func newSpeciesIndexTestOrchestrator(t *testing.T, mocks ...*mockModelInstance) *Orchestrator {
	t.Helper()
	models := make(map[string]*modelEntry, len(mocks))
	for _, m := range mocks {
		models[m.id] = &modelEntry{instance: m}
	}
	of := openfauna.NewResolver()
	o := &Orchestrator{
		models:    models,
		modelRSS:  make(map[string]int64),
		openfauna: of,
		names:     speciesindex.New(of),
	}
	s := &conf.Settings{}
	s.BirdNET.Locale = "en"
	o.updateSettings(s)
	o.rebuildSpeciesIndex()
	return o
}

func TestSpeciesSnapshot_NeverNil(t *testing.T) {
	t.Parallel()

	var nilOrch *Orchestrator
	assert.NotNil(t, nilOrch.SpeciesSnapshot(), "nil receiver returns Empty()")
	assert.Nil(t, nilOrch.SpeciesIndex(), "nil receiver has no service")

	bare := &Orchestrator{}
	assert.NotNil(t, bare.SpeciesSnapshot(), "bare struct returns Empty()")
	assert.Nil(t, bare.SpeciesIndex(), "bare struct has no service")

	o := newSpeciesIndexTestOrchestrator(t, &mockModelInstance{id: "M", labels: []string{"Turdus merula_Common Blackbird"}})
	require.NotNil(t, o.SpeciesIndex(), "constructed orchestrator owns a service")
	assert.NotNil(t, o.SpeciesSnapshot())
}

func TestSpeciesIndex_RebuiltOnLoadModel(t *testing.T) {
	// Mutates package-global ModelRegistry/modelLoaders, so not parallel.
	const testID = "SpeciesIndex_LoadTrigger"
	o := newSpeciesIndexTestOrchestrator(t, &mockModelInstance{id: RegistryIDBirdNETV24, labels: []string{"Cyanistes caeruleus_Eurasian Blue Tit"}})

	// Precondition: the loaded model's species is not yet indexed.
	_, present := o.SpeciesSnapshot().LabelBySci["Turdus merula"]
	require.False(t, present, "species must be absent before the model is loaded")

	ModelRegistry[testID] = ModelInfo{ID: testID}
	t.Cleanup(func() { delete(ModelRegistry, testID) })
	modelLoaders[testID] = func(orc *Orchestrator, _ int) error {
		orc.models[testID] = &modelEntry{instance: &mockModelInstance{id: testID, labels: []string{"Turdus merula_Common Blackbird"}}}
		return nil
	}
	t.Cleanup(func() { delete(modelLoaders, testID) })

	require.NoError(t, o.LoadModel(testID))

	snap := o.SpeciesSnapshot()
	assert.Equal(t, "Turdus merula_Common Blackbird", snap.LabelBySci["Turdus merula"], "loaded model's species must be indexed after LoadModel")
	assert.Equal(t, o.AllLabels(), snap.Labels, "snapshot Labels must equal the label union")
}

func TestSpeciesIndex_RebuiltOnUnloadModel(t *testing.T) {
	// Mutates package-global ModelRegistry, so not parallel.
	const secondary = "SpeciesIndex_UnloadTrigger"
	ModelRegistry[secondary] = ModelInfo{ID: secondary}
	t.Cleanup(func() { delete(ModelRegistry, secondary) })

	o := newSpeciesIndexTestOrchestrator(t,
		&mockModelInstance{id: RegistryIDBirdNETV24, labels: []string{"Cyanistes caeruleus_Eurasian Blue Tit"}},
		&mockModelInstance{id: secondary, labels: []string{"Turdus merula_Common Blackbird"}},
	)

	require.Equal(t, "Turdus merula_Common Blackbird", o.SpeciesSnapshot().LabelBySci["Turdus merula"], "secondary species indexed before unload")

	require.NoError(t, o.UnloadModel(secondary))

	snap := o.SpeciesSnapshot()
	_, present := snap.LabelBySci["Turdus merula"]
	assert.False(t, present, "unloaded model's species must be gone from the index")
	assert.Equal(t, "Cyanistes caeruleus_Eurasian Blue Tit", snap.LabelBySci["Cyanistes caeruleus"], "surviving model's species stays indexed")
	assert.Equal(t, o.AllLabels(), snap.Labels, "snapshot Labels must equal the reduced label union")
}

func TestSpeciesIndex_RebuiltOnReloadSecondaryModels(t *testing.T) {
	// Mutates package-global builder map and settings, so not parallel.
	setGlobalBackend(t, "openvino", "gpu", "/opt/ov")

	of := openfauna.NewResolver()
	o := &Orchestrator{
		models:    map[string]*modelEntry{RegistryIDBirdNETV24: {instance: &mockModelInstance{id: RegistryIDBirdNETV24}}},
		modelRSS:  make(map[string]int64),
		openfauna: of,
		names:     speciesindex.New(of),
	}
	// Loaded on a different backend so the per-entry gate fires and the swap runs.
	o.models[testSecondaryID] = &modelEntry{instance: &reloadFakeModel{id: testSecondaryID}, backend: secondaryBackendKey{backend: "onnx"}}
	registerTestSecondaryBuilder(t, testSecondaryID, func(_ *Orchestrator, _ *conf.Settings, _ int) (ModelInstance, error) {
		return &reloadFakeModel{id: testSecondaryID}, nil
	})
	o.rebuildSpeciesIndex()

	before := o.SpeciesSnapshot()
	require.NoError(t, o.ReloadSecondaryModels())
	after := o.SpeciesSnapshot()
	assert.NotSame(t, before, after, "a secondary swap must republish the species-name index")
}

// TestSpeciesIndex_RebuiltOnPrimaryReload verifies the two v2.4 reload paths
// (ReloadModel and ReloadForVariantSwap) republish the species index. Both go through
// reloadEntry, which requires a real *BirdNET anchor, so this is skipped when the model
// is unavailable in the test environment. Without the rebuild trigger, a locale or model
// change via reload_birdnet would leave the datastore and facade serving a stale
// species-name snapshot.
func TestSpeciesIndex_RebuiltOnPrimaryReload(t *testing.T) {
	settings := conftest.GetTestSettings()
	enableBirdNETV24(settings) // models.enabled is authoritative (Phase 4); name v2.4 so it loads
	o, err := NewOrchestrator(settings)
	if err != nil {
		t.Skipf("Skipping: model not available in test environment: %v", err)
	}
	requireV24Loaded(t, o) // skip when the embedded model is compiled out (noembed)
	t.Cleanup(func() { o.Delete() })

	// Sequential subtests share o; each reload must publish a fresh snapshot pointer.
	// Deleting the rebuildSpeciesIndex call from either caller makes the matching
	// subtest fail (Same pointer).
	t.Run("ReloadModel", func(t *testing.T) {
		before := o.SpeciesSnapshot()
		require.NoError(t, o.ReloadModel())
		assert.NotSame(t, before, o.SpeciesSnapshot(), "ReloadModel must republish the species index")
	})
	t.Run("ReloadForVariantSwap", func(t *testing.T) {
		before := o.SpeciesSnapshot()
		require.NoError(t, o.ReloadForVariantSwap(RegistryIDBirdNETV24))
		assert.NotSame(t, before, o.SpeciesSnapshot(), "ReloadForVariantSwap must republish the species index")
	})
}

// TestSpeciesIndex_EqualsLegacySeed pins that the orchestrator's published snapshot
// equals a fresh snapshot built from AllLabels() with the same resolver and locale:
// Build is deterministic over those inputs, and the orchestrator feeds it the label
// union (not a primary-only seed) with o's own resolver and locale. It is not a full
// reconstruction of the pre-Phase-2a inclusion-list seed; the I1 equivalence of the
// wider working set is argued in the plan and covered by the resolver/union tests.
func TestSpeciesIndex_EqualsLegacySeed(t *testing.T) {
	t.Parallel()

	o := newSpeciesIndexTestOrchestrator(t,
		&mockModelInstance{id: RegistryIDBirdNETV24, labels: []string{"Turdus merula_Common Blackbird"}},
		&mockModelInstance{id: "Perch_like", labels: []string{"Cyanistes caeruleus_Eurasian Blue Tit", "Spilopelia senegalensis_Laughing Dove"}},
	)

	locale := o.CurrentSettings().BirdNET.Locale
	legacy := speciesindex.New(o.openfauna)
	legacy.Rebuild(o.AllLabels(), locale)

	want := legacy.Snapshot()
	got := o.SpeciesSnapshot()
	assert.Equal(t, want.Labels, got.Labels)
	assert.Equal(t, want.SciToCommon, got.SciToCommon)
	assert.Equal(t, want.SciToCommonFolded, got.SciToCommonFolded)
	assert.Equal(t, want.CommonToSci, got.CommonToSci)
	assert.Equal(t, want.CanonicalByLabel, got.CanonicalByLabel)
	assert.Equal(t, want.LabelsByCanonical, got.LabelsByCanonical)
	assert.Equal(t, want.LabelBySci, got.LabelBySci)
	assert.Equal(t, want.Locale, got.Locale)
}

// TestRebuildNameResolver_InclusionListIsIncluded verifies RebuildNameResolver
// republishes the shared species index and pre-indexes the working set in BOTH name
// services: the OpenFauna resolver AND the index snapshot. The working set is the
// union of AllLabels and the inclusion list, so an inclusion-list species absent
// from every model and a loaded model's own species must both be present in the two,
// and the two never desynchronize.
func TestRebuildNameResolver_InclusionListIsIncluded(t *testing.T) {
	t.Parallel()

	o := newSpeciesIndexTestOrchestrator(t, &mockModelInstance{id: "M", labels: []string{"Cyanistes caeruleus_Eurasian Blue Tit"}})
	before := o.SpeciesSnapshot()
	require.NoError(t, o.RebuildNameResolver([]string{"Turdus merula_Common Blackbird"}))
	assert.NotSame(t, before, o.SpeciesSnapshot(), "RebuildNameResolver must republish the species-name index")

	_, ok := o.openfauna.ResolveLocal("Turdus merula")
	assert.True(t, ok, "an inclusion-list species must be pre-indexed in the resolver even when no model carries it")
	_, ok2 := o.openfauna.ResolveLocal("Cyanistes caeruleus")
	assert.True(t, ok2, "the model's own species stays pre-indexed alongside the inclusion list")

	// The inclusion-list species must also be in the shared index snapshot, not only
	// the resolver, so the two never desynchronize (gate/PR review finding).
	snap := o.SpeciesSnapshot()
	assert.Equal(t, "Turdus merula_Common Blackbird", snap.LabelBySci["Turdus merula"],
		"an inclusion-list species must also be present in the shared index, not only the resolver")
	assert.Equal(t, "Cyanistes caeruleus_Eurasian Blue Tit", snap.LabelBySci["Cyanistes caeruleus"],
		"the model's own species stays in the index alongside the inclusion list")
}

// TestSpeciesIndex_LocaleChangeReflectsResolver verifies the load-bearing ordering
// in RebuildNameResolver: the OpenFauna resolver switches locale first, then the
// snapshot is republished from it, so the published localized names follow the new
// locale. It runs unconditionally (not gated behind -short) because it is the only
// guard on that ordering; it uses the vendored OpenFauna dataset, which is embedded
// and always available (no network).
func TestSpeciesIndex_LocaleChangeReflectsResolver(t *testing.T) {
	t.Parallel()

	of := openfauna.NewResolver()
	o := &Orchestrator{
		models:    map[string]*modelEntry{"M": {instance: &mockModelInstance{id: "M", labels: []string{"Turdus merula_Common Blackbird"}}}},
		modelRSS:  make(map[string]int64),
		openfauna: of,
		names:     speciesindex.New(of),
	}
	en := &conf.Settings{}
	en.BirdNET.Locale = "en"
	o.updateSettings(en)
	require.NoError(t, o.RebuildNameResolver(nil))
	enName := o.SpeciesSnapshot().SciToCommon["Turdus merula"]
	require.NotEmpty(t, enName, "English common name must resolve")

	fi := &conf.Settings{}
	fi.BirdNET.Locale = "fi"
	o.updateSettings(fi)
	require.NoError(t, o.RebuildNameResolver(nil))
	fiName := o.SpeciesSnapshot().SciToCommon["Turdus merula"]
	require.NotEmpty(t, fiName, "Finnish common name must resolve")

	// Do not hard-code the exact string (the dataset is refreshed on main);
	// assert only that the localized name changed with the locale.
	assert.NotEqual(t, enName, fiName, "snapshot common name must follow the resolver's locale")
}

// TestSpeciesIndex_ConcurrentReadersDuringLoadUnload runs readers against the
// snapshot while a single writer loops LoadModel/UnloadModel. Run with -race.
func TestSpeciesIndex_ConcurrentReadersDuringLoadUnload(t *testing.T) {
	const testID = "SpeciesIndex_ConcurrentLoadUnload"
	ModelRegistry[testID] = ModelInfo{ID: testID}
	t.Cleanup(func() { delete(ModelRegistry, testID) })
	modelLoaders[testID] = func(orc *Orchestrator, _ int) error {
		orc.models[testID] = &modelEntry{instance: &mockModelInstance{id: testID, labels: []string{"Turdus merula_Common Blackbird"}}}
		return nil
	}
	t.Cleanup(func() { delete(modelLoaders, testID) })

	o := newSpeciesIndexTestOrchestrator(t, &mockModelInstance{id: RegistryIDBirdNETV24, labels: []string{"Cyanistes caeruleus_Eurasian Blue Tit"}})

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					snap := o.SpeciesSnapshot()
					_ = snap.LabelBySci["Turdus merula"]
					_ = snap.SciToCommon["Cyanistes caeruleus"]
					for range snap.Labels {
					}
				}
			}
		})
	}

	for range loadUnloadCycles {
		require.NoError(t, o.LoadModel(testID))
		require.NoError(t, o.UnloadModel(testID))
	}
	close(stop)
	wg.Wait()

	// The permanent model's species is always present regardless of the final race.
	assert.Equal(t, "Cyanistes caeruleus_Eurasian Blue Tit", o.SpeciesSnapshot().LabelBySci["Cyanistes caeruleus"])
}

// TestSpeciesIndex_ConcurrentTriggersPublishNewest pins the rebuildMu convergence
// guarantee: after concurrent rebuild triggers quiesce, the published snapshot
// reflects the LIVE topology (its Labels equal AllLabels), never a stale union that
// sampled the model set before a concurrent load but published after it.
// RebuildNameResolver and rebuildSpeciesIndex both sample AllLabels and publish
// under o.rebuildMu; without that lock in either one, the sample is no longer atomic
// with the publication, so a slow trigger overwrites a newer snapshot with an older
// union.
//
// The test orders the two triggers instead of leaving that to the scheduler. Each
// iteration starts a resolver rebuild and waits until the permanent model's labels
// are read, which happens only after AllLabels took its snapshot of the loaded
// models, so the rebuild has sampled the set without the test model. Only then does
// the test goroutine call LoadModel. With the lock, the load's index rebuild waits
// for the resolver rebuild to publish and then publishes a union that holds the test
// model. Without it, the load publishes at once and the resolver rebuild publishes
// its older union last, because that rebuild still has to rebuild the OpenFauna
// working set before it publishes. Without the lock, an iteration fails only when
// the load publishes before that OpenFauna rebuild finishes; the test does not
// enforce that ordering. Correct code passes whatever the scheduling.
func TestSpeciesIndex_ConcurrentTriggersPublishNewest(t *testing.T) {
	const testID = "SpeciesIndex_ConcurrentPublish"
	ModelRegistry[testID] = ModelInfo{ID: testID}
	t.Cleanup(func() { delete(ModelRegistry, testID) })
	modelLoaders[testID] = func(orc *Orchestrator, _ int) error {
		orc.models[testID] = &modelEntry{instance: &mockModelInstance{id: testID, labels: []string{"Turdus merula_Common Blackbird"}}}
		return nil
	}
	t.Cleanup(func() { delete(modelLoaders, testID) })

	permanent := &labelReadSignal{
		mockModelInstance: &mockModelInstance{id: RegistryIDBirdNETV24, labels: []string{"Cyanistes caeruleus_Eurasian Blue Tit"}},
		reads:             make(chan struct{}, 1),
	}
	o := newSpeciesIndexTestOrchestrator(t, permanent.mockModelInstance)
	// Swapped in before any goroutine starts, so nothing reads the entry concurrently.
	o.models[RegistryIDBirdNETV24].instance = permanent

	for i := range concurrentPublishIterations {
		// Start each iteration from the model unloaded (ignore "not loaded" on the
		// first pass), so the load below changes the model set. Discard the signal
		// left by earlier label reads (the unload's index rebuild, and the previous
		// iteration's load and assertions).
		_ = o.UnloadModel(testID)
		select {
		case <-permanent.reads:
		default:
		}

		var rebuildErr error
		rebuilt := make(chan struct{})
		go func() {
			defer close(rebuilt)
			rebuildErr = o.RebuildNameResolver(nil)
		}()

		// Wait until the rebuild has sampled the model set, which does not hold the
		// test model yet. The rebuild reads the labels before it can return, so
		// "returned without a signal" only happens if the read no longer exists.
		select {
		case <-permanent.reads:
		case <-rebuilt:
			// Both channels can be ready if this goroutine was descheduled for the
			// whole rebuild; a pending signal then means the read did happen.
			select {
			case <-permanent.reads:
			default:
				require.Fail(t, "the resolver rebuild returned without reading the model labels")
			}
		}

		// With rebuildMu, this returns only after the resolver rebuild has published,
		// because the load's index rebuild waits for the same lock.
		loadErr := o.LoadModel(testID)
		<-rebuilt // also orders the write of rebuildErr before the read below
		require.NoError(t, loadErr)
		require.NoError(t, rebuildErr)

		// The model is loaded and never unloaded within the iteration, so the live
		// union contains its species; the last published snapshot must match the
		// live union exactly (rebuildMu convergence), not a stale pre-load union.
		snap := o.SpeciesSnapshot()
		assert.Equal(t, o.AllLabels(), snap.Labels,
			"published snapshot must equal the live label union after concurrent triggers (iteration %d)", i)
		assert.Equal(t, "Turdus merula_Common Blackbird", snap.LabelBySci["Turdus merula"],
			"the loaded model's species must be present after the race (iteration %d)", i)
	}
}
