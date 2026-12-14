package classifier

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/conf/conftest"
	"github.com/tphakala/birdnet-go/internal/errors"
)

// All tests here use newDepHarness, which replaces the package-global catalog and
// settings, so none of them is parallel.

func TestInstall_DownloadsDependencyFilesAndRecordsThem(t *testing.T) {
	h := newDepHarness(t)

	require.NoError(t, h.install(depIDA, ""))

	assert.FileExists(t, h.own(depIDA, depIDA+"-model.onnx"))
	assert.FileExists(t, h.own(depIDA, depIDA+"-labels.txt"))
	assert.FileExists(t, h.shared(depLocalGeoModel))
	assert.FileExists(t, h.shared(depLocalGeoLabels))
	assert.FileExists(t, h.shared(depLocalTaxonomy))

	got := installedSnapshot(h.mm)
	require.Contains(t, got, depIDA)
	require.Contains(t, got, depIDG, "the geomodel dependency must be recorded as installed")
	require.Contains(t, got, depIDT, "the taxonomy component must be recorded as installed")
	assert.Equal(t, h.shared(depLocalGeoModel), got[depIDG].ModelPath)
	assert.Equal(t, h.shared(depLocalGeoLabels), got[depIDG].LabelsPath)
	assert.Equal(t, h.shared(depLocalTaxonomy), got[depIDT].ModelPath, "a taxonomy-only entry records its first file")

	rf := conf.GetSettings().RangeFilterConfig()
	assert.Equal(t, depGeomodelVer, rf.Model)
	assert.Equal(t, h.shared(depLocalGeoModel), rf.ModelPath)
	assert.Equal(t, h.shared(depLocalGeoLabels), rf.LabelsPath)

	for _, remote := range []string{"g-model.onnx", "g-labels.txt", "t-taxonomy.csv", depIDA + "-model.onnx"} {
		assert.Equal(t, 1, h.srv.Hits(remote), remote)
	}
}

func TestInstall_DependencyAlreadyOnDiskIsNotRefetched(t *testing.T) {
	h := newDepHarness(t)
	h.writeShared(depLocalGeoModel, "g-model.onnx")
	h.writeShared(depLocalGeoLabels, "g-labels.txt")

	require.NoError(t, h.install(depIDA, ""))

	assert.Zero(t, h.srv.Hits("g-model.onnx"))
	assert.Zero(t, h.srv.Hits("g-labels.txt"))
	assert.Equal(t, 1, h.srv.Hits("t-taxonomy.csv"))
	assert.Contains(t, installedSnapshot(h.mm), depIDG, "a dependency already on disk is still recorded")
}

func TestInstall_RefetchesOnlyCorruptDependencyFile(t *testing.T) {
	h := newDepHarness(t)
	h.writeShared(depLocalGeoModel, "g-model.onnx")
	h.writeShared(depLocalGeoLabels, "g-labels.txt")
	corrupt := h.shared(depLocalTaxonomy)
	require.NoError(t, os.WriteFile(corrupt, []byte("corrupt"), 0o644))

	require.NoError(t, h.install(depIDA, ""))

	assert.Zero(t, h.srv.Hits("g-model.onnx"))
	assert.Equal(t, 1, h.srv.Hits("t-taxonomy.csv"), "only the corrupt file is fetched again")
	data, err := os.ReadFile(corrupt)
	require.NoError(t, err)
	assert.Equal(t, depPayload("t-taxonomy.csv"), data)
}

func TestInstall_FailureRemovesDependencyFilesItDownloaded(t *testing.T) {
	h := newDepHarness(t)
	h.srv.Fail("t-taxonomy.csv")

	require.Error(t, h.install(depIDA, ""))

	assert.NoFileExists(t, h.own(depIDA, depIDA+"-model.onnx"))
	assert.NoFileExists(t, h.shared(depLocalGeoModel))
	assert.NoFileExists(t, h.shared(depLocalGeoLabels))
	assert.NoFileExists(t, h.shared(depLocalTaxonomy))
	assert.Empty(t, installedSnapshot(h.mm), "a failed install records nothing")
}

func TestInstall_DoesNotRecordDependencyWithActiveDirectInstall(t *testing.T) {
	h := newDepHarness(t)
	h.setDownloading(depIDG, StatusDownloading)

	require.NoError(t, h.install(depIDA, ""))

	got := installedSnapshot(h.mm)
	assert.NotContains(t, got, depIDG, "the direct install owns its own record")
	assert.Contains(t, got, depIDT)
	assert.FileExists(t, h.shared(depLocalGeoModel))
}

func TestInstall_RecordsDependencyDespiteFailedDirectInstall(t *testing.T) {
	h := newDepHarness(t)
	h.setDownloading(depIDG, StatusFailed)

	require.NoError(t, h.install(depIDA, ""))

	assert.Contains(t, installedSnapshot(h.mm), depIDG, "a failed, retained download does not own the record")
}

