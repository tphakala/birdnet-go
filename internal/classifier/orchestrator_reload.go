// orchestrator_reload.go holds the single transactional model-reload path.
//
// reloadEntry rebuilds one loaded model from the current settings and swaps the fresh
// instance in under entry.mu (build-then-swap), replacing the in-place primary reload
// (BirdNET.reloadModelInternal, held under bn.mu) and unifying it with the per-entry
// secondary reload. Every reload is serialized by o.reloadMu across its whole
// build -> swap -> notify span, so the settings-monitor reload and the API variant-swap
// goroutine can never interleave their swap or their post-swap range-filter rebuild.
//
// The only observable difference from the old in-place path is that inference keeps
// flowing on the OLD instance while the new one builds, instead of blocking on
// bn.mu/entry.mu; a failed build or a refused reload simply never swaps (model
// de-privilege epic, Phase 3).
package classifier

import (
	"runtime"
	"runtime/debug"
	"time"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/inference"
	"github.com/tphakala/birdnet-go/internal/logger"
)

// reloadCheck lets a family refuse a reload after the new instance is built but before
// the swap (e.g. a v2.4 settings reload that changed the model file, which requires an
// orchestrator restart). Implementations type-assert to their concrete type, since
// ModelInstance carries no family state. A nil check accepts every build.
type reloadCheck func(old, next ModelInstance) error

// reloadOpts controls a single reloadEntry call.
type reloadOpts struct {
	// check, when non-nil, may refuse the reload after the build (the fresh instance is
	// closed and the old one keeps serving).
	check reloadCheck
	// settings, when non-nil, is the pinned snapshot the builder builds from, so a batch
	// caller (ReloadSecondaryModels) keeps every entry (and its batch-derived triplet and
	// thread budget) on ONE snapshot even if settings change concurrently mid-batch. When
	// nil, reloadEntry builds from a private clone of o.currentSettings(); the v2.4 anchor
	// path uses this because NewBirdNET's loadLabels writes BirdNET.Labels into the object it
	// receives and must not mutate the published snapshot other goroutines read.
	settings *conf.Settings
	// backend, when non-nil, is written onto the entry with the swap so the OV-capable
	// secondary triplet gate stays published atomically with the instance it describes.
	backend *secondaryBackendKey
	// skipSpeciesIndex suppresses the post-swap species-index rebuild so a batch caller
	// (ReloadSecondaryModels) can rebuild once after the whole batch.
	skipSpeciesIndex bool
	// threads is the CPU inference thread budget passed to the builder. The v2.4 builder
	// ignores it (NewBirdNET reads settings.BirdNET.Threads); secondary builders use it.
	// ReloadSecondaryModels computes the per-model budget once for the whole batch and
	// passes it here, so reloadEntry does not recompute the allocation per entry.
	threads int
	// snapshot, when non-nil, receives what this reload started from, read under
	// o.reloadMu just before the build: the entry's revision, so a caller that unloads on
	// a refusal can tell whether another reload published a newer instance since (see
	// unloadRefusedModel), and the settings the build used.
	snapshot *reloadSnapshot
	// onlyIfOnFailedGPU makes the reload a no-op (swapped=false, nil error, nothing
	// built) unless the entry's serving instance runs on the failed OpenVINO GPU, so a
	// recovery pass skips an entry another reload or swap already moved.
	onlyIfOnFailedGPU bool
}

// reloadSnapshot is what a reload started from; see reloadOpts.snapshot.
type reloadSnapshot struct {
	revision entryRevision
	settings *conf.Settings
}

