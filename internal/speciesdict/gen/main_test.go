package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
)

// frontendStaticDir is the frontend static tree, relative to this package, whose
// messages directory holds one file per UI locale.
const frontendStaticDir = "../../../frontend/static"

// TestUILocales_MatchMessageFiles pins that the generator builds a dictionary for
// every UI locale and for no other. The embedded files alone do not show a locale
// missing from the list: its last generated file stays in place and goes stale.
func TestUILocales_MatchMessageFiles(t *testing.T) {
	t.Parallel()

	_, err := os.Stat(frontendStaticDir + "/messages/en.json")
	require.NoError(t, err, "DiscoverUILocales falls back silently when the path is wrong")

	assert.ElementsMatch(t, conf.DiscoverUILocales(os.DirFS(frontendStaticDir)), uiLocales)
}
