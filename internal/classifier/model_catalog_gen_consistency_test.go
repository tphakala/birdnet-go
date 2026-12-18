package classifier

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRegionalVariants_MatchManifest cross-checks every generated regional
// variant against the vendored acoustic-models manifest it was generated from.
// The CI drift gate (model-catalog-drift.yml) catches a stale generated file;
// this fast unit test additionally catches a hand-edit of the generated file that
// diverges from the manifest data (checksum, size, region, or model path), which
// a byte-level regeneration on a developer's machine might otherwise mask. A
// family's frozen older-release manifests (gen/manifests/releases) are read too,
// since the generator emits their builds as Legacy variants.
func TestRegionalVariants_MatchManifest(t *testing.T) {
	t.Parallel()

	// Derive the regional families from the catalog itself (an entry is regional
	// when any of its variants carries a Region), so a future third regional
	// family is covered without editing this test. The manifest filename follows
	// the vendoring convention: the HuggingFace repo's base name plus
	// ".models.json".
	type famCase struct {
		entryID      string
		manifestFile string
	}
	var cases []famCase
	for i := range EmbeddedCatalog {
		e := &EmbeddedCatalog[i]
		regional := false
		for j := range e.Variants {
			if e.Variants[j].Region != "" {
				regional = true
				break
			}
		}
		if !regional {
			continue
		}
		cases = append(cases, famCase{
			entryID:      e.ID,
			manifestFile: filepath.Join("gen", "manifests", path.Base(e.HuggingFaceRepo)+".models.json"),
		})
	}
	require.GreaterOrEqualf(t, len(cases), 3, "expected at least the birdnet-v3.0, perch-v2 and birdnet-plus-v3.0 regional families")

	for _, tc := range cases {
		t.Run(tc.entryID, func(t *testing.T) {
			t.Parallel()

			entry, ok := GetCatalogEntry(tc.entryID)
			require.Truef(t, ok, "catalog entry %q", tc.entryID)

			// Index generated regional variants by their model-file RemotePath.
			byModelPath := make(map[string]*CatalogVariant)
			for i := range entry.Variants {
				v := &entry.Variants[i]
				if v.Region == "" {
					continue
				}
				for j := range v.Files {
					if v.Files[j].Role == RoleModel {
						modelPath := v.Files[j].RemotePath
						require.NotContainsf(t, byModelPath, modelPath, "model path %q is carried by more than one variant", modelPath)
						byModelPath[modelPath] = v
					}
				}
			}

			regionalEntries := regionalManifestEntries(loadFamilyManifests(t, tc.manifestFile))
			for _, e := range regionalEntries {
				v, found := byModelPath[e.Path]
				require.Truef(t, found, "no generated variant carries model path %q", e.Path)
				assertRegionalVariantMatchesManifest(t, &entry, v, e)
			}
			assert.Lenf(t, byModelPath, len(regionalEntries), "%s must expose exactly one regional variant per manifest entry", tc.entryID)
		})
	}
}

// regionalManifestEntries returns the regional (region-sliced) models of the
// given manifests.
func regionalManifestEntries(manifests []*testManifest) []*testManifestModel {
	var out []*testManifestModel
	for _, manifest := range manifests {
		for i := range manifest.Models {
			if manifest.Models[i].Region != "" {
				out = append(out, &manifest.Models[i])
			}
		}
	}
	return out
}

