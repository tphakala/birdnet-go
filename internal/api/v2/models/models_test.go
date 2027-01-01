package models

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/api/auth"
	"github.com/tphakala/birdnet-go/internal/api/v2/apitest"
	"github.com/tphakala/birdnet-go/internal/classifier"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/observability"
)

// TestModelsRouteRegistration verifies the models handler registers exactly the
// model endpoints, with the same methods and paths the monolithic facade used
// before the domain was extracted.
func TestModelsRouteRegistration(t *testing.T) {
	e := echo.New()
	core := apitest.NewCore(t, apitest.WithEcho(e))
	h := New(core, nil)

	h.RegisterRoutes(core.Group)

	expectedRoutes := []string{
		"GET /api/v2/models",
		"GET /api/v2/models/catalog",
		"GET /api/v2/models/regions",
		"GET /api/v2/models/species-coverage",
		"GET /api/v2/models/regions/:slug/map",
		"GET /api/v2/models/documents/:sha256",
		"GET /api/v2/models/installed",
		"POST /api/v2/models/install/:id",
		"POST /api/v2/models/reinstall/:id",
		"DELETE /api/v2/models/installed/:id",
		"GET /api/v2/models/install/:id/progress",
	}
	apitest.AssertRoutesRegistered(t, e, expectedRoutes)
}

// TestListModels_IncludesRegistryID verifies that ListModels returns, for every
// enabled model, both the config alias (id) and the classifier registry ID
// (registryId). The frontend joins registryId against the registry-ID
// defaultTargets served by GET /api/v2/system/inference to map default analysis
// targets back to the config aliases the source editors use (model de-privilege
// epic, Phase 4).
func TestListModels_IncludesRegistryID(t *testing.T) {
	// PublishTestSettings mutates the process-global settings snapshot, so this
	// test must not run in parallel. Publish AFTER NewCore, which installs its own
	// default snapshot, so ListModels (which reads conf.GetSettings()) observes the
	// enabled model list below.
	core := apitest.NewCore(t)
	h := New(core, nil)

	settings := &conf.Settings{}
	settings.Models.Enabled = []string{conf.ModelIDBirdNET}
	apitest.PublishTestSettings(t, settings)

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/api/v2/models", http.NoBody)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)

	require.NoError(t, h.ListModels(ctx))
	require.Equal(t, http.StatusOK, rec.Code)

	// Pin the on-the-wire key name: decoding into ModelListItem alone would
	// tolerate a JSON-tag typo symmetrically, so assert the literal key the
	// frontend join reads is present in the raw body.
	assert.Contains(t, rec.Body.String(), `"registryId"`)

	var items []ModelListItem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &items))
	require.NotEmpty(t, items, "enabling birdnet must list at least one model")

	var birdnet *ModelListItem
	for i := range items {
		assert.NotEmpty(t, items[i].RegistryID, "every listed model must carry a registryId join key (id=%q)", items[i].ID)
		if items[i].ID == conf.ModelIDBirdNET {
			birdnet = &items[i]
		}
	}
	require.NotNil(t, birdnet, "the enabled birdnet alias must be listed")
	assert.Equal(t, classifier.RegistryIDBirdNETV24, birdnet.RegistryID,
		"birdnet alias must map to the BirdNET v2.4 registry ID")
}

