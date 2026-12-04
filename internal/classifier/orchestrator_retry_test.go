package classifier

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/conf/conftest"
	"github.com/tphakala/birdnet-go/internal/errors"
)

// stubModelLoader replaces the loader for registryID for the test and restores it
// on cleanup. The stub counts calls and either registers a mock instance or fails.
//
// The tests in this file stub only models that take no part in range filtering
// (ParticipatesInRangeFilter is false, for example BSG and BSG_BAT). LoadModel and
// UnloadModel rebuild the range filter and the name resolver for a participant, and
// that rebuild is a full pass over the embedded OpenFauna dataset, which the
// properties pinned here (failure key, retry order, retry gating) do not read.
// Keep the mock's default label (it carries a common name) for the same reason: a
// scientific-only label makes the species index build run a batch lookup in that
// dataset.
func stubModelLoader(t *testing.T, registryID string, calls *atomic.Int32, fail *atomic.Bool) {
	t.Helper()
	orig, had := modelLoaders[registryID]
	modelLoaders[registryID] = func(o *Orchestrator, _ int) error {
		calls.Add(1)
		if fail.Load() {
			return errors.NewStd("simulated load failure")
		}
		o.models[registryID] = &modelEntry{instance: &mockModelInstance{id: registryID}}
		return nil
	}
	t.Cleanup(func() {
		if had {
			modelLoaders[registryID] = orig
		} else {
			delete(modelLoaders, registryID)
		}
	})
}

// TestRetryFailedLoadsForBackendChange pins that a model whose load failed is
// retried when the inference settings differ from the ones it failed under, and
// only then.
func TestRetryFailedLoadsForBackendChange(t *testing.T) {
	// Not parallel: swaps modelLoaders and the global settings snapshot.
	isolateTestConfig(t)

	settings := conftest.GetTestSettings()
	settings.Models.Enabled = []string{}
	settings.BirdNET.Backend = conf.BackendPrefAuto
	conftest.SetTestSettings(settings)
	t.Cleanup(func() { conftest.SetTestSettings(nil) })

	o, err := NewOrchestrator(settings)
	require.NoError(t, err)
	t.Cleanup(o.Delete)

	var bsgBatCalls, bsgCalls atomic.Int32
	var bsgBatFail, bsgFail atomic.Bool
	stubModelLoader(t, RegistryIDBSGBat, &bsgBatCalls, &bsgBatFail)
	stubModelLoader(t, RegistryIDBSG, &bsgCalls, &bsgFail)

	withBackend := func(backend string, ids ...string) {
		s := conftest.GetTestSettings()
		s.BirdNET.Backend = backend
		s.Models.Enabled = ids
		conftest.SetTestSettings(s)
	}

	// BSG_BAT fails under backend auto, BSG under onnx.
	withBackend(conf.BackendPrefAuto, conf.ModelIDBSGBat, conf.ModelIDBSG)
	o.recordLoadFailure(RegistryIDBSGBat, errors.NewStd("boom"))
	withBackend(conf.BackendPrefONNX, conf.ModelIDBSGBat, conf.ModelIDBSG)
	o.recordLoadFailure(RegistryIDBSG, errors.NewStd("boom"))

	loaded := o.RetryFailedLoadsForBackendChange()
	assert.Equal(t, []string{RegistryIDBSGBat}, loaded, "only the model that failed under other settings is retried")
	assert.True(t, o.IsModelLoaded(RegistryIDBSGBat))
	assert.False(t, o.IsModelLoaded(RegistryIDBSG))
	assert.EqualValues(t, 1, bsgBatCalls.Load())
	assert.Zero(t, bsgCalls.Load())
	assert.NotContains(t, o.LoadErrors(), RegistryIDBSGBat, "a successful retry clears the record")

	assert.Empty(t, o.RetryFailedLoadsForBackendChange(), "a second retry under unchanged settings does nothing")
	assert.Zero(t, bsgCalls.Load())

	// A disabled model is not retried even when its key differs.
	withBackend(conf.BackendPrefOpenVINO, conf.ModelIDBSGBat)
	assert.Empty(t, o.RetryFailedLoadsForBackendChange())
	assert.Zero(t, bsgCalls.Load(), "a disabled model is not retried")

	// A retry that fails again records the new key, so the next retry does nothing.
	bsgFail.Store(true)
	withBackend(conf.BackendPrefOpenVINO, conf.ModelIDBSGBat, conf.ModelIDBSG)
	assert.Empty(t, o.RetryFailedLoadsForBackendChange())
	assert.EqualValues(t, 1, bsgCalls.Load())
	assert.Empty(t, o.RetryFailedLoadsForBackendChange())
	assert.EqualValues(t, 1, bsgCalls.Load(), "the failed retry recorded the current key")
}