func TestScanInstalled_AdoptsSharedOnlyNonGeomodelEntry(t *testing.T) {
	h := newDepHarness(t)
	h.writeShared(depLocalTaxonomy, "t-taxonomy.csv")

	got := h.scanFresh()

	require.Contains(t, got, depIDT)
	assert.Equal(t, h.shared(depLocalTaxonomy), got[depIDT].ModelPath)
	assert.NotContains(t, got, depIDG, "a geomodel with absent files is not installed")
}

func TestPrimarySwap_ToDFTInstallsDependencyAndPointsRangeFilter(t *testing.T) {
	h := newDepHarness(t)

	require.NoError(t, h.install(depIDP, depVariantDFT))

	got := installedSnapshot(h.mm)
	assert.Equal(t, depVariantDFT, got[depIDP].VariantID)
	require.Contains(t, got, depIDG)
	assert.Equal(t, h.shared(depLocalGeoModel), got[depIDG].ModelPath)
	assert.FileExists(t, h.shared(depLocalGeoModel))
	assert.FileExists(t, h.shared(depLocalGeoLabels))

	s := conf.GetSettings()
	assert.Equal(t, h.own(depIDP, depLocalDFT), s.BirdNET.ModelPath)
	rf := s.RangeFilterConfig()
	assert.Equal(t, depGeomodelVer, rf.Model)
	assert.Equal(t, h.shared(depLocalGeoModel), rf.ModelPath)
	assert.Equal(t, h.shared(depLocalGeoLabels), rf.LabelsPath)
	assert.Equal(t, 1, h.reloads, "the range filter reloads once after the swap")
}

func TestPrimarySwap_ToDFTKeepsCustomRangeFilter(t *testing.T) {
	h := newDepHarness(t)
	custom := conf.CloneSettings(conf.GetSettings())
	custom.RangeFilterConfig().ModelPath = "/custom/range.onnx"
	custom.RangeFilterConfig().Model = "custom"
	conf.StoreSettings(custom)

	require.NoError(t, h.install(depIDP, depVariantDFT))

	rf := conf.GetSettings().RangeFilterConfig()
	assert.Equal(t, "/custom/range.onnx", rf.ModelPath, "a custom range filter path is never overwritten")
	assert.Equal(t, "custom", rf.Model)
	assert.Contains(t, installedSnapshot(h.mm), depIDG, "the dependency is still recorded")
}

// TestInstall_GeomodelReplacesStockMDataRangeFilterAndReloads pins that installing the
// geomodel at runtime replaces a stock MData range filter path and reloads the range
// filter with the geomodel config already published, so no restart is needed.
func TestInstall_GeomodelReplacesStockMDataRangeFilterAndReloads(t *testing.T) {
	h := newDepHarness(t)
	stock := conf.CloneSettings(conf.GetSettings())
	stockRF := stock.RangeFilterConfig()
	stockRF.Model = conf.RangeFilterModelLatest
	stockRF.ModelPath = filepath.Join(DefaultModelDirectory, DefaultRangeFilterV2ONNXModelName)
	stockRF.LabelsPath = ""
	conf.StoreSettings(stock)

	var atReload []conf.RangeFilterSettings
	h.mm.reloadRangeFilterFn = func() error {
		atReload = append(atReload, *conf.GetSettings().RangeFilterConfig())
		return nil
	}

	require.NoError(t, h.install(depIDG, ""))

	require.Len(t, atReload, 1, "the install reloads the range filter once")
	for _, rf := range []conf.RangeFilterSettings{atReload[0], *conf.GetSettings().RangeFilterConfig()} {
		assert.Equal(t, depGeomodelVer, rf.Model)
		assert.Equal(t, h.shared(depLocalGeoModel), rf.ModelPath)
		assert.Equal(t, h.shared(depLocalGeoLabels), rf.LabelsPath)
	}
}

func TestPrimarySwap_ToBuiltinInstallsAndRecordsMissingDependency(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDP, depVariantDFT))
	// The geomodel disappears out of band: the baseline, like any variant, brings it back.
	require.NoError(t, os.Remove(h.shared(depLocalGeoModel)))
	require.NoError(t, os.Remove(h.shared(depLocalGeoLabels)))
	h.mm.mu.Lock()
	delete(h.mm.installed, depIDG)
	h.mm.mu.Unlock()
	hitsBefore := h.srv.Hits("g-model.onnx")

	require.NoError(t, h.install(depIDP, depVariantBuiltin))

	assert.Equal(t, hitsBefore+1, h.srv.Hits("g-model.onnx"), "the missing geomodel is fetched again")
	assert.FileExists(t, h.shared(depLocalGeoModel))
	got := installedSnapshot(h.mm)
	assert.Contains(t, got, depIDG)
	assert.Equal(t, depVariantBuiltin, got[depIDP].VariantID)
	assert.Empty(t, got[depIDP].ModelPath, "the baseline keeps an empty model path")
	assert.Empty(t, conf.GetSettings().BirdNET.ModelPath, "the embedded model stays selected")
	assert.Equal(t, h.shared(depLocalGeoModel), conf.GetSettings().RangeFilterConfig().ModelPath)
	assert.NoFileExists(t, h.own(depIDP, depLocalDFT), "the superseded DFT file is removed")
}