// reloadEntry rebuilds one loaded model from the current settings and swaps it in
// transactionally. It returns swapped=true only when the entry's instance was actually
// replaced. Serialized by o.reloadMu for the whole operation. A new instance whose
// OpenVINO GPU faulted during its warm-up or probe is never published: it is closed.
// Under an explicit selection the previous instance stays published and open and the
// error is an OpenVINORefusalError. Under auto the model is rebuilt once from the same
// settings, which now plan without the GPU, and that instance is published; when the
// rebuild faults too, the previous instance stays and the error wraps
// inference.ErrOpenVINOGPUFault.
//
// Lock order: o.reloadMu -> o.rebuildMu -> o.mu -> inferenceMu -> entry.mu -> bn.mu.
// reloadEntry holds o.reloadMu across build, swap and notify; it takes o.mu only to
// snapshot the entry, inferenceMu only for the warm-up and each latency probe run,
// entry.mu only for the swap, and calls reloadAnchorRangeFilter (rfs.buildMu ->
// rfs.mu) and rebuildSpeciesIndex (o.rebuildMu -> o.mu) holding only o.reloadMu.
func (o *Orchestrator) reloadEntry(registryID string, build entryBuilder, opts reloadOpts) (swapped bool, err error) {
	o.reloadMu.Lock()
	defer o.reloadMu.Unlock()

	// 1. Snapshot the entry. Refuse if the orchestrator was deleted or the model is not
	//    loaded.
	o.mu.RLock()
	deleted := o.models == nil
	var entry *modelEntry
	if !deleted {
		entry = o.models[registryID]
	}
	o.mu.RUnlock()
	if deleted {
		return false, errors.Newf("orchestrator has been deleted, cannot reload model").
			Component("classifier.orchestrator").
			Category(errors.CategorySystem).
			Build()
	}
	if entry == nil {
		return false, errors.Newf("model %s is not loaded, cannot reload", registryID).
			Component("classifier.orchestrator").
			Category(errors.CategoryValidation).
			Context("registry_id", registryID).
			Build()
	}

	// 2. Determine the settings snapshot to build from. A batch caller passes one pinned
	//    snapshot for the whole batch via opts.settings, so every entry and the batch-derived
	//    triplet/thread budget stay consistent even if settings change concurrently mid-batch.
	//    The v2.4 anchor path passes none and gets a PRIVATE clone, because NewBirdNET's
	//    loadLabels writes BirdNET.Labels into the object it is handed and must never mutate
	//    the published snapshot other goroutines read.
	settings := opts.settings
	if settings == nil {
		settings = conf.CloneSettings(o.currentSettings())
	}
	if opts.snapshot != nil {
		*opts.snapshot = reloadSnapshot{revision: newEntryRevision(registryID, entry), settings: settings}
	}

	// 2b. A recovery rebuild only acts on an entry that still runs on the failed
	//     OpenVINO GPU: another reload or swap may have moved it since the pass chose it.
	if opts.onlyIfOnFailedGPU {
		entry.mu.Lock()
		onFailedGPU := builtOnFailedOpenVINOGPU(entry.instance)
		entry.mu.Unlock()
		if !onFailedGPU {
			return false, nil
		}
	}

	// 3-6. Build, warm up, probe and swap. A build whose OpenVINO GPU faulted is never
	//      published. Under an auto selection it is rebuilt once from the same settings,
	//      which now plan without the GPU, so the reload completes off the GPU; under an
	//      explicit selection it is a refusal. The loop leaves with entry.mu held.
	recordRSS := registryID != RegistryIDBirdNETV24
	var cand *reloadCandidate
	var old ModelInstance
	for attempt := 0; ; attempt++ {
		var prepErr error
		cand, prepErr = o.prepareReloadCandidate(registryID, entry, build, settings, opts)
		if cand == nil {
			return false, prepErr
		}

		// Swap under entry.mu. Re-check the orphan guard: a Delete/Unload may have raced
		// the build/warm-up. Keeping the same *modelEntry preserves its mutex identity and
		// the globalInferenceCounters keying.
		entry.mu.Lock()
		old = entry.instance
		if old == nil {
			entry.mu.Unlock()
			o.closeDiscardedReloadInstance(registryID, cand.next)
			if recordRSS {
				// Drop the RSS entry recorded by the warm-up for the instance we will not publish.
				o.restoreModelRSS(registryID, 0, false)
			}
			return false, o.orphanReloadResult()
		}
		if !builtOnFailedOpenVINOGPU(cand.next) {
			break
		}
		// The GPU faulted during the warm-up or probe, which both swallow errors:
		// publishing the instance would replace the working one with a dead one and
		// close the old. The previous instance stays published and open.
		if recordRSS {
			// Put back the serving model's figure that the warm-up overwrote, before
			// entry.mu is released: an unload clears the figure under entry.mu, so a
			// restore after the unlock could bring back the figure of a model that was
			// just unloaded.
			o.restoreModelRSS(registryID, cand.prevRSS, cand.hadPrevRSS)
		}
		entry.mu.Unlock()
		o.closeDiscardedReloadInstance(registryID, cand.next)
		explicit := openVINOSelectionExplicit(settings.BirdNET.Backend, settings.BirdNET.OpenVINODevice)
		if !explicit && attempt == 0 {
			GetLogger().Info("OpenVINO GPU failed while the model was being reloaded; rebuilding it off the GPU",
				logger.String("registry_id", registryID))
			continue
		}
		gpuErr := errors.Newf("%w: the new instance runs on the OpenVINO GPU, which has failed, so it was not published", inference.ErrOpenVINOGPUFault).
			Component("classifier.orchestrator").
			Category(errors.CategoryModelInit).
			Context("registry_id", registryID).
			Build()
		// An explicit selection never falls back, so the dead GPU is a refusal there
		// (the settings callers unload the model; a variant swap keeps the old
		// instance and its files). An auto selection keeps the plain error.
		if explicit {
			// cand.snap.Device was read from the instance before it was closed above.
			return false, &OpenVINORefusalError{ModelID: registryID, Reason: ovReasonGPUFailed, Device: cand.snap.Device, Cause: gpuErr}
		}
		o.logReloadFailure(registryID, gpuErr)
		return false, gpuErr
	}
	next, snap, probed, probeOK := cand.next, cand.snap, cand.probed, cand.probeOK
	entry.instance = next
	entry.generation++
	o.storeProbedLatency(registryID, probed, probeOK)
	snap.Generation = entry.generation
	published := o.publishReloadedModelRuntime(entry, next, &snap)
	// An entry that no longer owns the record must not replace the newer model's status.
	if bn, ok := next.(*BirdNET); ok && published {
		inference.ActivateDrive(bn.classifier)
	}
	if opts.backend != nil {
		entry.backend = *opts.backend
	}
	dropInferenceHealth(registryID)      // fresh instance, fresh streak
	o.kickInferenceHealthSyncIfTracked() // the replaced instance's failure notice is stale
	entry.mu.Unlock()

	// Close the replaced instance after releasing entry.mu: native teardown can be slow,
	// and no goroutine can reach the old instance once the swap is published (PredictModel
	// reads entry.instance under entry.mu on every call).
	if cerr := old.Close(); cerr != nil {
		GetLogger().Warn("failed to close old model instance after reload",
			logger.String("registry_id", registryID),
			logger.Error(cerr))
	}

	// 7. Family follow-ups, holding only o.reloadMu. The v2.4 anchor publishes its
	//    reloaded settings + labels, re-emits the missing-taxonomy diagnostics and hints
	//    the GC to release the closed model's native pages, exactly as
	//    reloadBirdNETV24InPlace + BirdNET.ReloadModel did; then the range filter is
	//    rebuilt against the anchor (non-fatal). Secondaries do none of this: a
	//    backend/device swap keeps the label set, and ReloadSecondaryModels reads the
	//    settings the anchor reload already published.
	if bn, ok := next.(*BirdNET); ok {
		labels := bn.Labels()
		o.updateSettings(bn.currentSettings())
		o.logMissingTaxonomyCodes(bn, labels)
		// Refresh the v2.4 label resolver so a locale or label change on reload is reflected
		// in name resolution. labels is read BEFORE setV24LabelResolver takes o.mu (bn.Labels()
		// takes the model lock), so o.mu is never held while waiting on a serving instance's
		// model lock, which PredictModel holds for a full inference.
		o.setV24LabelResolver(labels)
		debug.FreeOSMemory()
	}
	if registryID == RegistryIDBirdNETV24 {
		o.reloadAnchorRangeFilter()
	}
	if !opts.skipSpeciesIndex {
		o.rebuildSpeciesIndex()
	}
	return true, nil
}

