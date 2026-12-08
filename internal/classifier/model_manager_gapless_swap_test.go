package classifier

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/conf/conftest"
	"github.com/tphakala/birdnet-go/internal/errors"
)

// gaplessSecondaryID is a synthetic OV-capable registry id for the gapless
// variant-swap tests. Distinct from testSecondaryID so registration never collides
// with the ReloadSecondaryModels tests.
const gaplessSecondaryID = "TestGaplessSecondary_OV"

// seedLoadedSecondary wires a fake OV-capable secondary as LOADED in a test
// orchestrator and returns the orchestrator, the model manager, the two-variant
// catalog entry (keyed to gaplessSecondaryID), the models dir, and the download
// server URL. The old instance is the one currently serving; the caller registers
// the builder that produces the new instance. mm has no settings (config sync off),
// so the swap exercises the reload path without touching global config.
func seedLoadedSecondary(t *testing.T, old *reloadFakeModel) (o *Orchestrator, mm *ModelManager, entry CatalogEntry, modelsDir, srvURL string) {
	t.Helper()
	// Publish test settings so o.currentSettings() (which prefers the global snapshot,
	// used for the thread-budget lookup) has one; restore on cleanup.
	conftest.SetTestSettings(conftest.GetTestSettings())
	t.Cleanup(func() { conftest.SetTestSettings(nil) })

	entry, modelsDir, srvURL = twoVariantServerEntry(t)
	entry.RegistryID = gaplessSecondaryID

	o = newTestOrchestrator(t, &mockModelInstance{id: RegistryIDBirdNETV24})
	o.models[gaplessSecondaryID] = &modelEntry{instance: old}
	o.SetModelsDir(modelsDir)

	mm = NewModelManager(modelsDir, o, nil)
	mm.mu.Lock()
	mm.downloading[entry.ID] = &DownloadState{CatalogID: entry.ID, Status: StatusDownloading}
	mm.mu.Unlock()
	return o, mm, entry, modelsDir, srvURL
}

// TestReplaceVariant_LoadedSecondaryGaplessSwap verifies that swapping a LOADED
// secondary's variant builds the new instance and swaps it in through reloadEntry
// WITHOUT ever unloading the old one (gapless): the old instance keeps serving during
// the build, the new one is swapped in and the old closed, the record advances, the new
// file is on disk, and the superseded old file is removed. A fatal unloadFn proves the
// unload-then-load window is gone.
func TestReplaceVariant_LoadedSecondaryGaplessSwap(t *testing.T) {
	// Not parallel: registers a global builder and mutates global settings.
	old := &reloadFakeModel{id: gaplessSecondaryID}
	o, mm, entry, modelsDir, srvURL := seedLoadedSecondary(t, old)
	mm.unloadFn = func(string) error {
		t.Error("a gapless secondary variant swap must not unload the model")
		return nil
	}

	var built atomic.Int32
	newInst := &reloadFakeModel{id: gaplessSecondaryID}
	registerTestSecondaryBuilder(t, gaplessSecondaryID, func(_ *Orchestrator, _ *conf.Settings, _ int) (ModelInstance, error) {
		built.Add(1)
		return newInst, nil
	})

	// The old fp32 file on disk must be removed as superseded after the switch.
	fp32Path := filepath.Join(modelsDir, entry.ID, "model.onnx")
	require.NoError(t, os.MkdirAll(filepath.Dir(fp32Path), 0o755))
	require.NoError(t, os.WriteFile(fp32Path, []byte("fp32-model"), 0o644))

	old0 := &InstalledModel{CatalogID: entry.ID, VariantID: "fp32", ModelPath: fp32Path}
	require.NoError(t, mm.replaceVariant(t.Context(), &entry, old0, "int8-arm", srvURL, nil))

	assert.Equal(t, int32(1), built.Load(), "the new variant must be built once")
	assert.Same(t, ModelInstance(newInst), o.models[gaplessSecondaryID].instance, "the new instance must be swapped in")
	assert.Equal(t, int32(1), old.closes.Load(), "the old instance must be closed once, after the swap")
	assert.Equal(t, int32(0), newInst.closes.Load(), "the new instance must not be closed")
	assert.Equal(t, "int8-arm", installedByID(t, mm, entry.ID).VariantID, "the switch must record the new variant")
	assert.FileExists(t, filepath.Join(modelsDir, entry.ID, "model_int8.onnx"), "the new variant's file must be on disk")
	_, statErr := os.Stat(fp32Path)
	assert.True(t, os.IsNotExist(statErr), "the superseded old file must be removed after the switch")
	assert.Nil(t, mm.GetDownloadState(entry.ID), "no download state may linger after a completed switch")
}