func TestReplaceVariant_LoadedSecondaryWithDependencyReloadsRangeFilter(t *testing.T) {
	// Not parallel: registers a global builder, mutates global settings and the catalog.
	srv := newDepServer(t)
	entry := CatalogEntry{
		ID: "test-dep-secondary", Version: "1.0", HuggingFaceRepo: "t/s",
		RegistryID: gaplessSecondaryID, DependsOn: []string{depIDG},
		Variants: []CatalogVariant{
			{ID: "v1", Default: true, Files: []CatalogFile{depFile(RoleModel, "s1.onnx", "model.onnx")}},
			{ID: "v2", Files: []CatalogFile{depFile(RoleModel, "s2.onnx", "model_v2.onnx")}},
		},
	}
	catalog := dependencyTestCatalog()
	catalog = append(catalog, entry)
	setActiveCatalog(catalog)
	t.Cleanup(func() { setActiveCatalog(nil) })
	resolved, ok := GetCatalogEntry(entry.ID)
	require.True(t, ok)

	modelsDir := t.TempDir()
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

	reloads := 0
	mm := NewModelManager(modelsDir, o, settings)
	mm.reloadRangeFilterFn = func() error { reloads++; return nil }
	mm.mu.Lock()
	mm.downloading[entry.ID] = &DownloadState{CatalogID: entry.ID, Status: StatusDownloading}
	mm.mu.Unlock()

	old0 := &InstalledModel{CatalogID: entry.ID, VariantID: "v1", ModelPath: filepath.Join(modelsDir, entry.ID, "model.onnx")}
	require.NoError(t, mm.replaceVariant(t.Context(), &resolved, old0, "v2", srv.URL, nil))

	assert.Same(t, ModelInstance(newInst), o.models[gaplessSecondaryID].instance, "the new instance is swapped in gaplessly")
	assert.Equal(t, 1, reloads, "the geomodel dependency triggers a range filter reload")
	rf := conf.GetSettings().RangeFilterConfig()
	assert.Equal(t, depGeomodelVer, rf.Model)
	assert.Equal(t, filepath.Join(modelsDir, sharedDirName, depLocalGeoModel), rf.ModelPath)
	assert.Contains(t, installedSnapshot(mm), depIDG, "the dependency is recorded by the swap")
}

// requireDependents asserts err is a *DependentsError for catalogID naming ids.
func requireDependents(t *testing.T, err error, catalogID string, ids ...string) {
	t.Helper()
	de, ok := errors.AsType[*DependentsError](err)
	require.True(t, ok, "want *DependentsError, got %v", err)
	assert.Equal(t, catalogID, de.CatalogID)
	got := make([]string, 0, len(de.Dependents))
	for _, d := range de.Dependents {
		got = append(got, d.ID)
		assert.NotEmpty(t, d.Name)
	}
	assert.Equal(t, ids, got)
}

func TestUninstall_RefusesWhileDependentInstalled(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDA, ""))
	before := installedSnapshot(h.mm)
	settingsBefore := conf.GetSettings()
	h.reloads = 0

	err := h.mm.Uninstall(depIDG)

	requireDependents(t, err, depIDG, depIDA)
	assert.Contains(t, err.Error(), "Test dep-a")
	assert.Equal(t, before, installedSnapshot(h.mm), "a refusal changes nothing")
	assert.FileExists(t, h.shared(depLocalGeoModel))
	assert.FileExists(t, h.shared(depLocalGeoLabels))
	assert.Same(t, settingsBefore, conf.GetSettings(), "a refusal does not touch settings")
	assert.Zero(t, h.reloads)
}

func TestUninstall_BuiltinRecordIsADependent(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDG, ""))
	h.mm.mu.Lock()
	h.mm.installed[depIDP] = InstalledModel{CatalogID: depIDP, VariantID: depVariantBuiltin}
	h.mm.mu.Unlock()

	requireDependents(t, h.mm.Uninstall(depIDG), depIDG, depIDP)
	assert.FileExists(t, h.shared(depLocalGeoModel))
}

func TestUninstall_DFTRecordIsADependent(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDP, depVariantDFT))

	requireDependents(t, h.mm.Uninstall(depIDG), depIDG, depIDP)
}

func TestUninstall_KeepsComponentWhileAnotherDependentInstalled(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDB, ""))
	require.NoError(t, h.install(depIDA, ""))

	require.NoError(t, h.mm.Uninstall(depIDA))

	assert.Contains(t, installedSnapshot(h.mm), depIDT)
	assert.FileExists(t, h.shared(depLocalTaxonomy))
	assert.FileExists(t, h.shared(depLocalGeoModel))
}

