package classifier

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/errors"
)

// requireBuilderReport asserts reports is exactly one report, the builder's.
func requireBuilderReport(t *testing.T, reports []*errors.EnhancedError) {
	t.Helper()
	require.Len(t, reports, 1, "one missing model file is one report")
	assert.Equal(t, "classifier.orchestrator", reports[0].GetComponent())
	assert.Equal(t, string(errors.CategoryModelInit), reports[0].GetCategory())
}