// TestReplaceVariant_LoadedSecondaryRollbackOnBuildFailure verifies the gapless
// rollback: when the new variant fails to build, reloadEntry never swaps, so the old
// instance is still serving. rollbackVariant (reload=false) restores the record, removes the new
// file, and reports failure, and the old instance is neither swapped nor closed.
func TestReplaceVariant_LoadedSecondaryRollbackOnBuildFailure(t *testing.T) {
	// Not parallel: registers a global builder and mutates global settings.
	old := &reloadFakeModel{id: gaplessSecondaryID}
	o, mm, entry, modelsDir, srvURL := seedLoadedSecondary(t, old)

	buildErr := errors.Newf("synthetic build failure").Build()
	registerTestSecondaryBuilder(t, gaplessSecondaryID, func(_ *Orchestrator, _ *conf.Settings, _ int) (ModelInstance, error) {
		return nil, buildErr
	})

	old0 := &InstalledModel{CatalogID: entry.ID, VariantID: "fp32"}
	err := mm.replaceVariant(t.Context(), &entry, old0, "int8-arm", srvURL, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load", "the rollback must report the swap failure")
	// The build failure is the activating cause; pin the renamed context key on the gapless
	// path too, so a revert of reload_error->activation_error here cannot stay green.
	var enhancedErr *errors.EnhancedError
	require.ErrorAs(t, err, &enhancedErr)
	assert.Contains(t, enhancedErr.GetContext(), "activation_error", "the gapless build failure records its cause under activation_error")
	assert.NotContains(t, enhancedErr.GetContext(), "restore_error", "a gapless build failure never attempts a restore reload")
	require.ErrorIs(t, err, buildErr, "the build failure must stay inspectable via errors.Is")

	assert.Same(t, ModelInstance(old), o.models[gaplessSecondaryID].instance, "a build failure must leave the old instance serving")
	assert.Equal(t, int32(0), old.closes.Load(), "the old instance must not be closed on a build failure")
	assert.Equal(t, "fp32", installedByID(t, mm, entry.ID).VariantID, "rollback must restore the old variant record")
	_, statErr := os.Stat(filepath.Join(modelsDir, entry.ID, "model_int8.onnx"))
	assert.True(t, os.IsNotExist(statErr), "rollback must remove the failed new variant's file")

	// The old instance is still able to serve inference.
	res, perr := o.models[gaplessSecondaryID].instance.Predict(t.Context(), nil)
	require.NoError(t, perr)
	assert.NotEmpty(t, res, "the previous instance must keep serving after a failed swap")
}

// TestReplaceVariant_NotLoadedRollbackReloadsPreviousVariant covers the not-loaded swap
// path (reload=true) of the folded rollbackVariant: when the target family is installed but
// NOT currently loaded, replaceVariant loads the new variant fresh; if that load fails, the
// rollback restores the old record, reloads the previous variant, removes the failed new
// file, and reports "failed to load". This is the reload=true branch that the loaded gapless
// rollback test (reload=false) does not exercise.
func TestReplaceVariant_NotLoadedRollbackReloadsPreviousVariant(t *testing.T) {
	// Not parallel: mutates package-global ModelRegistry/modelLoaders and global settings.
	settings := conftest.GetTestSettings()
	conftest.SetTestSettings(settings)
	t.Cleanup(func() { conftest.SetTestSettings(nil) })

	entry, modelsDir, srvURL := twoVariantServerEntry(t)
	const notLoadedID = "TestNotLoadedRollback_OV"
	entry.RegistryID = notLoadedID

	ModelRegistry[notLoadedID] = ModelInfo{ID: notLoadedID}
	t.Cleanup(func() {
		delete(ModelRegistry, notLoadedID)
		delete(modelLoaders, notLoadedID)
	})

	// The loader fails the FIRST time (the new variant's fresh load) and succeeds the SECOND
	// time (the rollback reloading the previous variant), mirroring a host where only the new
	// variant is unloadable.
	var loads atomic.Int32
	loadErr := errors.Newf("synthetic load failure").Build()
	modelLoaders[notLoadedID] = func(orc *Orchestrator, _ int) error {
		if loads.Add(1) == 1 {
			return loadErr
		}
		orc.models[notLoadedID] = &modelEntry{instance: &mockModelInstance{id: notLoadedID}}
		return nil
	}

	// v2.4 anchor loaded; the secondary is deliberately NOT in o.models, so replaceVariant
	// takes the not-loaded (fresh-load) branch and, on load failure, the reload=true rollback.
	o := newTestOrchestrator(t, &mockModelInstance{id: RegistryIDBirdNETV24})
	o.Settings = settings
	o.SetModelsDir(modelsDir)

	mm := NewModelManager(modelsDir, o, nil)
	mm.mu.Lock()
	mm.downloading[entry.ID] = &DownloadState{CatalogID: entry.ID, Status: StatusDownloading}
	mm.mu.Unlock()

	old0 := &InstalledModel{CatalogID: entry.ID, VariantID: "fp32", ModelPath: filepath.Join(modelsDir, entry.ID, "model.onnx")}
	err := mm.replaceVariant(t.Context(), &entry, old0, "int8-arm", srvURL, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load", "the not-loaded rollback must report the load failure")

	// The previous variant DID come back, so the error records the activating failure
	// (the new variant) but no restore failure.
	var restoredErr *errors.EnhancedError
	require.ErrorAs(t, err, &restoredErr)
	ctx := restoredErr.GetContext()
	assert.Contains(t, ctx, "activation_error", "the new-variant load failure must be recorded")
	assert.NotContains(t, ctx, "restore_error", "a successful restore must not record a restore failure")
	require.ErrorIs(t, err, loadErr, "the activation failure must stay inspectable via errors.Is")

	assert.Equal(t, int32(2), loads.Load(), "load is attempted for the new variant, then again to restore the old (reload=true)")
	assert.Equal(t, "fp32", installedByID(t, mm, entry.ID).VariantID, "rollback must restore the old variant record")
	require.True(t, o.IsModelLoaded(notLoadedID), "rollback must reload the previous variant")
	_, statErr := os.Stat(filepath.Join(modelsDir, entry.ID, "model_int8.onnx"))
	assert.True(t, os.IsNotExist(statErr), "rollback must remove the failed new variant's file")
}

// TestReplaceVariant_NotLoadedRollbackReportsFailedRestore covers the double-failure case: when
// the not-loaded swap path fails to load the new variant AND the rollback reload of the previous
// variant ALSO fails, rollbackVariant must not claim a successful restoration. The returned
// error signals the model is left unloaded until restart and carries a restore_error context,
// and the model is genuinely not loaded afterwards.
func TestReplaceVariant_NotLoadedRollbackReportsFailedRestore(t *testing.T) {
	// Not parallel: mutates package-global ModelRegistry/modelLoaders and global settings.
	settings := conftest.GetTestSettings()
	conftest.SetTestSettings(settings)
	t.Cleanup(func() { conftest.SetTestSettings(nil) })

	entry, modelsDir, srvURL := twoVariantServerEntry(t)
	const notLoadedID = "TestFailedRestore_OV"
	entry.RegistryID = notLoadedID

	ModelRegistry[notLoadedID] = ModelInfo{ID: notLoadedID}
	t.Cleanup(func() {
		delete(ModelRegistry, notLoadedID)
		delete(modelLoaders, notLoadedID)
	})

	// The loader fails on EVERY attempt: the new variant's fresh load AND the rollback
	// reload of the previous variant, mirroring a host where neither variant can load.
	// Distinct errors per attempt so the assertions below prove each context key carries
	// its own error, not that both keys happened to be populated from one error.
	var loads atomic.Int32
	activationErr := errors.Newf("synthetic activation failure").Build()
	restoreErr := errors.Newf("synthetic restore failure").Build()
	modelLoaders[notLoadedID] = func(_ *Orchestrator, _ int) error {
		if loads.Add(1) == 1 {
			return activationErr
		}
		return restoreErr
	}

	// v2.4 anchor loaded; the secondary is deliberately NOT in o.models, so replaceVariant
	// takes the not-loaded (fresh-load) branch and, on load failure, the reload=true rollback.
	o := newTestOrchestrator(t, &mockModelInstance{id: RegistryIDBirdNETV24})
	o.Settings = settings
	o.SetModelsDir(modelsDir)

	mm := NewModelManager(modelsDir, o, nil)
	mm.mu.Lock()
	mm.downloading[entry.ID] = &DownloadState{CatalogID: entry.ID, Status: StatusDownloading}
	mm.mu.Unlock()

	old0 := &InstalledModel{CatalogID: entry.ID, VariantID: "fp32", ModelPath: filepath.Join(modelsDir, entry.ID, "model.onnx")}
	err := mm.replaceVariant(t.Context(), &entry, old0, "int8-arm", srvURL, nil)
	require.Error(t, err)
	// Keeps the stable "failed to load" substring the SSE surface and tests match on, and
	// additionally signals the previous variant did not come back.
	assert.Contains(t, err.Error(), "failed to load")
	assert.Contains(t, err.Error(), "unloaded until restart",
		"a failed restore must not be reported as a successful restoration")

	var enhancedErr *errors.EnhancedError
	require.ErrorAs(t, err, &enhancedErr)
	ctx := enhancedErr.GetContext()
	assert.Contains(t, ctx, "restore_error", "the failed old-variant reload must be recorded")
	assert.Contains(t, ctx, "activation_error", "the new-variant load failure must be recorded")
	assert.Equal(t, activationErr.Error(), ctx["activation_error"], "activation_error must carry the new-variant load failure")
	assert.Equal(t, restoreErr.Error(), ctx["restore_error"], "restore_error must carry the old-variant reload failure")
	// Both underlying failures remain inspectable through the returned error chain.
	require.ErrorIs(t, err, activationErr, "the activation failure must stay inspectable via errors.Is")
	require.ErrorIs(t, err, restoreErr, "the restore failure must stay inspectable via errors.Is")

	assert.Equal(t, int32(2), loads.Load(), "new variant load, then the restore reload, both attempted")
	assert.False(t, o.IsModelLoaded(notLoadedID), "the model must be genuinely left unloaded")
	assert.Equal(t, "fp32", installedByID(t, mm, entry.ID).VariantID, "rollback must restore the old variant record")
	_, statErr := os.Stat(filepath.Join(modelsDir, entry.ID, "model_int8.onnx"))
	assert.True(t, os.IsNotExist(statErr), "rollback must remove the failed new variant's file")
}

// TestReplaceVariant_LoadedSecondaryConcurrentPredictNoGap pins gaplessness under
// -race: a concurrent PredictModel on the same model must never see ErrModelNotLoaded
// (or a closed instance) while a variant swap is in flight. The builder blocks until
// released, so predictions demonstrably run against the old instance during the build
// window; because reloadEntry only ever sets entry.instance to the new instance (never
// nil), no prediction observes a gap.
func TestReplaceVariant_LoadedSecondaryConcurrentPredictNoGap(t *testing.T) {
	// Not parallel: registers a global builder and mutates global settings.
	old := &reloadFakeModel{id: gaplessSecondaryID}
	o, mm, entry, _, srvURL := seedLoadedSecondary(t, old)

	building := make(chan struct{})
	release := make(chan struct{})
	var announceOnce sync.Once
	newInst := &reloadFakeModel{id: gaplessSecondaryID}
	registerTestSecondaryBuilder(t, gaplessSecondaryID, func(_ *Orchestrator, _ *conf.Settings, _ int) (ModelInstance, error) {
		announceOnce.Do(func() { close(building) })
		<-release
		return newInst, nil
	})

	var wg sync.WaitGroup
	stop := make(chan struct{})
	var predictErr atomic.Pointer[error]
	var served atomic.Int64 // successful predictions, the positive control
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := o.PredictModel(t.Context(), gaplessSecondaryID, [][]float32{{0}}); err != nil {
					predictErr.CompareAndSwap(nil, &err)
					return
				}
				served.Add(1)
			}
		})
	}

	swapDone := make(chan error, 1)
	old0 := &InstalledModel{CatalogID: entry.ID, VariantID: "fp32"}
	go func() {
		swapDone <- mm.replaceVariant(t.Context(), &entry, old0, "int8-arm", srvURL, nil)
	}()

	<-building // the new instance is mid-build; predictions must be hitting the old one
	// Positive control: prove at least one prediction is actually served against the old
	// instance WHILE the builder is blocked, so "no gap" is not vacuously satisfied by
	// predictions that never ran.
	require.Eventually(t, func() bool { return served.Load() > 0 }, 2*time.Second, time.Millisecond,
		"a prediction must be served against the old instance during the build window")
	close(release) // let the build finish and the swap commit
	require.NoError(t, <-swapDone)
	close(stop)
	wg.Wait()

	if p := predictErr.Load(); p != nil {
		t.Fatalf("a concurrent prediction saw an error during the gapless swap: %v", *p)
	}
	assert.Positive(t, served.Load(), "predictions must have been served across the swap")
	assert.Same(t, ModelInstance(newInst), o.models[gaplessSecondaryID].instance, "the new instance must be swapped in")
}