func TestUninstall_AutoremovesUnusedComponent(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDA, ""))

	require.NoError(t, h.mm.Uninstall(depIDA))

	got := installedSnapshot(h.mm)
	assert.NotContains(t, got, depIDA)
	assert.NotContains(t, got, depIDT, "the unused component is removed")
	assert.NoFileExists(t, h.shared(depLocalTaxonomy))
	assert.Contains(t, got, depIDG, "a visible dependency stays installed")
	assert.FileExists(t, h.shared(depLocalGeoModel))
	assert.FileExists(t, h.shared(depLocalGeoLabels))
	assert.Equal(t, depGeomodelVer, conf.GetSettings().RangeFilterConfig().Model, "the range filter keeps pointing at the kept geomodel")
	assert.Equal(t, h.shared(depLocalGeoModel), conf.GetSettings().RangeFilterConfig().ModelPath)
}

func TestUninstall_ActiveDownloadKeepsSharedFile(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDA, ""))
	h.setDownloading(depIDB, StatusDownloading)

	require.NoError(t, h.mm.Uninstall(depIDA))

	assert.FileExists(t, h.shared(depLocalTaxonomy), "an active download of B still needs the taxonomy")
	assert.Contains(t, installedSnapshot(h.mm), depIDT)
}

func TestUninstall_FailedDownloadDoesNotKeepFiles(t *testing.T) {
	h := newDepHarness(t)
	// A classifier that inlines the same geomodel files, whose own download failed:
	// the failed (retained) state must not keep the geomodel files alive.
	inline := depClassifier("dep-inline", RegistryIDBSG)
	inline.DependsOn = nil
	inline.Files = append(inline.Files,
		depFile(RoleGeomodelModel, "g-model.onnx", depLocalGeoModel),
		depFile(RoleGeomodelLabels, "g-labels.txt", depLocalGeoLabels))
	setActiveCatalog(append(dependencyTestCatalog(), inline))
	require.NoError(t, h.install(depIDG, ""))
	h.setDownloading(inline.ID, StatusFailed)

	require.NoError(t, h.mm.Uninstall(depIDG))

	assert.NoFileExists(t, h.shared(depLocalGeoModel), "a failed download keeps nothing alive")
	assert.NoFileExists(t, h.shared(depLocalGeoLabels))
	assert.NotContains(t, h.scanFresh(), depIDG, "a rescan does not adopt the removed geomodel")
}

func TestUninstall_RefusesWhileDependentDownloading(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDG, ""))
	h.setDownloading(depIDA, StatusDownloading)

	requireDependents(t, h.mm.Uninstall(depIDG), depIDG, depIDA)
	assert.FileExists(t, h.shared(depLocalGeoModel))
}

func TestUninstall_RangeFilterReloadFailureKeepsGeomodelFiles(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDG, ""))
	h.reloadErr = errors.NewStd("reload failed")
	h.reloads = 0

	require.NoError(t, h.mm.Uninstall(depIDG))

	assert.Equal(t, 1, h.reloads)
	assert.FileExists(t, h.shared(depLocalGeoModel), "the geomodel files stay while the session may hold them")
	assert.FileExists(t, h.shared(depLocalGeoLabels))
	assert.NotContains(t, installedSnapshot(h.mm), depIDG)
}

// depStep is one move in the lifecycle transition table.
type depStep struct {
	// op is one of install, uninstall, swapDFT, swapBuiltin, rescan, installFail (an
	// install of id whose first attempt fails on its labels file), holdInstall and
	// holdUninstall (take the operation slot for id), release (free the held slot),
	// expireFailed (drop id's retained failed state, as its retention timer does),
	// and busyInstall, busyUninstall, busySwapDFT (expect an
	// *OperationInProgressError that changes nothing).
	op string
	id string
}

// expectRefusal is the oracle for Uninstall(catalogID): refused exactly when an
// installed entry depends on it.
func (h *depHarness) expectRefusal(catalogID string) bool {
	for id := range installedSnapshot(h.mm) {
		e, ok := GetCatalogEntry(id)
		if !ok || id == catalogID {
			continue
		}
		if slices.Contains(e.DependsOn, catalogID) {
			return true
		}
	}
	return false
}

// assertDependencyInvariants checks, after every step: every installed
// dependent has all its effective files on disk, an installed component has its
// file, and a fresh scan reproduces mm.installed.
func (h *depHarness) assertDependencyInvariants(t *testing.T, step string) {
	t.Helper()
	got := installedSnapshot(h.mm)
	for id, rec := range got {
		e := h.entry(id)
		files, ok := EffectiveFiles(&e, rec.VariantID)
		require.True(t, ok, "%s: %s variant resolves", step, id)
		for _, f := range files {
			path := h.own(id, f.LocalName)
			if isSharedRole(f.Role) {
				path = h.shared(f.LocalName)
			}
			assert.FileExists(t, path, "%s: %s needs %s", step, id, f.LocalName)
		}
	}
	requireSameRecords(t, got, h.scanFresh(), step+": a rescan must reproduce mm.installed")
}