// reloadCandidate is a freshly built, warmed up and probed instance that has not
// been published yet.
type reloadCandidate struct {
	next ModelInstance
	snap ModelRuntimeSnapshot
	// probed and probeOK are the latency probe result, stored after the swap succeeds.
	probed  time.Duration
	probeOK bool
	// prevRSS and hadPrevRSS are the serving model's RSS figure before the warm-up
	// overwrote it, which a refused swap must put back.
	prevRSS    int64
	hadPrevRSS bool
}

// prepareReloadCandidate runs the part of a reload that precedes the swap: the build,
// the family refusal check, the warm-up and the latency probe, all holding only
// o.reloadMu. It returns a nil candidate with the reload's result when the reload ends
// here: a build error, a refusal, or an orphaned entry (which may be a nil error).
func (o *Orchestrator) prepareReloadCandidate(registryID string, entry *modelEntry, build entryBuilder, settings *conf.Settings, opts reloadOpts) (*reloadCandidate, error) {
	// Build holding only o.reloadMu (NOT o.mu / entry.mu / inferenceMu), so the build never
	// blocks inference on other models. Use the caller-supplied thread budget (opts.threads):
	// the v2.4 builder ignores it, the other builders use it, and ReloadSecondaryModels
	// computes it once for the batch. Capture RSS-before only when we will record it (the
	// warm-up): the in-place v2.4 reload never recorded modelRSS, so the anchor skips it.
	recordRSS := registryID != RegistryIDBirdNETV24
	var before uint64
	if recordRSS {
		before = o.captureRSSBefore()
	}
	next, buildErr := build(o, settings, opts.threads)
	if buildErr != nil {
		// A refusal (explicit OpenVINO selection, OpenVINO cannot run the model) is not
		// a failed reload that leaves the old instance serving: the settings callers
		// unload the model, and they log it, so it is returned without the "keeping the
		// previous model instance" warning that would be untrue for them.
		if _, refused := errors.AsType[*OpenVINORefusalError](buildErr); !refused {
			o.logReloadFailure(registryID, buildErr) // old keeps serving
		}
		return nil, buildErr
	}

	// Read the serving instance and run the family refusal check, both unlocked (old
	// keeps serving). An orphaned entry (a concurrent Delete/Unload) closes next.
	entry.mu.Lock()
	old := entry.instance
	entry.mu.Unlock()
	if old == nil {
		o.closeDiscardedReloadInstance(registryID, next)
		return nil, o.orphanReloadResult()
	}
	if opts.check != nil {
		if cerr := opts.check(old, next); cerr != nil {
			o.closeDiscardedReloadInstance(registryID, next)
			o.logReloadFailure(registryID, cerr) // refused; old keeps serving
			return nil, cerr
		}
	}

	// Warm up the private instance under inferenceMu, except for the v2.4 anchor. The in-place
	// v2.4 reload never warmed up or re-recorded RSS (it served the fresh classifier
	// cold and left modelRSS[v24] at its startup value), so PR3 skips warm-up+RSS for
	// the v2.4 anchor to stay byte-identical. Every other model warms up exactly as before,
	// serialized behind live inference on inferenceMu (bounded by warmupTimeout).
	cand := &reloadCandidate{next: next}
	input := silentInput(next.Spec())
	var warmedUp bool
	if recordRSS {
		func() {
			o.inferenceMu.Lock()
			defer o.inferenceMu.Unlock()
			// Remember the serving model's figure: the warm-up overwrites it, and a
			// refused swap must put it back. Read under inferenceMu, the lock the warm-up
			// writers hold, so a warm-up that just finished is not missed.
			o.rssMu.Lock()
			cand.prevRSS, cand.hadPrevRSS = o.modelRSS[registryID]
			o.rssMu.Unlock()
			warmedUp = o.warmupAndRecordRSS(registryID, before, next, input)
		}()
	}

	// Probe inference latency on the private instance (secondaries and the v2.4
	// anchor alike). Each run takes only inferenceMu: entry.mu guards the serving
	// instance and must not be held. The result is stored after the swap succeeds.
	// The anchor skipped the warm-up, and a failed warm-up may not have run the
	// lazy allocation, so in both cases the probe starts with an untimed run.
	// A warm-up that tripped the OpenVINO GPU fault latch skips the probe: the
	// instance is dead and the swap step refuses it.
	if !builtOnFailedOpenVINOGPU(next) {
		cand.probed, cand.probeOK = o.probeLatency(registryID, next, input, warmedUp, func(run func()) bool {
			o.inferenceMu.Lock()
			defer o.inferenceMu.Unlock()
			run()
			return true
		})
	}

	// Describe the private instance for the diagnostic snapshot before any lock is
	// taken: NumSpecies can take the instance's own lock, which must not nest inside
	// the runtime-snapshot leaf lock. Published with the swap, never on a failed or
	// orphaned reload.
	cand.snap = newModelRuntimeSnapshot(registryID, next, configuredThreadsFor(registryID, settings, opts.threads))
	return cand, nil
}