// assertRegionalVariantMatchesManifest compares one generated regional variant
// with its manifest model.
func assertRegionalVariantMatchesManifest(t *testing.T, entry *CatalogEntry, v *CatalogVariant, e *testManifestModel) {
	t.Helper()
	assert.Equalf(t, e.Region, v.Region, "variant for %q must carry the manifest region slug", e.Path)

	var model *CatalogFile
	for j := range v.Files {
		if v.Files[j].Role == RoleModel {
			model = &v.Files[j]
		}
	}
	require.NotNil(t, model)
	assert.Equalf(t, e.SHA256, model.SHA256, "model checksum for %q", e.Path)
	assert.Equalf(t, e.SizeBytes, model.SizeBytes, "model size for %q", e.Path)
	require.NotNilf(t, e.Requirements, "manifest entry %q must carry requirements", e.Path)
	assert.Equalf(t, e.Requirements.MinRAMMB, v.Requirements.MinRAMMB, "RAM floor for %q", e.Path)

	// The generated variant ID is the manifest variant token joined to
	// the region slug, restated independently of the generator: bare for
	// Perch, BirdNET v3.0 and the BirdNET+ 3.0 release, carrying
	// "-<upstream_version>" for every later BirdNET+ release, and "-b<N>" for a
	// build above 1 (so build 1 keeps the id existing installs are recognised by).
	buildIDPart, buildFilePart := "", ""
	if e.Build > 1 {
		buildIDPart, buildFilePart = fmt.Sprintf("-b%d", e.Build), fmt.Sprintf("_b%d", e.Build)
	}
	wantID := e.Variant + buildIDPart + "@" + e.Region
	if entry.ID == "birdnet-plus-v3.0" && e.UpstreamVersion != "3.0" {
		wantID = e.Variant + "-" + e.UpstreamVersion + buildIDPart + "@" + e.Region
	}
	assert.Equalf(t, wantID, v.ID, "variant ID for %q", e.Path)
	require.GreaterOrEqualf(t, e.Build, 1, "manifest build of %q", e.Path)
	assert.Equalf(t, e.Build, VariantBuild(entry, v.ID), "build of variant %q", v.ID)

	// A BirdNET+ file name carries the entry's own release and build, so no
	// build can sit under another release's or build's name, and the variant
	// reports that release. A Perch file name carries the build the same way.
	switch entry.ID {
	case "birdnet-plus-v3.0":
		assert.Equalf(t, "birdnet_plus_v"+e.UpstreamVersion+"_"+e.Region+"_"+e.Variant+buildFilePart+".onnx", model.LocalName, "model LocalName for %q", e.Path)
		assert.Equalf(t, e.UpstreamVersion, variantVersion(entry, v.ID), "release of variant %q", v.ID)
	case "perch-v2":
		infix := map[string]string{"no-dft-fp32": "no_dft", "int8-arm": "int8_arm"}[e.Variant]
		assert.Equalf(t, "perch_v2_"+e.Region+"_"+infix+buildFilePart+".onnx", model.LocalName, "model LocalName for %q", e.Path)
	}

	// Precision, normalized the same way the generator does.
	assert.Equalf(t, normalizeManifestPrecision(e.Precision), v.Precision, "precision for %q", e.Path)

	// SpeciesCount: v3.0 supplies classes in the manifest; Perch omits it
	// and the region table fills it in, so there we only assert it is set.
	if e.Classes != nil {
		assert.Equalf(t, *e.Classes, v.SpeciesCount, "species count for %q", e.Path)
	} else {
		assert.Positivef(t, v.SpeciesCount, "species count for %q must be populated", e.Path)
	}

	// Arch is derived by the generator: the int8-arm build is aarch64-only.
	var wantArch []string
	if e.Variant == "int8-arm" {
		wantArch = []string{"aarch64"}
	}
	assert.ElementsMatchf(t, wantArch, v.Requirements.Arch, "arch for %q", e.Path)

	// Excludes pass through verbatim from the manifest requirements.
	assert.ElementsMatchf(t, e.Requirements.Excludes, v.Requirements.Excludes, "excludes for %q", e.Path)

	// Score calibration: every Perch regional entry carries the manifest's
	// value verbatim; the sigmoid-scored BirdNET v3.0 entries carry none.
	assertGeneratedScoreCalibration(t, entry.RegistryID == RegistryIDPerchV2, e.Path, e.ScoreCalibration, v.ScoreCalibration)
}