func TestDependencyLifecycle_Transitions(t *testing.T) {
	sequences := map[string][]depStep{
		"install A, install B, uninstall A, uninstall B": {
			{"install", depIDA}, {"install", depIDB}, {"uninstall", depIDA}, {"uninstall", depIDB},
		},
		"install B, install A, uninstall B, rescan, uninstall A": {
			{"install", depIDB}, {"install", depIDA}, {"uninstall", depIDB}, {"rescan", ""}, {"uninstall", depIDA},
		},
		"swap P to DFT, uninstall G refused, swap P to builtin, uninstall G refused": {
			{"swapDFT", ""}, {"uninstall", depIDG}, {"swapBuiltin", ""}, {"uninstall", depIDG},
		},
		"install A, uninstall G refused, uninstall A, uninstall G": {
			{"install", depIDA}, {"uninstall", depIDG}, {"uninstall", depIDA}, {"uninstall", depIDG},
		},
		"hold install A, busy uninstall G, busy install B, release, install A, uninstall G refused": {
			{"holdInstall", depIDA}, {"busyUninstall", depIDG}, {"busyInstall", depIDB}, {"release", ""},
			{"install", depIDA}, {"uninstall", depIDG},
		},
		"hold uninstall G, busy install A, busy swap P, release, install A, swap P to DFT": {
			{"holdUninstall", depIDG}, {"busyInstall", depIDA}, {"busySwapDFT", ""}, {"release", ""},
			{"install", depIDA}, {"swapDFT", ""},
		},
		"install G failing on its labels, install A records G, uninstall G refused": {
			{"installFail", depIDG}, {"install", depIDA}, {"expireFailed", depIDG}, {"uninstall", depIDG},
		},
	}
	for name, steps := range sequences {
		hasUninstall := slices.ContainsFunc(steps, func(s depStep) bool { return s.op == "uninstall" })
		for _, rescanBeforeUninstall := range []bool{false, true} {
			if rescanBeforeUninstall && !hasUninstall {
				continue // the rescan only runs before an "uninstall" step, so this variant would repeat the plain one
			}
			label := name
			if rescanBeforeUninstall {
				label += " (rescan before every uninstall)"
			}
			t.Run(label, func(t *testing.T) {
				h := newDepHarness(t)
				var held *OperationLease
				for i, s := range steps {
					if s.op == "uninstall" && rescanBeforeUninstall {
						h.rescan()
					}
					switch s.op {
					case "holdInstall", "holdUninstall":
						op := OperationInstall
						if s.op == "holdUninstall" {
							op = OperationUninstall
						}
						var err error
						held, err = h.mm.BeginOperation(op, s.id)
						require.NoError(t, err, "step %d", i)
					case "release":
						held.Release()
						held = nil
					case "busyInstall", "busyUninstall", "busySwapDFT":
						before := installedSnapshot(h.mm)
						var err error
						switch s.op {
						case "busyInstall":
							e := h.entry(s.id)
							err = h.mm.Install(t.Context(), &e, "", h.srv.URL, nil)
						case "busyUninstall":
							err = h.mm.Uninstall(s.id)
						default:
							err = h.install(depIDP, depVariantDFT)
						}
						_, busy := errors.AsType[*OperationInProgressError](err)
						require.True(t, busy, "step %d %s: want *OperationInProgressError, got %v", i, s.op, err)
						requireSameRecords(t, before, installedSnapshot(h.mm), "a busy refusal changes nothing")
					case "expireFailed":
						h.mm.removeDownloading(s.id) // the failedStateRetention timer firing
					case "installFail":
						h.srv.Fail("g-labels.txt")
						require.Error(t, h.install(s.id, ""), "step %d", i)
						h.srv.Unfail("g-labels.txt")
					case "install":
						require.NoError(t, h.install(s.id, ""), "step %d %s %s", i, s.op, s.id)
					case "swapDFT":
						require.NoError(t, h.install(depIDP, depVariantDFT), "step %d", i)
					case "swapBuiltin":
						require.NoError(t, h.install(depIDP, depVariantBuiltin), "step %d", i)
					case "rescan":
						h.rescan()
					case "uninstall":
						refuse := h.expectRefusal(s.id)
						err := h.mm.Uninstall(s.id)
						if refuse {
							requireDependents(t, err, s.id, dependentsOracle(h, s.id)...)
						} else {
							require.NoError(t, err, "step %d %s %s", i, s.op, s.id)
						}
					}
					h.assertDependencyInvariants(t, label)
					if held == nil {
						requireSlotFree(t, h.mm, label+": no operation may keep the slot")
					}
				}
			})
		}
	}
}

// dependentsOracle lists the installed dependents of catalogID, sorted.
func dependentsOracle(h *depHarness, catalogID string) []string {
	var out []string
	for id := range installedSnapshot(h.mm) {
		e := h.entry(id)
		if slices.Contains(e.DependsOn, catalogID) {
			out = append(out, id)
		}
	}
	// installedSnapshot iterates a map; the error lists dependents sorted by ID.
	slices.Sort(out)
	return out
}

