package v2only

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/labels/soundevent"
)

// TestNew_CachesNonBirdLabelTypeIDs verifies that after construction all seven
// soundevent categories have a non-zero label_type_id in the cached map, and that the map
// holds nothing else.
func TestNew_CachesNonBirdLabelTypeIDs(t *testing.T) {
	t.Parallel()

	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	cats := soundevent.Categories()
	require.Len(t, cats, 7, "expected 7 non-bird categories")

	// The map has exactly as many entries as there are categories (no extra, no missing).
	assert.Len(t, ds.nonBirdLabelTypeIDs, len(cats),
		"nonBirdLabelTypeIDs should have one entry per category")

	for _, cat := range cats {
		id, ok := ds.nonBirdLabelTypeIDs[cat]
		assert.True(t, ok, "nonBirdLabelTypeIDs missing category %q", cat)
		assert.NotZero(t, id, "nonBirdLabelTypeIDs[%q] must be non-zero", cat)
	}
}