// TestGlobalVariants_MatchManifest cross-checks the hand-written global variants
// of every family with a vendored manifest (and its frozen older-release
// manifests) against it: each manifest model without a region must match a
// catalog variant by model path on checksum, size, RAM floor, backend support,
// benchmarks and labels file, and the family metadata (license, commercial
// use, species count and, when the manifest states one, channel) must equal the
// entry's. For an entry that carries per-variant releases, the entry's Version
// must be the manifest's current release and each global variant's release must
// be its manifest entry's upstream_version, so a forgotten Version at the next
// release fails here. It catches a mistyped hash or size in a hand-written entry,
// which the generator cannot see.
func TestGlobalVariants_MatchManifest(t *testing.T) {
	t.Parallel()

	checked := 0
	for i := range EmbeddedCatalog {
		entry := &EmbeddedCatalog[i]
		manifestFile := filepath.Join("gen", "manifests", path.Base(entry.HuggingFaceRepo)+".models.json")
		if _, err := os.Stat(manifestFile); err != nil {
			continue // no vendored manifest for this entry
		}
		checked++
		t.Run(entry.ID, func(t *testing.T) {
			t.Parallel()

			manifests := loadFamilyManifests(t, manifestFile)
			manifest := manifests[0]
			assert.Equal(t, entry.License, manifest.FamilyMeta.License, "license")
			assert.Equal(t, entry.CommercialUse, manifest.FamilyMeta.CommercialUse, "commercial use")
			assert.Equal(t, entry.SpeciesCount, manifest.FamilyMeta.SpeciesCount, "species count")
			if manifest.FamilyMeta.Channel != nil {
				wantChannel := entry.Channel
				if wantChannel == "" {
					wantChannel = ChannelStable
				}
				assert.Equal(t, wantChannel, *manifest.FamilyMeta.Channel, "channel")
			}

			byModelPath := make(map[string]*CatalogVariant)
			for j := range entry.Variants {
				v := &entry.Variants[j]
				for k := range v.Files {
					if v.Files[k].Role == RoleModel {
						modelPath := v.Files[k].RemotePath
						require.NotContainsf(t, byModelPath, modelPath, "model path %q is carried by more than one variant", modelPath)
						byModelPath[modelPath] = v
					}
				}
			}

			perVariantReleases := slices.ContainsFunc(entry.Variants, func(v CatalogVariant) bool { return v.Version != "" })
			if perVariantReleases {
				assert.Equal(t, manifest.FamilyMeta.CurrentVersion, entry.Version, "entry Version must be the manifest's current release")
			}

			global := 0
			for _, mf := range manifests {
				for j := range mf.Models {
					e := &mf.Models[j]
					if e.Region != "" {
						continue
					}
					global++
					v, found := byModelPath[e.Path]
					if !assert.Truef(t, found, "no catalog variant carries global model path %q", e.Path) {
						continue
					}
					assertGlobalVariantMatchesManifest(t, v, e)
					if perVariantReleases {
						assert.Equalf(t, e.UpstreamVersion, variantVersion(entry, v.ID), "release of global variant %q", v.ID)
					}
				}
			}
			assert.Positivef(t, global, "manifest %s must describe at least one global model", manifestFile)
		})
	}
	require.GreaterOrEqual(t, checked, 3, "expected at least the birdnet-v3.0, perch-v2 and birdnet-plus-v3.0 manifests")
}

// assertGlobalVariantMatchesManifest compares one hand-written global variant
// with its manifest model: RAM floor, backend support (both directions: a
// backend the manifest omits must be unsupported), benchmarks, and the model
// and labels files.
func assertGlobalVariantMatchesManifest(t *testing.T, v *CatalogVariant, e *testManifestModel) {
	t.Helper()
	require.NotNilf(t, e.Requirements, "manifest entry %q must carry requirements", e.Path)
	assert.Equalf(t, e.Requirements.MinRAMMB, v.Requirements.MinRAMMB, "RAM floor for %q", e.Path)
	for name, b := range e.Backends {
		assert.Equalf(t, BackendSupport{Supported: b.Supported, Recommended: b.Recommended}, v.Backends[name], "backend %s for %q", name, e.Path)
	}
	for name, got := range v.Backends {
		if _, listed := e.Backends[name]; !listed {
			assert.Equalf(t, BackendSupport{}, got, "backend %s of %q is not in the manifest", name, e.Path)
		}
	}
	wantBench := make([]Benchmark, 0, len(e.Benchmarks))
	for _, b := range e.Benchmarks {
		wantBench = append(wantBench, Benchmark{Device: b.Device, Backend: b.Backend, LatencyMs: b.LatencyMs, RSSMB: b.RSSMB})
	}
	assert.ElementsMatchf(t, wantBench, v.Benchmarks, "benchmarks for %q", e.Path)
	for k := range v.Files {
		f := &v.Files[k]
		switch {
		case f.Role == RoleModel && f.RemotePath == e.Path:
			assert.Equalf(t, e.SHA256, f.SHA256, "model checksum for %q", e.Path)
			assert.Equalf(t, e.SizeBytes, f.SizeBytes, "model size for %q", e.Path)
		case f.Role == RoleLabels:
			assert.Equalf(t, e.Labels, f.RemotePath, "labels path for %q", e.Path)
			assert.Equalf(t, e.LabelsSHA256, f.SHA256, "labels checksum for %q", e.Path)
			assert.Equalf(t, e.LabelsSize, f.SizeBytes, "labels size for %q", e.Path)
		}
	}
}