// TestRecordLoadFailure_KeyIsTakenBeforeTheLoad pins that a failure is stamped with the
// settings the load started under, not the ones current when it failed. A settings change
// that lands while a load is still running must leave that failure retryable.
func TestRecordLoadFailure_KeyIsTakenBeforeTheLoad(t *testing.T) {
	// Not parallel: swaps modelLoaders and the global settings snapshot.
	isolateTestConfig(t)

	// Construct with nothing enabled so no production loader runs before the stub.
	settings := conftest.GetTestSettings()
	settings.Models.Enabled = []string{}
	settings.BirdNET.Backend = conf.BackendPrefAuto
	conftest.SetTestSettings(settings)
	t.Cleanup(func() { conftest.SetTestSettings(nil) })

	o, err := NewOrchestrator(settings)
	require.NoError(t, err)
	t.Cleanup(o.Delete)

	var calls atomic.Int32
	orig, had := modelLoaders[RegistryIDBSGBat]
	modelLoaders[RegistryIDBSGBat] = func(orc *Orchestrator, _ int) error {
		if calls.Add(1) == 1 {
			// The user saves a new backend while this load is still running, then it fails.
			changed := conftest.GetTestSettings()
			changed.Models.Enabled = []string{conf.ModelIDBSGBat}
			changed.BirdNET.Backend = conf.BackendPrefONNX
			conftest.SetTestSettings(changed)
			return errors.NewStd("simulated load failure")
		}
		orc.models[RegistryIDBSGBat] = &modelEntry{instance: &mockModelInstance{id: RegistryIDBSGBat}}
		return nil
	}
	t.Cleanup(func() {
		if had {
			modelLoaders[RegistryIDBSGBat] = orig
		} else {
			delete(modelLoaders, RegistryIDBSGBat)
		}
	})

	enabled := conftest.GetTestSettings()
	enabled.Models.Enabled = []string{conf.ModelIDBSGBat}
	conftest.SetTestSettings(enabled)

	require.Error(t, o.LoadModel(RegistryIDBSGBat))
	require.EqualValues(t, 1, calls.Load())

	assert.Equal(t, []string{RegistryIDBSGBat}, o.RetryFailedLoadsForBackendChange(),
		"the load never ran under the new backend, so the settings change must retry it")
}

// TestRetryFailedLoadsForBackendChange_RechecksCandidateMidRetry pins that the retry
// re-checks each candidate just before loading it: a model disabled, or loaded by another
// path, while an earlier candidate was loading is not loaded again or reported as retried.
func TestRetryFailedLoadsForBackendChange_RechecksCandidateMidRetry(t *testing.T) {
	// Not parallel: swaps modelLoaders and the global settings snapshot.
	isolateTestConfig(t)

	// Construct with nothing enabled so no production loader runs before the stubs;
	// each case enables the models itself.
	settings := conftest.GetTestSettings()
	settings.Models.Enabled = []string{}
	settings.BirdNET.Backend = conf.BackendPrefAuto
	conftest.SetTestSettings(settings)
	t.Cleanup(func() { conftest.SetTestSettings(nil) })

	o, err := NewOrchestrator(settings)
	require.NoError(t, err)
	t.Cleanup(o.Delete)

	cases := []struct {
		name string
		// during runs inside the BSG load, which comes first in ID order.
		during func(orc *Orchestrator)
		// wantBSGBatLoaded is whether BSG_BAT ends up loaded (by the other path).
		wantBSGBatLoaded bool
	}{
		{"disabled", func(*Orchestrator) {
			changed := conftest.GetTestSettings()
			changed.Models.Enabled = []string{conf.ModelIDBSG}
			changed.BirdNET.Backend = conf.BackendPrefOpenVINO
			conftest.SetTestSettings(changed)
		}, false},
		{"loaded by another path", func(orc *Orchestrator) {
			orc.models[RegistryIDBSGBat] = &modelEntry{instance: &mockModelInstance{id: RegistryIDBSGBat}}
		}, true},
		{"settings back to the ones it failed under", func(*Orchestrator) {
			changed := conftest.GetTestSettings()
			changed.Models.Enabled = []string{conf.ModelIDBSG, conf.ModelIDBSGBat}
			changed.BirdNET.Backend = conf.BackendPrefAuto
			conftest.SetTestSettings(changed)
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bsgBatCalls, bsgCalls atomic.Int32
			var noFail atomic.Bool
			stubModelLoader(t, RegistryIDBSGBat, &bsgBatCalls, &noFail)
			origBSG, hadBSG := modelLoaders[RegistryIDBSG]
			modelLoaders[RegistryIDBSG] = func(orc *Orchestrator, _ int) error {
				bsgCalls.Add(1)
				tc.during(orc)
				orc.models[RegistryIDBSG] = &modelEntry{instance: &mockModelInstance{id: RegistryIDBSG}}
				return nil
			}
			t.Cleanup(func() {
				if hadBSG {
					modelLoaders[RegistryIDBSG] = origBSG
				} else {
					delete(modelLoaders, RegistryIDBSG)
				}
				require.NoError(t, o.UnloadModel(RegistryIDBSG))
				if tc.wantBSGBatLoaded {
					require.NoError(t, o.UnloadModel(RegistryIDBSGBat))
				}
				for _, id := range []string{RegistryIDBSGBat, RegistryIDBSG} {
					o.modelLoadErrors.Delete(id)
					o.modelUnloaded.Delete(id)
				}
				conftest.SetTestSettings(settings)
			})

			o.recordLoadFailure(RegistryIDBSG, errors.NewStd("boom"))
			o.recordLoadFailure(RegistryIDBSGBat, errors.NewStd("boom"))
			changed := conftest.GetTestSettings()
			changed.Models.Enabled = []string{conf.ModelIDBSG, conf.ModelIDBSGBat}
			changed.BirdNET.Backend = conf.BackendPrefOpenVINO
			conftest.SetTestSettings(changed)

			loaded := o.RetryFailedLoadsForBackendChange()
			assert.Equal(t, []string{RegistryIDBSG}, loaded, "only the candidate that was still wanted is retried")
			assert.EqualValues(t, 1, bsgCalls.Load())
			assert.Zero(t, bsgBatCalls.Load(), "the BSG_BAT loader must not run")
			assert.Equal(t, tc.wantBSGBatLoaded, o.IsModelLoaded(RegistryIDBSGBat))
		})
	}
}