// builtOnFailedOpenVINOGPU reports whether inst runs on an OpenVINO GPU device
// while the process-wide OpenVINO GPU fault latch is tripped, so the instance is
// dead on arrival: its native calls fail fast and it can detect nothing. It is
// generic over any ModelInstance, so any path that holds a freshly built instance
// can use it. A nil instance reports false.
func builtOnFailedOpenVINOGPU(inst ModelInstance) bool {
	if inst == nil {
		return false
	}
	if faulted, _ := ovGPUFault(); !faulted {
		return false
	}
	device, backend, _ := inst.RuntimeInfo()
	return backend == BackendOpenVINO && inference.OpenVINOIsGPUDevice(device)
}

// restoreModelRSS puts back a model's recorded RSS figure, or removes it when had
// is false (the model had none before the reload's warm-up recorded one).
func (o *Orchestrator) restoreModelRSS(registryID string, prev int64, had bool) {
	o.rssMu.Lock()
	defer o.rssMu.Unlock()
	if had {
		o.modelRSS[registryID] = prev
		return
	}
	delete(o.modelRSS, registryID)
}

// closeDiscardedReloadInstance closes a freshly built instance that will not be
// published (a refusal or an orphaned entry), logging a close failure rather than
// leaking the native session.
func (o *Orchestrator) closeDiscardedReloadInstance(registryID string, inst ModelInstance) {
	if cerr := inst.Close(); cerr != nil {
		GetLogger().Warn("failed to close unpublished model instance after reload",
			logger.String("registry_id", registryID),
			logger.Error(cerr))
	}
}