func TestDependencyLifecycle_SecondInstallIsRefusedAndKeepsFiles(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDA, ""))
	paths := []string{h.own(depIDA, depIDA+"-model.onnx"), h.shared(depLocalGeoModel), h.shared(depLocalTaxonomy)}
	mtimes := make([]time.Time, len(paths))
	for i, p := range paths {
		info, err := os.Stat(p)
		require.NoError(t, err)
		mtimes[i] = info.ModTime()
	}

	require.Error(t, h.install(depIDA, ""), "a second install of an installed entry is refused")

	for i, p := range paths {
		info, err := os.Stat(p)
		require.NoError(t, err)
		assert.True(t, mtimes[i].Equal(info.ModTime()), "%s must not be rewritten", p)
	}
	h.assertDependencyInvariants(t, "second install")
}

func TestUninstall_RetentionFollowsTheInstalledVariant(t *testing.T) {
	// V declares the taxonomy file inline in v1 only. Whether removing the last
	// dependent of the taxonomy component deletes the file depends on which variant of
	// V is installed.
	variantEntry := func() CatalogEntry {
		return CatalogEntry{
			ID: "dep-variant", Name: "Variant model", Version: "1.0", Category: CategoryBird, HuggingFaceRepo: "t/v",
			Variants: []CatalogVariant{
				{ID: "v1", Default: true, Files: []CatalogFile{
					depFile(RoleModel, "v1.onnx", "v1.onnx"),
					depFile(RoleTaxonomy, "t-taxonomy.csv", depLocalTaxonomy),
				}},
				{ID: "v2", Files: []CatalogFile{depFile(RoleModel, "v2.onnx", "v2.onnx")}},
			},
		}
	}
	for _, tc := range []struct {
		variant  string
		wantFile bool
	}{
		{"v1", true},
		{"v2", false},
	} {
		t.Run("installed variant "+tc.variant, func(t *testing.T) {
			h := newDepHarness(t)
			setActiveCatalog(append(dependencyTestCatalog(), variantEntry()))
			require.NoError(t, h.install(depIDA, ""))
			h.mm.mu.Lock()
			h.mm.installed["dep-variant"] = InstalledModel{CatalogID: "dep-variant", VariantID: tc.variant}
			h.mm.mu.Unlock()

			require.NoError(t, h.mm.Uninstall(depIDA))

			assert.NotContains(t, installedSnapshot(h.mm), depIDT, "the component record is dropped")
			if tc.wantFile {
				assert.FileExists(t, h.shared(depLocalTaxonomy), "the installed variant still names the file")
			} else {
				assert.NoFileExists(t, h.shared(depLocalTaxonomy), "the installed variant does not name the file")
			}
		})
	}
}

func TestInstall_FailureKeepsDependencyFilesAlreadyOnDisk(t *testing.T) {
	h := newDepHarness(t)
	geo := h.writeShared(depLocalGeoModel, "g-model.onnx")
	geoLabels := h.writeShared(depLocalGeoLabels, "g-labels.txt")
	h.srv.Fail("t-taxonomy.csv")

	require.Error(t, h.install(depIDA, ""))

	assert.FileExists(t, geo, "a verified file that was already there is not this call's to delete")
	assert.FileExists(t, geoLabels)
	assert.NoFileExists(t, h.own(depIDA, depIDA+"-model.onnx"))
	assert.Empty(t, installedSnapshot(h.mm))
}

func TestPrimarySwap_FailureFetchingDependencyChangesNothing(t *testing.T) {
	h := newDepHarness(t)
	h.srv.Fail("g-model.onnx")
	rfBefore := *conf.GetSettings().RangeFilterConfig()

	require.Error(t, h.install(depIDP, depVariantDFT))

	assert.NoFileExists(t, h.own(depIDP, depLocalDFT), "the variant file is removed")
	assert.NoFileExists(t, h.shared(depLocalGeoModel))
	assert.NotContains(t, installedSnapshot(h.mm), depIDG)
	assert.NotEqual(t, depVariantDFT, installedSnapshot(h.mm)[depIDP].VariantID)
	assert.Empty(t, conf.GetSettings().BirdNET.ModelPath, "the model path is not switched")
	assert.Equal(t, rfBefore, *conf.GetSettings().RangeFilterConfig(), "the range filter is not re-pointed")
}

func TestUninstall_FailedDependentDownloadDoesNotRefuse(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDG, ""))
	h.setDownloading(depIDA, StatusFailed)

	require.NoError(t, h.mm.Uninstall(depIDG), "a failed, retained download is not a dependent")

	assert.NoFileExists(t, h.shared(depLocalGeoModel))
}

func TestInstall_FailureKeepsRefetchedFileOfRecordedDependency(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDG, ""))
	geo := h.shared(depLocalGeoModel)
	require.NoError(t, os.WriteFile(geo, []byte("corrupt"), 0o644))
	h.srv.Fail("t-taxonomy.csv")

	require.Error(t, h.install(depIDA, ""))

	assert.Equal(t, 2, h.srv.Hits("g-model.onnx"), "the corrupt geomodel file is refetched")
	assert.FileExists(t, geo, "a failed install keeps a refetched file the installed geomodel still needs")
	assert.Contains(t, installedSnapshot(h.mm), depIDG)
	assert.NoFileExists(t, h.own(depIDA, depIDA+"-model.onnx"), "the failed install's own files are removed")
}