// TestRetryFailedLoadsForBackendChange_KeyFieldsAndOrder pins that each inference settings
// field in the failure key makes a failed model retryable on its own, and that several
// failed models are retried in registry ID order.
func TestRetryFailedLoadsForBackendChange_KeyFieldsAndOrder(t *testing.T) {
	// Not parallel: swaps modelLoaders and the global settings snapshot.
	isolateTestConfig(t)

	settings := conftest.GetTestSettings()
	settings.Models.Enabled = []string{conf.ModelIDBSGBat, conf.ModelIDBSG}
	conftest.SetTestSettings(settings)
	t.Cleanup(func() { conftest.SetTestSettings(nil) })

	var bsgBatCalls, bsgCalls atomic.Int32
	var noFail atomic.Bool
	stubModelLoader(t, RegistryIDBSGBat, &bsgBatCalls, &noFail)
	stubModelLoader(t, RegistryIDBSG, &bsgCalls, &noFail)

	changes := []struct {
		name   string
		mutate func(*conf.Settings)
	}{
		{"backend", func(s *conf.Settings) { s.BirdNET.Backend = conf.BackendPrefOpenVINO }},
		{"OpenVINO device", func(s *conf.Settings) { s.BirdNET.OpenVINODevice = conf.OVDeviceCPU }},
		{"OpenVINO path", func(s *conf.Settings) { s.BirdNET.OpenVINOPath = "/opt/openvino/lib" }},
		{"threads", func(s *conf.Settings) { s.BirdNET.Threads = 7 }},
		{"ONNX Runtime path", func(s *conf.Settings) { s.BirdNET.ONNXRuntimePath = "/opt/onnx/lib" }},
	}
	for _, tc := range changes {
		t.Run(tc.name, func(t *testing.T) {
			// A fresh orchestrator per case: the retry order comes from ranging a map whose
			// iteration order differs per map, so one map would hide a missing sort.
			// It is built with nothing enabled, so construction does not call the stub loaders.
			none := conf.CloneSettings(settings)
			none.Models.Enabled = []string{}
			conftest.SetTestSettings(none)
			o, err := NewOrchestrator(none)
			require.NoError(t, err)
			t.Cleanup(o.Delete)
			conftest.SetTestSettings(settings)

			// Both models fail under the current settings, then one field changes.
			o.recordLoadFailure(RegistryIDBSGBat, errors.NewStd("boom"))
			o.recordLoadFailure(RegistryIDBSG, errors.NewStd("boom"))
			assert.Empty(t, o.RetryFailedLoadsForBackendChange(), "unchanged settings retry nothing")

			next := conf.CloneSettings(settings)
			tc.mutate(next)
			conftest.SetTestSettings(next)
			t.Cleanup(func() { conftest.SetTestSettings(settings) })

			assert.Equal(t, []string{RegistryIDBSG, RegistryIDBSGBat}, o.RetryFailedLoadsForBackendChange(),
				"a change to %s retries every failed model, in registry ID order", tc.name)
		})
	}
}