// orphanReloadResult reports why an in-flight reload found its entry detached at swap time.
// If the whole orchestrator was torn down (o.models == nil, a Delete racing the build/warm-up),
// it returns the "orchestrator has been deleted" error the former in-place reload returned from
// its post-reload re-check, so a caller relying on the error (a settings save) is not told the
// reload succeeded when nothing was reloaded. A single model unloaded out from under the reload
// (o.models != nil) is benign: there is nothing to reload and no error.
func (o *Orchestrator) orphanReloadResult() error {
	o.mu.RLock()
	deleted := o.models == nil
	o.mu.RUnlock()
	if deleted {
		return errors.Newf("orchestrator has been deleted, cannot reload model").
			Component("classifier.orchestrator").
			Category(errors.CategorySystem).
			Build()
	}
	return nil
}

// logReloadFailure emits the operational warning that the in-place rollback logged, so a
// failed reload that left the previous model serving is not mistaken for a dead detector.
// Gated to the v2.4 anchor: ReloadSecondaryModels logs its own per-entry build failure, so
// logging here for a secondary would double up.
func (o *Orchestrator) logReloadFailure(registryID string, err error) {
	if registryID != RegistryIDBirdNETV24 {
		return
	}
	GetLogger().Warn("BirdNET model reload failed; keeping the previous model instance",
		logger.String("model_id", registryID),
		logger.Error(err))
}

