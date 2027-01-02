package speciesdict

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/openfauna"
)

// frontendStaticDir is the frontend static tree, relative to this package, whose
// messages directory holds one file per UI locale.
const frontendStaticDir = "../../frontend/static"

// TestSupportedLocales_MatchesUISet pins that a dictionary is embedded for every
// UI locale and for no other, so adding a UI language without one fails here.
func TestSupportedLocales_MatchesUISet(t *testing.T) {
	t.Parallel()

	_, err := os.Stat(frontendStaticDir + "/messages/en.json")
	require.NoError(t, err, "DiscoverUILocales falls back silently when the path is wrong")

	assert.ElementsMatch(t, conf.DiscoverUILocales(os.DirFS(frontendStaticDir)), SupportedLocales())
}

func TestHas(t *testing.T) {
	t.Parallel()
	assert.True(t, Has("fi"))
	assert.True(t, Has("nb"))
	assert.False(t, Has("xx"))
	assert.False(t, Has(""))
	assert.False(t, Has("../openfauna/data/locales"))
	assert.False(t, Has("en.json.gz")) // the bare locale code is the key, not the filename
}

func TestRead_ReturnsValidGzipJSON(t *testing.T) {
	t.Parallel()

	gz, err := Read("fi")
	require.NoError(t, err)
	require.NotEmpty(t, gz)

	zr, err := gzip.NewReader(bytes.NewReader(gz))
	require.NoError(t, err)
	t.Cleanup(func() { _ = zr.Close() })
	raw, err := io.ReadAll(zr)
	require.NoError(t, err)

	var dict map[string]string
	require.NoError(t, json.Unmarshal(raw, &dict))
	assert.Greater(t, len(dict), 1000)
	assert.Equal(t, "mopsilepakko", dict["Barbastella barbastellus"])
}

func TestRead_UnknownLocale(t *testing.T) {
	t.Parallel()
	_, err := Read("xx")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrUnknownLocale))
}

func TestVersion_IsStableContentHash(t *testing.T) {
	t.Parallel()
	v := Version()
	assert.NotEmpty(t, v)
	assert.Len(t, v, 12, "version is a truncated content hash")
	assert.Regexp(t, "^[0-9a-f]{12}$", v, "version must be lowercase hex")
	// Deterministic: recomputing over the same embedded content yields the same value.
	assert.Equal(t, v, computeVersion())
	// It is derived from, but not equal to, the bare dataset provenance, so it also
	// changes when only the generator or locale-mapping logic changes the bytes.
	assert.NotEqual(t, openfauna.DataVersion(), v)
}

// Every embedded locale must be a valid, decodable, non-trivial dictionary, so a
// corrupt or empty generated file is caught.
func TestAllEmbeddedDictionariesDecode(t *testing.T) {
	t.Parallel()
	for _, locale := range SupportedLocales() {
		gz, err := Read(locale)
		require.NoErrorf(t, err, "Read(%q)", locale)

		zr, err := gzip.NewReader(bytes.NewReader(gz))
		require.NoErrorf(t, err, "gzip reader for %q", locale)
		raw, err := io.ReadAll(zr)
		require.NoErrorf(t, err, "decompress %q", locale)
		_ = zr.Close()

		var dict map[string]string
		require.NoErrorf(t, json.Unmarshal(raw, &dict), "unmarshal %q", locale)
		assert.Greaterf(t, len(dict), 1000, "dictionary %q should cover the dataset", locale)
	}
}