// TestReplaceVariant_LoadedModelWithInlineGeomodelReloadsRangeFilter drives a gapless swap
// of a loaded model, other than the BirdNET v2.4 anchor, whose target variant carries
// geomodel files inline and pins the post-swap geomodel wiring: the range-filter config is
// re-pointed at the entry's shared geomodel files, and the range filter is reloaded exactly
// once, after both the config write and the swap. The reload is observed through the
// manager's reloadRangeFilterFn seam. This is the
// path the other gapless tests do not exercise (twoVariantServerEntry carries no geomodel
// files); the dependency-provided geomodel is covered by
// TestReplaceVariant_LoadedSecondaryWithDependencyReloadsRangeFilter.
func TestReplaceVariant_LoadedModelWithInlineGeomodelReloadsRangeFilter(t *testing.T) {
	// Not parallel: registers a global builder, mutates global settings and the config path.
	geo, geoLabels := []byte("geo-model"), []byte("geo-labels")
	v1, v2 := []byte("model-one"), []byte("model-two")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m1.onnx":
			_, _ = w.Write(v1)
		case "/m2.onnx":
			_, _ = w.Write(v2)
		case "/geo.onnx":
			_, _ = w.Write(geo)
		case "/geo.txt":
			_, _ = w.Write(geoLabels)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	geoFiles := []CatalogFile{
		{RemotePath: "geo.onnx", LocalName: "geo.onnx", Role: RoleGeomodelModel, SHA256: sha256Hex(geo), SizeBytes: int64(len(geo))},
		{RemotePath: "geo.txt", LocalName: "geo.txt", Role: RoleGeomodelLabels, SHA256: sha256Hex(geoLabels), SizeBytes: int64(len(geoLabels))},
	}
	v1Files := append([]CatalogFile{{RemotePath: "m1.onnx", LocalName: "model.onnx", Role: RoleModel, SHA256: sha256Hex(v1), SizeBytes: int64(len(v1))}}, geoFiles...)
	v2Files := append([]CatalogFile{{RemotePath: "m2.onnx", LocalName: "model_v2.onnx", Role: RoleModel, SHA256: sha256Hex(v2), SizeBytes: int64(len(v2))}}, geoFiles...)
	entry := CatalogEntry{
		ID: "test-geomodel-secondary", Version: "1.0", HuggingFaceRepo: "t/g",
		RegistryID: gaplessSecondaryID, GeomodelVersion: "v3",
		Variants: []CatalogVariant{{ID: "v1", Default: true, Files: v1Files}, {ID: "v2", Files: v2Files}},
		Files:    v1Files,
	}
	require.True(t, HasGeomodelFiles(&entry), "entry must carry geomodel files for this test")

	modelsDir := t.TempDir()
	// Capture and restore the ORIGINAL global snapshot (not this test's own object) so the
	// test's settings never leak into later tests, matching the primary-swap tests.
	origSettings := conf.GetSettings()
	t.Cleanup(func() { conf.StoreSettings(origSettings) })
	isolateTestConfig(t)
	settings := conftest.GetTestSettings()
	conf.StoreSettings(settings)

	old := &reloadFakeModel{id: gaplessSecondaryID}
	o := newTestOrchestrator(t, &mockModelInstance{id: RegistryIDBirdNETV24})
	o.models[gaplessSecondaryID] = &modelEntry{instance: old}
	o.SetModelsDir(modelsDir)

	newInst := &reloadFakeModel{id: gaplessSecondaryID}
	registerTestSecondaryBuilder(t, gaplessSecondaryID, func(_ *Orchestrator, _ *conf.Settings, _ int) (ModelInstance, error) {
		return newInst, nil
	})

	mm := NewModelManager(modelsDir, o, settings) // real settings: config is persisted
	// Capture what the reload would see: the persisted range-filter config and the
	// serving instance, so a reload moved ahead of the config write or the swap fails.
	var atReload []conf.RangeFilterSettings
	var servingAtReload []ModelInstance
	mm.reloadRangeFilterFn = func() error {
		atReload = append(atReload, *conf.GetSettings().RangeFilterConfig())
		servingAtReload = append(servingAtReload, o.models[gaplessSecondaryID].instance)
		return nil
	}
	mm.mu.Lock()
	mm.downloading[entry.ID] = &DownloadState{CatalogID: entry.ID, Status: StatusDownloading}
	mm.mu.Unlock()

	old0 := &InstalledModel{CatalogID: entry.ID, VariantID: "v1", ModelPath: filepath.Join(modelsDir, entry.ID, "model.onnx")}
	require.NoError(t, mm.replaceVariant(t.Context(), &entry, old0, "v2", srv.URL, nil))

	assert.Same(t, ModelInstance(newInst), o.models[gaplessSecondaryID].instance, "the new instance must be swapped in gaplessly")
	require.Len(t, atReload, 1, "a swap that supplies a geomodel must reload the range filter exactly once")
	assert.Same(t, ModelInstance(newInst), servingAtReload[0], "the range filter must reload after the new instance is swapped in")
	// applyConfigForInstall re-pointed the range-filter config to this entry's shared
	// geomodel files before the reload, and the config stays that way afterwards.
	for _, rf := range []conf.RangeFilterSettings{atReload[0], *conf.GetSettings().RangeFilterConfig()} {
		assert.Equal(t, "v3", rf.Model, "the geomodel version must be persisted to the range-filter config")
		assert.Equal(t, filepath.Join(modelsDir, sharedDirName, "geo.onnx"), rf.ModelPath, "the geomodel model path must be re-pointed")
		assert.Equal(t, filepath.Join(modelsDir, sharedDirName, "geo.txt"), rf.LabelsPath, "the geomodel labels path must be re-pointed")
	}
}