// v24ReloadBuilder builds a fresh BirdNET v2.4 instance from the reload's private settings
// clone. It discards the pathResolution (a reload never rewrites paths, like the secondary
// builders) and ignores the thread count (NewBirdNET reads settings.BirdNET.Threads).
func v24ReloadBuilder(o *Orchestrator, settings *conf.Settings, _ int) (ModelInstance, error) {
	bn, _, err := o.buildBirdNETV24(settings)
	if err != nil {
		// Tag the failure operation=reload_model so a build error during a hot reload
		// (unreadable labels, a bad model file, an unknown birdnet.version) keeps the same
		// telemetry grouping the deleted in-place reload attached; NewBirdNET's own error
		// context does not carry it. The underlying message (e.g. "unknown BirdNET version:
		// X") is preserved.
		return nil, errors.New(err).
			Component("birdnet").
			Category(errors.CategoryModelInit).
			Context("operation", "reload_model").
			Build()
	}
	return bn, nil
}

// variantSwapBuilder returns the build-then-swap builder for a within-model variant
// swap of registryID: the v2.4 anchor builder for the permanent model, else the
// OV-capable secondary builder. ok=false for a family with no reload builder (Bat is
// single-variant so it never reaches a swap; BSG has no loader), so a swap of an
// unbuildable loaded family is refused before anything is swapped or unloaded.
func (o *Orchestrator) variantSwapBuilder(registryID string) (entryBuilder, bool) {
	if registryID == RegistryIDBirdNETV24 {
		return v24ReloadBuilder, true
	}
	build, ok := openvinoCapableSecondaryBuilders[registryID]
	return build, ok
}

// ReloadForVariantSwap rebuilds the loaded registryID model for a within-model variant
// swap (the gallery variant / "optimize" flow), accepting a changed or cleared model
// file that a settings hot-reload refuses: it passes no reloadCheck, so reloadEntry
// build-then-swaps the new variant and a failed build leaves the previous variant
// serving (gapless). Every family's within-model swap goes through this one path; it
// replaces the former v2.4-only variant-swap reload path. ModelManager.replaceVariant has
// already published the new variant's paths, so the builder resolves the new file. The
// v2.4 builder ignores the thread budget (NewBirdNET reads settings.BirdNET.Threads);
// secondary builders use it.
func (o *Orchestrator) ReloadForVariantSwap(registryID string) error {
	_, err := o.rebuildFromCurrentSettings(registryID, false)
	return err
}

// rebuildFromCurrentSettings build-then-swaps the loaded registryID model from the
// current settings with no reloadCheck: the path of a within-model variant swap, and of
// the recovery pass that moves a model off a failed OpenVINO GPU (onlyIfOnFailedGPU
// skips an entry that is no longer on it). A failed build leaves the previous instance
// serving. The v2.4 builder ignores the thread budget (NewBirdNET reads
// settings.BirdNET.Threads); the other builders use it. Every model except the anchor
// records the settings triplet it was built from. It returns an error when there are
// no settings.
func (o *Orchestrator) rebuildFromCurrentSettings(registryID string, onlyIfOnFailedGPU bool) (swapped bool, err error) {
	build, ok := o.variantSwapBuilder(registryID)
	if !ok {
		return false, errors.Newf("model %s has no variant-swap reload builder", registryID).
			Component("classifier.orchestrator").
			Category(errors.CategoryValidation).
			Context("registry_id", registryID).
			Build()
	}
	// Pin ONE settings snapshot for both the thread-budget lookup and the build, so a
	// concurrent settings change cannot hand the builder a budget from one snapshot and
	// content from another (reloadEntry uses opts.settings verbatim when non-nil). Mirrors
	// ReloadSecondaryModels; the clone is private, so the v2.4 builder's loadLabels never
	// mutates the published snapshot.
	settings := conf.CloneSettings(o.currentSettings())
	if settings == nil {
		return false, errors.Newf("no settings to rebuild model %s from", registryID).
			Component("classifier.orchestrator").
			Category(errors.CategorySystem).
			Context("registry_id", registryID).
			Build()
	}
	threads := o.computeThreadAllocation(settings)[registryID]
	if threads <= 0 {
		// A loaded secondary absent from settings.Models.Enabled is not keyed in the
		// allocation; fall back to the full budget, matching ReloadSecondaryModels and
		// LoadModel (inference is serialized by inferenceMu, so each model gets all threads).
		threads = settings.BirdNET.Threads
		if threads <= 0 {
			threads = runtime.NumCPU()
		}
	}
	opts := reloadOpts{settings: settings, threads: threads, onlyIfOnFailedGPU: onlyIfOnFailedGPU}
	if registryID != RegistryIDBirdNETV24 {
		// The rebuilt instance is built from these settings, so the entry's gate record
		// says so (ReloadSecondaryModels skips an entry already on the current triplet).
		triplet := secondaryTripletFor(settings)
		opts.backend = &triplet
	}
	return o.reloadEntry(registryID, build, opts)
}