// TestLoadEnabledModels_FailureKeyIsTakenBeforeTheLoad pins the startup path of the same rule:
// a settings change that lands while an enabled model is loading at construction must leave the
// failed model retryable, not stamp it with settings it never ran under.
func TestLoadEnabledModels_FailureKeyIsTakenBeforeTheLoad(t *testing.T) {
	// Not parallel: swaps modelLoaders and the global settings snapshot.
	isolateTestConfig(t)

	settings := conftest.GetTestSettings()
	settings.Models.Enabled = []string{conf.ModelIDBSGBat}
	settings.BirdNET.Backend = conf.BackendPrefAuto
	conftest.SetTestSettings(settings)
	t.Cleanup(func() { conftest.SetTestSettings(nil) })

	var calls atomic.Int32
	orig, had := modelLoaders[RegistryIDBSGBat]
	modelLoaders[RegistryIDBSGBat] = func(orc *Orchestrator, _ int) error {
		if calls.Add(1) == 1 {
			// The user saves a new backend while this startup load is running, then it fails.
			changed := conftest.GetTestSettings()
			changed.Models.Enabled = []string{conf.ModelIDBSGBat}
			changed.BirdNET.Backend = conf.BackendPrefONNX
			conftest.SetTestSettings(changed)
			return errors.NewStd("simulated load failure")
		}
		orc.models[RegistryIDBSGBat] = &modelEntry{instance: &mockModelInstance{id: RegistryIDBSGBat}}
		return nil
	}
	t.Cleanup(func() {
		if had {
			modelLoaders[RegistryIDBSGBat] = orig
		} else {
			delete(modelLoaders, RegistryIDBSGBat)
		}
	})

	o, err := NewOrchestrator(settings)
	require.NoError(t, err)
	t.Cleanup(o.Delete)
	require.EqualValues(t, 1, calls.Load(), "construction must have tried the load once")

	assert.Equal(t, []string{RegistryIDBSGBat}, o.RetryFailedLoadsForBackendChange(),
		"the startup load never ran under the new backend, so the settings change must retry it")
}

// TestLoadEnabledModels_FailureKeyFollowsSettingsTheLoaderSaw pins that a startup load
// failure is stamped with the backend the loader ran under, not the snapshot the startup
// loop began with: a save that lands during an earlier model's load changes the backend
// the later loader sees, so going back to the original backend must retry that model.
func TestLoadEnabledModels_FailureKeyFollowsSettingsTheLoaderSaw(t *testing.T) {
	// Not parallel: swaps modelLoaders and the global settings snapshot.
	isolateTestConfig(t)

	enabled := []string{conf.ModelIDBSGBat, conf.ModelIDBSG}
	settings := conftest.GetTestSettings()
	settings.Models.Enabled = enabled
	settings.BirdNET.Backend = conf.BackendPrefAuto
	conftest.SetTestSettings(settings)
	t.Cleanup(func() { conftest.SetTestSettings(nil) })

	var mu sync.Mutex
	var order []string
	stub := func(id string) func(*Orchestrator, int) error {
		return func(orc *Orchestrator, _ int) error {
			mu.Lock()
			order = append(order, id)
			n := len(order)
			mu.Unlock()
			switch n {
			case 1:
				// The first startup load succeeds while the user saves another backend.
				changed := conftest.GetTestSettings()
				changed.Models.Enabled = enabled
				changed.BirdNET.Backend = conf.BackendPrefOpenVINO
				conftest.SetTestSettings(changed)
			case 2:
				return errors.NewStd("fails under the saved backend")
			}
			orc.models[id] = &modelEntry{instance: &mockModelInstance{id: id}}
			return nil
		}
	}
	for _, id := range []string{RegistryIDBSGBat, RegistryIDBSG} {
		orig, had := modelLoaders[id]
		modelLoaders[id] = stub(id)
		t.Cleanup(func() {
			if had {
				modelLoaders[id] = orig
			} else {
				delete(modelLoaders, id)
			}
		})
	}

	o, err := NewOrchestrator(settings)
	require.NoError(t, err)
	t.Cleanup(o.Delete)
	require.Len(t, order, 2, "construction must have tried both loads")
	failed := order[1]

	reverted := conftest.GetTestSettings()
	reverted.Models.Enabled = enabled
	reverted.BirdNET.Backend = conf.BackendPrefAuto
	conftest.SetTestSettings(reverted)

	assert.Equal(t, []string{failed}, o.RetryFailedLoadsForBackendChange(),
		"the model never loaded under the original backend, so going back to it must retry it")
}