func TestUninstall_DependentNeverDeletesDependencyFiles(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDA, ""))
	// The geomodel files are on disk but G has no record (as after a failed direct
	// install raced a dependent): uninstalling A must still leave them alone.
	h.mm.mu.Lock()
	delete(h.mm.installed, depIDG)
	h.mm.mu.Unlock()

	require.NoError(t, h.mm.Uninstall(depIDA))

	assert.FileExists(t, h.shared(depLocalGeoModel), "only the geomodel's own uninstall deletes its files")
	assert.FileExists(t, h.shared(depLocalGeoLabels))
	assert.NoFileExists(t, h.shared(depLocalTaxonomy), "the unused component is still autoremoved")
}

func TestPrimarySwap_FailureKeepsRefetchedFileTheCurrentVariantUses(t *testing.T) {
	h := newDepHarness(t)
	require.NoError(t, h.install(depIDP, depVariantDFT))
	// Only P's own record reaches the geomodel files (G unrecorded), so the check
	// against other entries alone would let the failed swap delete them.
	h.mm.mu.Lock()
	delete(h.mm.installed, depIDG)
	h.mm.mu.Unlock()
	geo := h.shared(depLocalGeoModel)
	require.NoError(t, os.WriteFile(geo, []byte("corrupt"), 0o644))
	require.NoError(t, os.WriteFile(h.shared(depLocalGeoLabels), []byte("corrupt"), 0o644))
	h.srv.Fail("g-labels.txt")

	require.Error(t, h.install(depIDP, depVariantBuiltin))

	assert.Equal(t, 2, h.srv.Hits("g-model.onnx"), "the corrupt geomodel file is refetched")
	assert.FileExists(t, geo, "a failed swap keeps a refetched file the still-installed variant uses")
	assert.Equal(t, depVariantDFT, installedSnapshot(h.mm)[depIDP].VariantID, "the previous variant stays installed")
}

func TestEmbeddedCatalog_InstallRegistersGeomodelDependency(t *testing.T) {
	plus, ok := GetCatalogEntry("birdnet-plus-v3.0")
	require.True(t, ok)
	// The last regional tile the gallery offers: a Legacy tile is not offered to a new install.
	offered := -1
	for i := range plus.Variants {
		if !plus.Variants[i].Legacy && plus.Variants[i].Region != "" {
			offered = i
		}
	}
	require.GreaterOrEqual(t, offered, 0)
	regionalVariant := plus.Variants[offered].ID

	cases := []struct{ id, variant string }{
		{"birdnet-plus-v3.0", ""},
		{"birdnet-plus-v3.0", regionalVariant},
		{"perch-v2", ""},
		{"birdnet-v3.0", ""},
	}
	for _, tc := range cases {
		t.Run(tc.id+"/"+tc.variant, func(t *testing.T) {
			h := newDepHarnessWithCatalog(t, downloadableEmbeddedCatalog(t))

			require.NoError(t, h.install(tc.id, tc.variant))

			got := installedSnapshot(h.mm)
			require.Contains(t, got, geomodelV3CatalogID)
			assert.Equal(t, h.shared(conf.GeomodelONNXLocalName), got[geomodelV3CatalogID].ModelPath)
			assert.Equal(t, h.shared(conf.GeomodelLabelsLocalName), got[geomodelV3CatalogID].LabelsPath)
			rf := conf.GetSettings().RangeFilterConfig()
			assert.Equal(t, "v3", rf.Model)
			assert.Equal(t, h.shared(conf.GeomodelONNXLocalName), rf.ModelPath)
			assert.Equal(t, h.shared(conf.GeomodelLabelsLocalName), rf.LabelsPath)
			assert.Equal(t, 1, h.reloads)
			h.assertDependencyInvariants(t, "after install")
		})
	}
}