// assertGeneratedScoreCalibration checks a generated variant's calibration against
// the manifest's block for the same entry: Perch entries must carry a usable copy,
// every other family must carry none.
func assertGeneratedScoreCalibration(t *testing.T, wantPresent bool, modelPath string, manifest, generated *ScoreCalibration) {
	t.Helper()
	if !wantPresent {
		assert.Nilf(t, manifest, "manifest entry %q must not carry score_calibration", modelPath)
		assert.Nilf(t, generated, "generated variant for %q must not carry a score calibration", modelPath)
		return
	}
	require.NotNilf(t, manifest, "manifest entry %q must carry score_calibration", modelPath)
	require.NotNilf(t, generated, "generated variant for %q must carry a score calibration", modelPath)
	assert.Equalf(t, manifest.Method, generated.Method, "calibration method for %q", modelPath)
	assert.InDeltaf(t, manifest.RestLogit, generated.RestLogit, 0, "rest logit for %q", modelPath)
	assert.Truef(t, validScoreCalibration(generated), "calibration for %q must be usable", modelPath)
}

// testManifest mirrors only the manifest fields this test compares.
// testManifestModel mirrors only the manifest model fields this test compares.
type testManifestModel struct {
	Path            string `json:"path"`
	Variant         string `json:"variant"`
	Precision       string `json:"precision"`
	Region          string `json:"region"`
	UpstreamVersion string `json:"upstream_version"`
	Build           int    `json:"build"`
	Classes         *int   `json:"classes"`
	SHA256          string `json:"sha256"`
	SizeBytes       int64  `json:"size_bytes"`
	Labels          string `json:"labels"`
	LabelsSHA256    string `json:"labels_sha256"`
	LabelsSize      int64  `json:"labels_size_bytes"`
	Requirements    *struct {
		MinRAMMB int      `json:"min_ram_mb"`
		Excludes []string `json:"excludes"`
	} `json:"requirements"`
	Backends map[string]struct {
		Supported   bool `json:"supported"`
		Recommended bool `json:"recommended"`
	} `json:"backends"`
	Benchmarks []struct {
		Device    string `json:"device"`
		Backend   string `json:"backend"`
		LatencyMs int    `json:"latency_ms"`
		RSSMB     int    `json:"rss_mb"`
	} `json:"benchmarks"`
	ScoreCalibration *ScoreCalibration `json:"score_calibration"`
}

type testManifest struct {
	Models     []testManifestModel `json:"models"`
	FamilyMeta struct {
		License        string  `json:"license"`
		CommercialUse  bool    `json:"commercial_use"`
		SpeciesCount   int     `json:"species_count"`
		Channel        *string `json:"channel"`
		CurrentVersion string  `json:"current_version"`
	} `json:"family_meta"`
}

// normalizeManifestPrecision mirrors the generator's normalizePrecision, kept as
// an independent restatement so a change to that mapping is caught here rather
// than silently agreeing with the generator.
func normalizeManifestPrecision(p string) string {
	if p == "int8-arm" {
		return "int8"
	}
	return p
}

func loadTestManifest(t *testing.T, pathname string) *testManifest {
	t.Helper()
	data, err := os.ReadFile(pathname)
	require.NoErrorf(t, err, "read vendored manifest %q", pathname)
	var m testManifest
	require.NoErrorf(t, json.Unmarshal(data, &m), "parse vendored manifest %q", pathname)
	return &m
}