// TestListModels_ReportsTaxonGroup verifies that every listed model carries the
// registry taxon group, which is not the catalog category: the multi-taxa models
// are wildlife in the catalog but bird models in the registry. The source model
// list reads it to tell the bird model families apart.
func TestListModels_ReportsTaxonGroup(t *testing.T) {
	// Mutates the process-global settings snapshot: not parallel.
	core := apitest.NewCore(t)
	h := New(core, nil)

	settings := &conf.Settings{}
	settings.Models.Enabled = []string{
		conf.ModelIDBirdNET, conf.ModelIDBirdNETV3, conf.ModelIDBirdNETPlusV3,
		conf.ModelIDPerchV2, conf.ModelIDBat,
	}
	apitest.PublishTestSettings(t, settings)

	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/api/v2/models", http.NoBody)
	rec := httptest.NewRecorder()
	require.NoError(t, h.ListModels(e.NewContext(req, rec)))
	require.Equal(t, http.StatusOK, rec.Code)

	// Decode the literal wire key the frontend reads, not ModelListItem, so a
	// JSON-tag typo cannot pass symmetrically.
	var items []struct {
		ID         string `json:"id"`
		TaxonGroup string `json:"taxonGroup"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &items))

	got := make(map[string]string, len(items))
	for _, item := range items {
		got[item.ID] = item.TaxonGroup
	}
	assert.Equal(t, map[string]string{
		conf.ModelIDBirdNET:       string(classifier.TaxonGroupBird),
		conf.ModelIDBirdNETV3:     string(classifier.TaxonGroupBird),
		conf.ModelIDBirdNETPlusV3: string(classifier.TaxonGroupBird),
		conf.ModelIDPerchV2:       string(classifier.TaxonGroupBird),
		conf.ModelIDBat:           string(classifier.TaxonGroupBat),
	}, got)
}

// TestListModels_LabelsFromLiveRuntime verifies that the backend and precision
// come from the loaded instance (the runtime seam), not the static registry, that
// the name carries no backend suffix, that a model the seam does not list gets no
// runtime fields, and that an anonymous request on an auth-enabled instance does
// not receive the host-derived fields.
func TestListModels_LabelsFromLiveRuntime(t *testing.T) {
	// Mutates the process-global settings snapshot: not parallel.
	onnxInt8 := map[string]listedModelRuntime{classifier.RegistryIDBirdNETV24: {backend: "ONNX", precision: "INT8"}}
	tests := []struct {
		name          string
		authenticated bool
		withAuth      bool
		want          map[string]listedModelRuntime // by config alias
	}{
		{
			name: "loaded model reports the live backend and precision, an unlisted one none",
			want: map[string]listedModelRuntime{
				conf.ModelIDBirdNET: {backend: "ONNX", precision: "INT8"},
				conf.ModelIDPerchV2: {},
			},
		},
		{
			name:          "authenticated request on an auth-enabled instance gets the runtime fields",
			withAuth:      true,
			authenticated: true,
			want: map[string]listedModelRuntime{
				conf.ModelIDBirdNET: {backend: "ONNX", precision: "INT8"},
				conf.ModelIDPerchV2: {},
			},
		},
		{
			name:     "anonymous request on an auth-enabled instance gets no runtime fields",
			withAuth: true,
			want: map[string]listedModelRuntime{
				conf.ModelIDBirdNET: {},
				conf.ModelIDPerchV2: {},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core := apitest.NewCore(t)
			var authSvc auth.Service
			if tt.withAuth {
				authSvc = &stubAuth{authenticated: tt.authenticated}
			}
			h := New(core, authSvc)
			h.modelRuntime = func() map[string]listedModelRuntime { return onnxInt8 }

			settings := &conf.Settings{}
			settings.Models.Enabled = []string{conf.ModelIDBirdNET, conf.ModelIDPerchV2}
			apitest.PublishTestSettings(t, settings)

			e := echo.New()
			req := httptest.NewRequest(http.MethodGet, "/api/v2/models", http.NoBody)
			rec := httptest.NewRecorder()
			require.NoError(t, h.ListModels(e.NewContext(req, rec)))

			var items []ModelListItem
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &items))
			byID := make(map[string]ModelListItem, len(items))
			for i := range items {
				byID[items[i].ID] = items[i]
			}
			for id, want := range tt.want {
				item, ok := byID[id]
				require.True(t, ok, "model %q must be listed", id)
				assert.Equal(t, want, listedModelRuntime{backend: item.Backend, precision: item.Precision}, "runtime of %q", id)
				assert.NotContains(t, item.Name, "(", "name of %q must carry no backend suffix", id)
			}
		})
	}
}

// TestListModels_ReportsLoadState verifies the three load states: a model in the
// runtime seam is loaded, an enabled model with a recorded load error is failed,
// and an enabled model with neither is pending. The state is not host-derived, so
// an anonymous caller on an auth-enabled instance still receives it.
func TestListModels_ReportsLoadState(t *testing.T) {
	// Mutates the process-global settings snapshot: not parallel.
	runtime := map[string]listedModelRuntime{classifier.RegistryIDBirdNETV24: {backend: "ONNX"}}
	loadErrors := map[string]string{classifier.RegistryIDPerchV2: "load failed"}
	tests := []struct {
		name     string
		enabled  []string
		withAuth bool
		want     map[string]string // state by config alias
	}{
		{
			name:    "loaded, failed and pending",
			enabled: []string{conf.ModelIDBirdNET, conf.ModelIDPerchV2, conf.ModelIDBat},
			want: map[string]string{
				conf.ModelIDBirdNET: ModelStateLoaded,
				conf.ModelIDPerchV2: ModelStateFailed,
				conf.ModelIDBat:     ModelStatePending,
			},
		},
		{
			name:     "an anonymous caller on an auth-enabled instance still gets the state",
			enabled:  []string{conf.ModelIDBirdNET, conf.ModelIDPerchV2},
			withAuth: true,
			want: map[string]string{
				conf.ModelIDBirdNET: ModelStateLoaded,
				conf.ModelIDPerchV2: ModelStateFailed,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core := apitest.NewCore(t)
			var authSvc auth.Service
			if tt.withAuth {
				authSvc = &stubAuth{}
			}
			h := New(core, authSvc)
			h.modelRuntime = func() map[string]listedModelRuntime { return runtime }
			h.loadErrors = func() map[string]string { return loadErrors }

			settings := &conf.Settings{}
			settings.Models.Enabled = tt.enabled
			apitest.PublishTestSettings(t, settings)

			e := echo.New()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v2/models", http.NoBody)
			require.NoError(t, h.ListModels(e.NewContext(req, rec)))

			var items []ModelListItem
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &items))
			got := make(map[string]string, len(items))
			for i := range items {
				got[items[i].ID] = items[i].State
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestListModels_ReportsFailureReason verifies that a model in the failed state
// with a recorded OpenVINO reason code carries it as failureReason, and that the
// field is withheld from an anonymous caller on an auth-enabled instance (it
// describes the host) and from a model that is loaded, pending or has no
// recorded reason.
func TestListModels_ReportsFailureReason(t *testing.T) {
	// Mutates the process-global settings snapshot: not parallel.
	runtime := map[string]listedModelRuntime{classifier.RegistryIDBirdNETV24: {backend: "ONNX"}}
	loadErrors := map[string]string{
		classifier.RegistryIDBirdNETV24: "stale",
		classifier.RegistryIDPerchV2:    "load failed",
	}
	reasons := map[string]string{
		classifier.RegistryIDBirdNETV24: "openvino.gpu_failed",
		classifier.RegistryIDPerchV2:    "openvino.gpu_unavailable",
		// A reason without a load error is the pending state caught between the
		// handler's two reads of the orchestrator; it must not be reported.
		classifier.RegistryIDBat: "openvino.gpu_failed",
	}
	tests := []struct {
		name          string
		withAuth      bool
		authenticated bool
		want          map[string]string // failureReason by config alias
	}{
		{
			name: "only the failed model with a reason carries it",
			want: map[string]string{
				conf.ModelIDBirdNET: "",
				conf.ModelIDPerchV2: "openvino.gpu_unavailable",
				conf.ModelIDBat:     "",
			},
		},
		{
			name:     "an anonymous caller on an auth-enabled instance gets none",
			withAuth: true,
			want: map[string]string{
				conf.ModelIDBirdNET: "",
				conf.ModelIDPerchV2: "",
				conf.ModelIDBat:     "",
			},
		},
		{
			name:          "an authenticated caller on an auth-enabled instance gets the reason",
			withAuth:      true,
			authenticated: true,
			want: map[string]string{
				conf.ModelIDBirdNET: "",
				conf.ModelIDPerchV2: "openvino.gpu_unavailable",
				conf.ModelIDBat:     "",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core := apitest.NewCore(t)
			var authSvc auth.Service
			if tt.withAuth {
				authSvc = &stubAuth{authenticated: tt.authenticated}
			}
			h := New(core, authSvc)
			h.modelRuntime = func() map[string]listedModelRuntime { return runtime }
			h.loadErrors = func() map[string]string { return loadErrors }
			h.loadFailureReasons = func() map[string]string { return reasons }

			settings := &conf.Settings{}
			settings.Models.Enabled = []string{conf.ModelIDBirdNET, conf.ModelIDPerchV2, conf.ModelIDBat}
			apitest.PublishTestSettings(t, settings)

			e := echo.New()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v2/models", http.NoBody)
			require.NoError(t, h.ListModels(e.NewContext(req, rec)))

			var items []ModelListItem
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &items))
			got := make(map[string]string, len(items))
			for i := range items {
				got[items[i].ID] = items[i].FailureReason
			}
			assert.Equal(t, tt.want, got)

			// The decoded items cannot pin the wire key, so check the raw body: the
			// key is present once per reported reason and absent otherwise.
			reported := 0
			for _, reason := range tt.want {
				if reason != "" {
					reported++
					assert.Contains(t, rec.Body.String(), `"failureReason":"`+reason+`"`)
				}
			}
			assert.Equal(t, reported, strings.Count(rec.Body.String(), `"failureReason"`))
		})
	}
}

// TestLiveLoadFailureReasons_NoProcessor verifies that without a processor there
// are no failure reasons.
func TestLiveLoadFailureReasons_NoProcessor(t *testing.T) {
	core := apitest.NewCore(t)
	core.Processor = nil
	assert.Empty(t, New(core, nil).liveLoadFailureReasons())
}

// TestAnnounceModelListChange verifies that, without an injected seam, the
// announcement is a topology broadcast on the metrics store that subscribers
// receive, and that a missing metrics store is not an error.
func TestAnnounceModelListChange(t *testing.T) {
	core := apitest.NewCore(t)
	h := New(core, nil)

	core.MetricsStore = nil
	assert.NotPanics(t, h.announceModelListChange)

	store := observability.NewMemoryStore(1)
	core.MetricsStore = store
	signal, cancel := store.SubscribeTopology()
	t.Cleanup(cancel)
	h.announceModelListChange()
	select {
	case <-signal:
	default:
		t.Fatal("the announcement must reach a topology subscriber")
	}
}

// TestLiveLoadErrors_NoProcessor verifies that without a processor there are no
// load errors, so an enabled model that is not loaded reads as pending.
func TestLiveLoadErrors_NoProcessor(t *testing.T) {
	core := apitest.NewCore(t)
	core.Processor = nil
	assert.Empty(t, New(core, nil).liveLoadErrors())
}

// TestMergeModelRuntime verifies that the live instance's backend and precision
// replace the loaded model's own info only when non-empty, and that a missing
// instance source leaves the info values in place.
func TestMergeModelRuntime(t *testing.T) {
	t.Parallel()
	infos := []classifier.ModelInfo{
		{ID: "a", Backend: "TFLite", Quantization: classifier.QuantizationFP32},
		{ID: "b", Backend: "ONNX", Quantization: classifier.QuantizationFP16},
	}
	live := func(id string) (backend, precision string) {
		if id == "a" {
			return "OpenVINO", ""
		}
		return "", ""
	}

	withLive := mergeModelRuntime(infos, live)
	assert.Equal(t, listedModelRuntime{backend: "OpenVINO", precision: "FP32"}, withLive["a"],
		"a live backend wins and an empty live precision keeps the info value")
	assert.Equal(t, listedModelRuntime{backend: "ONNX", precision: "FP16"}, withLive["b"],
		"an instance reporting nothing keeps the info values")

	withoutLive := mergeModelRuntime(infos, nil)
	assert.Equal(t, listedModelRuntime{backend: "TFLite", precision: "FP32"}, withoutLive["a"])
}

// TestLiveModelRuntime_NothingLoaded verifies that no model is reported as loaded
// without a model manager, or with a manager that has no orchestrator.
func TestLiveModelRuntime_NothingLoaded(t *testing.T) {
	core := apitest.NewCore(t)
	core.ModelManager = nil
	assert.Empty(t, New(core, nil).liveModelRuntime())

	core.ModelManager = classifier.NewModelManager(t.TempDir(), nil, nil)
	assert.Empty(t, New(core, nil).liveModelRuntime())
}

// TestInstallModel_RejectsHiddenEntries verifies that hidden, foundation-only
// catalog entries (e.g. bsg-finland) cannot be installed or reinstalled by ID.
func TestInstallModel_RejectsHiddenEntries(t *testing.T) {
	core := apitest.NewCore(t)
	h := New(core, nil)
	e := echo.New()

	hiddenIDs := []string{"bsg-finland"}
	for _, id := range hiddenIDs {
		t.Run(id, func(t *testing.T) {
			// Install must be rejected with 404 before touching the model manager.
			req := httptest.NewRequest(http.MethodPost, "/api/v2/models/install/"+id, http.NoBody)
			rec := httptest.NewRecorder()
			ctx := e.NewContext(req, rec)
			ctx.SetParamNames("id")
			ctx.SetParamValues(id)
			require.NoError(t, h.InstallModel(ctx))
			assert.Equal(t, http.StatusNotFound, rec.Code, "install of hidden entry %q must be rejected", id)
			assert.Contains(t, rec.Body.String(), "not available for installation")

			// Reinstall must be rejected the same way.
			req = httptest.NewRequest(http.MethodPost, "/api/v2/models/reinstall/"+id, http.NoBody)
			rec = httptest.NewRecorder()
			ctx = e.NewContext(req, rec)
			ctx.SetParamNames("id")
			ctx.SetParamValues(id)
			require.NoError(t, h.ReinstallModel(ctx))
			assert.Equal(t, http.StatusNotFound, rec.Code, "reinstall of hidden entry %q must be rejected", id)
			assert.Contains(t, rec.Body.String(), "not available for installation")
		})
	}
}

// TestReinstallModel_RejectsPermanentEntry verifies that the permanent, now-visible
// BirdNET v2.4 entry cannot be reinstalled: its BuiltIn baseline has no downloadable
// files, and a DFT variant is acquired by swapping to it via install, not reinstall.
func TestReinstallModel_RejectsPermanentEntry(t *testing.T) {
	core := apitest.NewCore(t)
	h := New(core, nil)
	e := echo.New()

	req := httptest.NewRequest(http.MethodPost, "/api/v2/models/reinstall/birdnet-v2.4", http.NoBody)
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	ctx.SetParamNames("id")
	ctx.SetParamValues("birdnet-v2.4")
	require.NoError(t, h.ReinstallModel(ctx))
	assert.Equal(t, http.StatusConflict, rec.Code, "reinstall of the permanent v2.4 entry must be refused")
	assert.Contains(t, rec.Body.String(), "cannot be reinstalled")
}