// v24SettingsReloadCheck reproduces the reachable settings-reload refusals of the former
// reloadModelInternal(false) with byte-identical error texts and telemetry context. old and
// next are the serving and freshly built v2.4 instances.
//
// The switch mirrors reloadModelInternal's switch exactly, keyed on the RESOLVED model path
// (BirdNET.configuredModelPath() == primaryPath.resolved.model). Keying on the resolved path
// rather than a bare CustomPath comparison is load-bearing: clearing or losing the model file
// leaves next resolved onto the embedded baseline (np.resolved.model == "") with an empty
// CustomPath, which a bare CustomPath!=CustomPath case would misreport as "birdnet model file
// changed" instead of "no longer usable".
//
// One accepted deviation from strict byte-parity: with BOTH birdnet.version and a custom
// birdnet.modelpath set (an unusual dual config), editing the path emits "birdnet model file
// changed" here rather than the old version-branch's "model identity changed from BirdNET_V2.4
// to BirdNET_V2.4" (a clearer message). Both refuse identically and keep the old model serving,
// so the decision and the user outcome are unchanged.
func v24SettingsReloadCheck(old, next ModelInstance) error {
	ob, oOK := old.(*BirdNET)
	nb, nOK := next.(*BirdNET)
	if !oOK || !nOK {
		// Unreachable: the check is only wired to the v2.4 anchor. Accept rather than panic.
		return nil
	}
	oi, op := ob.identitySnapshot()
	ni, np := nb.identitySnapshot()

	switch {
	case ni.ID != oi.ID:
		// Unreachable in Phase 3: a fresh NewBirdNET only yields BirdNET_V2.4 (Tier 3/4) or
		// fails to build (Tier 2 other versions), so a successful build never changes the ID.
		// Kept to preserve reloadModelInternal's identity-change text for Phase 4, when the
		// range-filter anchor may be a different model.
		return errors.Newf("model identity changed from %s to %s: requires orchestrator restart", oi.ID, ni.ID).
			Component("birdnet").
			Category(errors.CategoryModelInit).
			Context("operation", "reload_model").
			Context("current_model", oi.ID).
			Context("requested_model", ni.ID).
			Build()
	case np.resolved.model != "":
		// A real model file is running: refuse only when the resolved CustomPath differs from
		// the serving one (a genuine file change). A recovered stale path resolves to the same
		// CustomPath and is accepted (the reload proceeds to the label/init steps).
		if ni.CustomPath != oi.CustomPath {
			return errors.Newf("birdnet model file changed from %q to %q: requires orchestrator restart", oi.CustomPath, ni.CustomPath).
				Component("birdnet").
				Category(errors.CategoryModelInit).
				Context("operation", "reload_model").
				Context("current_model_path", oi.CustomPath).
				Context("requested_model_path", ni.CustomPath).
				Build()
		}
	case op.resolved.model != "" && np.resolved.model == "":
		// The file this instance was RUNNING is gone from the configuration: the previous
		// resolution named a real file, this one resolves to the embedded baseline. Refuse so
		// the settings save fails loudly (the caller restarts the orchestrator) rather than
		// silently swapping the running detector onto the baseline.
		return errors.Newf("configured birdnet model file %q is no longer usable and no installed variant can replace it: requires orchestrator restart", nb.currentSettings().BirdNET.ModelPath).
			Component("birdnet").
			Category(errors.CategoryModelInit).
			Context("operation", "reload_model").
			Context("current_model_path", oi.CustomPath).
			Context("configured_model_path", nb.currentSettings().BirdNET.ModelPath).
			Build()
	}
	return nil
}