// loadFamilyManifests loads a family's current manifest, then its frozen
// older-release manifests (gen/manifests/releases/<repo>.release-<release>.models.json),
// in file name order. The current manifest is always first.
func loadFamilyManifests(t *testing.T, manifestFile string) []*testManifest {
	t.Helper()
	base := strings.TrimSuffix(filepath.Base(manifestFile), ".models.json")
	frozen, err := filepath.Glob(filepath.Join(filepath.Dir(manifestFile), "releases", base+".release-*.models.json"))
	require.NoError(t, err)
	out := make([]*testManifest, 0, 1+len(frozen))
	out = append(out, loadTestManifest(t, manifestFile))
	for _, f := range frozen {
		out = append(out, loadTestManifest(t, f))
	}
	return out
}

// documentManifestFiles returns every vendored manifest that feeds the document
// registry: the family manifests and the document-only ones.
func documentManifestFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	for _, pattern := range []string{
		filepath.Join("gen", "manifests", "*.models.json"),
		filepath.Join("gen", "manifests", "documents", "*.models.json"),
	} {
		matches, err := filepath.Glob(pattern)
		require.NoError(t, err)
		files = append(files, matches...)
	}
	require.NotEmpty(t, files, "no vendored manifests found")
	return files
}

// TestCatalogDocuments_MatchManifests checks the generated document registry
// against the vendored manifests, so a hand edit of the generated file fails
// here and not only in the CI drift gate.
func TestCatalogDocuments_MatchManifests(t *testing.T) {
	t.Parallel()

	type manifestDoc struct {
		Kind              string `json:"kind"`
		RequiresAgreement bool   `json:"requires_agreement"`
		Path              string `json:"path"`
		Revision          string `json:"revision"`
		SHA256            string `json:"sha256"`
		URL               string `json:"url"`
	}
	type docManifest struct {
		Repo       string `json:"repo"`
		FamilyMeta struct {
			Documents []manifestDoc `json:"documents"`
		} `json:"family_meta"`
	}

	files := documentManifestFiles(t)
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(f)
			require.NoError(t, err)
			var m docManifest
			require.NoError(t, json.Unmarshal(data, &m))
			require.NotEmpty(t, m.Repo)

			want := make([]CatalogDocument, 0, len(m.FamilyMeta.Documents))
			for _, d := range m.FamilyMeta.Documents {
				want = append(want, CatalogDocument(d))
			}
			assert.ElementsMatch(t, want, catalogDocuments[m.Repo], "registry documents of %s", m.Repo)
		})
	}
	assert.Len(t, catalogDocuments, len(files), "registry must hold exactly the vendored manifests' repos")
}

// TestCatalogEntryRepos_HaveDocuments catches a new gallery entry whose manifest
// was never vendored: its repo would silently have no documents and no gate.
func TestCatalogEntryRepos_HaveDocuments(t *testing.T) {
	t.Parallel()

	for _, e := range VisibleCatalog() {
		t.Run(e.ID, func(t *testing.T) {
			t.Parallel()
			assert.NotEmptyf(t, EntryDocuments(&e), "repo %q of visible entry %q has no documents in the registry", e.HuggingFaceRepo, e.ID)
		})
	}
}