// TestEmbeddedCatalog_BirdNETPlusUpdateFromRelease30 walks the update an installed
// BirdNET+ 3.0 goes through: the Legacy 3.0 variant installs and is reported as
// release 3.0, switching to the 3.0.1 variant downloads it, removes the 3.0 model
// and labels files, records the new variant and release, and the Geomodel stays
// pinned by BirdNET+ as a dependent throughout.
func TestEmbeddedCatalog_BirdNETPlusUpdateFromRelease30(t *testing.T) {
	const plusID = "birdnet-plus-v3.0"
	h := newDepHarnessWithCatalog(t, downloadableEmbeddedCatalog(t))
	entry := h.entry(plusID)

	require.NoError(t, h.install(plusID, "fp32"))
	got := installedSnapshot(h.mm)[plusID]
	assert.Equal(t, "fp32", got.VariantID)
	assert.Equal(t, "3.0", got.Version)
	oldModel, oldLabels := h.own(plusID, "birdnet_plus_v3.0_fp32.onnx"), h.own(plusID, "birdnet_plus_v3.0_labels.txt")
	require.FileExists(t, oldModel)
	require.FileExists(t, oldLabels)

	require.NoError(t, h.mm.InstallOrReplace(t.Context(), &entry, "fp32-3.0.1", h.srv.URL, nil))

	got = installedSnapshot(h.mm)[plusID]
	assert.Equal(t, "fp32-3.0.1", got.VariantID)
	assert.Equal(t, "3.0.1", got.Version)
	assert.Equal(t, h.own(plusID, "birdnet_plus_v3.0.1_fp32.onnx"), got.ModelPath)
	assert.FileExists(t, got.ModelPath)
	assert.FileExists(t, h.own(plusID, "birdnet_plus_v3.0.1_labels.txt"))
	assert.NoFileExists(t, oldModel, "the 3.0 model file is removed after the swap")
	assert.NoFileExists(t, oldLabels, "the 3.0 labels file is removed after the swap")
	requireDependents(t, h.mm.Uninstall(geomodelV3CatalogID), geomodelV3CatalogID, plusID)
	h.assertDependencyInvariants(t, "after the 3.0 to 3.0.1 update")

	// A restart re-derives the same record from the files on disk.
	h.rescan()
	got = installedSnapshot(h.mm)[plusID]
	assert.Equal(t, "fp32-3.0.1", got.VariantID)
	assert.Equal(t, "3.0.1", got.Version)
}

// TestEmbeddedCatalog_BirdNETPlusSwitchRecordsTargetRelease checks the install
// record a variant switch writes carries the release of the variant switched to,
// not the entry's: moving an installed 3.0.1 build back to the Legacy 3.0 variant
// records release 3.0. It reads the record before any rescan, which would
// re-derive the release from disk.
func TestEmbeddedCatalog_BirdNETPlusSwitchRecordsTargetRelease(t *testing.T) {
	const plusID = "birdnet-plus-v3.0"
	h := newDepHarnessWithCatalog(t, downloadableEmbeddedCatalog(t))
	entry := h.entry(plusID)

	require.NoError(t, h.install(plusID, "fp32-3.0.1"))
	require.Equal(t, "3.0.1", installedSnapshot(h.mm)[plusID].Version)

	require.NoError(t, h.mm.InstallOrReplace(t.Context(), &entry, "fp32", h.srv.URL, nil))

	got := installedSnapshot(h.mm)[plusID]
	assert.Equal(t, "fp32", got.VariantID)
	assert.Equal(t, "3.0", got.Version)
	assert.Equal(t, h.own(plusID, "birdnet_plus_v3.0_fp32.onnx"), got.ModelPath)
}

func TestEmbeddedCatalog_GeomodelOutlivesItsDependents(t *testing.T) {
	h := newDepHarnessWithCatalog(t, downloadableEmbeddedCatalog(t))
	require.NoError(t, h.install("birdnet-plus-v3.0", ""))
	require.NoError(t, h.install("perch-v2", ""))
	rfBefore := *conf.GetSettings().RangeFilterConfig()
	h.assertDependencyInvariants(t, "after both installs")

	// The geomodel cannot be removed while a dependent is installed.
	requireDependents(t, h.mm.Uninstall(geomodelV3CatalogID), geomodelV3CatalogID, "birdnet-plus-v3.0", "perch-v2")
	h.assertDependencyInvariants(t, "after refused geomodel uninstall")

	// Removing one dependent keeps the taxonomy the other still carries.
	h.reloads = 0
	require.NoError(t, h.mm.Uninstall("birdnet-plus-v3.0"))
	assert.FileExists(t, h.shared("taxonomy.csv"))
	h.assertDependencyInvariants(t, "after first dependent uninstall")

	// A restart keeps the picture.
	h.rescan()
	h.assertDependencyInvariants(t, "after restart")

	// Removing the last dependent leaves the geomodel installed and active.
	require.NoError(t, h.mm.Uninstall("perch-v2"))
	assert.Contains(t, installedSnapshot(h.mm), geomodelV3CatalogID)
	assert.FileExists(t, h.shared(conf.GeomodelONNXLocalName))
	assert.FileExists(t, h.shared(conf.GeomodelLabelsLocalName))
	assert.NoFileExists(t, h.shared("taxonomy.csv"))
	assert.Equal(t, rfBefore, *conf.GetSettings().RangeFilterConfig())
	assert.Zero(t, h.reloads)
	h.assertDependencyInvariants(t, "after last dependent uninstall")

	// With no dependent left the geomodel can go, and the range filter is cleared.
	require.NoError(t, h.mm.Uninstall(geomodelV3CatalogID))
	assert.NoFileExists(t, h.shared(conf.GeomodelONNXLocalName))
	assert.NoFileExists(t, h.shared(conf.GeomodelLabelsLocalName))
	rf := conf.GetSettings().RangeFilterConfig()
	assert.Empty(t, rf.Model)
	assert.Empty(t, rf.ModelPath)
	assert.Empty(t, rf.LabelsPath)
	assert.Equal(t, 1, h.reloads)
}