func TestEntryDocuments(t *testing.T) {
	t.Parallel()

	required := func(docs []RepoDocument) []RepoDocument {
		var out []RepoDocument
		for _, d := range docs {
			if d.RequiresAgreement {
				out = append(out, d)
			}
		}
		return out
	}
	lookup := func(t *testing.T, id string) *CatalogEntry {
		t.Helper()
		e, ok := GetCatalogEntry(id)
		require.Truef(t, ok, "catalog entry %q", id)
		return &e
	}

	tests := []struct {
		name         string
		entry        *CatalogEntry
		wantRequired []string // repos of the agreement documents
		wantNone     bool     // EntryDocuments must return nil
	}{
		{name: "BirdNET+ v3.0 has its own policy and the Geomodel dependency adds no document", entry: lookup(t, "birdnet-plus-v3.0"), wantRequired: []string{"tphakala/BirdNET-Plus-V3.0"}},
		{name: "Perch v2 has no agreement document though it depends on the Geomodel", entry: lookup(t, "perch-v2")},
		{name: "BirdNET v3.0 has no agreement document though it depends on the Geomodel", entry: lookup(t, "birdnet-v3.0")},
		{name: "standalone Geomodel has its own", entry: lookup(t, "birdnet-geomodel-v3"), wantRequired: []string{"tphakala/BirdNET-Geomodel"}},
		{name: "an entry depending on a gated entry has none", entry: &CatalogEntry{ID: "fixture", HuggingFaceRepo: "example/ungated", DependsOn: []string{"birdnet-plus-v3.0", "birdnet-geomodel-v3"}}, wantNone: true},
		{name: "repo casing and a trailing slash still match", entry: &CatalogEntry{ID: "edited", HuggingFaceRepo: " TPHAKALA/birdnet-plus-v3.0/ "}, wantRequired: []string{"tphakala/BirdNET-Plus-V3.0"}},
		{name: "the hidden BSG entry has no registry row and nothing to agree to", entry: lookup(t, "bsg-finland"), wantNone: true},
		{name: "an unknown repo gives nil", entry: &CatalogEntry{ID: "x", HuggingFaceRepo: "nobody/nothing"}, wantNone: true},
		{name: "an empty repo gives nil", entry: &CatalogEntry{ID: "x"}, wantNone: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			docs := EntryDocuments(tc.entry)
			if tc.wantNone {
				assert.Nil(t, docs)
			}
			// Every returned document belongs to the entry's own repo, so no
			// companion or dependency repo leaks in.
			for _, d := range docs {
				assert.Equal(t, normalizeDocumentRepo(tc.entry.HuggingFaceRepo), normalizeDocumentRepo(d.Repo))
			}
			var gotRepos []string
			for _, d := range required(docs) {
				gotRepos = append(gotRepos, d.Repo)
			}
			assert.Equal(t, tc.wantRequired, gotRepos)
		})
	}

	assert.Nil(t, EntryDocuments(nil))
}

// TestDocumentBySHA256 looks up the Geomodel acceptable use policy by the digest
// the registry holds for it, and checks that an empty or unknown digest matches
// nothing. The registry values themselves are compared with the manifests by
// TestCatalogDocuments_MatchManifests.
func TestDocumentBySHA256(t *testing.T) {
	t.Parallel()

	const geomodelRepo = "tphakala/BirdNET-Geomodel"
	docs := catalogDocuments[geomodelRepo]
	i := slices.IndexFunc(docs, func(d CatalogDocument) bool { return d.Kind == DocumentKindAcceptableUse })
	require.GreaterOrEqualf(t, i, 0, "%s must have an acceptable use document", geomodelRepo)
	policy := docs[i]
	require.NotEmpty(t, policy.SHA256)

	got, ok := DocumentBySHA256(policy.SHA256)
	require.True(t, ok)
	assert.Equal(t, geomodelRepo, got.Repo)
	assert.Equal(t, policy, got.CatalogDocument)

	_, ok = DocumentBySHA256("")
	assert.False(t, ok, "an empty digest must not match an external document")
	_, ok = DocumentBySHA256("00")
	assert.False(t, ok)
}

// TestDocumentBySHA256_TieBreakIsSortedRepoOrder pins the documented order when
// several repos pin the same bytes. It swaps the package registry, so it must
// stay serial: Go runs parallel tests only after the serial ones finish.
func TestDocumentBySHA256_TieBreakIsSortedRepoOrder(t *testing.T) {
	const shared = "ab12"
	doc := CatalogDocument{Kind: DocumentKindAcceptableUse, RequiresAgreement: true, SHA256: shared}
	prev := documentRegistry
	t.Cleanup(func() { documentRegistry = prev })
	documentRegistry = map[string][]CatalogDocument{
		"z/last": {doc}, "m/middle": {doc}, "a/first": {doc}, "q/other": {doc},
	}

	// Map iteration order is random, so repeat the lookup to make an unsorted
	// implementation fail with near certainty.
	for range 50 {
		got, ok := DocumentBySHA256(shared)
		require.True(t, ok)
		require.Equal(t, "a/first", got.Repo)
	}
}
