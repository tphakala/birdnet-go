package classifier

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/detection"
)

// legacyShouldRangeFilter reproduces the display-name gate that
// ParticipatesInRangeFilter replaced: resolve the model ID through
// DetectionModelInfoForID and match the default BirdNET name or Perch. It exists
// only so TestParticipatesInRangeFilter_UnknownNotFiltered can show where the
// capability gate diverges from it for an unknown ID.
func legacyShouldRangeFilter(modelID string) bool {
	mInfo := DetectionModelInfoForID(modelID)
	return mInfo.Name == detection.DefaultModelName || mInfo.Name == DetectionNamePerch
}

// TestParticipatesInRangeFilter_UnknownNotFiltered pins the decision that a custom
// or otherwise unknown-ID classifier is NOT range-filtered: its label space is
// arbitrary, so gating it against a known model's inclusion list would silently drop
// labels. This intentionally diverges from the legacy display-name gate, which
// resolved unknown IDs to the default BirdNET name and filtered them. The branch is
// unreachable in production (LoadModel rejects unregistered IDs), so this pins the
// semantics rather than changing observable behavior.
func TestParticipatesInRangeFilter_UnknownNotFiltered(t *testing.T) {
	t.Parallel()

	// None of these are keys in ModelRegistry; "perch-v2" is the catalog ID, distinct
	// from the RegistryIDPerchV2 registry key.
	unknownIDs := []string{"", "__not_a_model__", "/path/to/custom/model.tflite", "perch-v2"}
	for i, id := range unknownIDs {
		// Index the subtest name: some fixture IDs contain "/" or are empty, which would
		// produce nested or trailing-slash subtest names. The ID under test stays in the
		// assertion messages.
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			_, known := ModelRegistry[id]
			require.False(t, known, "test ID %q must be absent from the registry", id)
			assert.True(t, legacyShouldRangeFilter(id),
				"context: the legacy gate filtered unknown ID %q; the new behavior diverges from it", id)
			assert.False(t, ParticipatesInRangeFilter(id),
				"unknown/custom ID %q must not be range-filtered", id)
		})
	}
}

// TestParticipatesInRangeFilter_ExpectedPerModel pins the truth table of range-filter
// participation for every registry entry, so a model added to the registry needs an
// explicit decision here.
func TestParticipatesInRangeFilter_ExpectedPerModel(t *testing.T) {
	t.Parallel()

	want := map[string]bool{
		"BirdNET_V2.4":          true, // MData range filter over the v2.4 label set
		RegistryIDBirdNETV3:     true, // mapped geomodel v3
		RegistryIDBirdNETPlusV3: true, // mapped geomodel v3
		RegistryIDPerchV2:       true, // mapped geomodel v3, scientific-name labels
		RegistryIDBat:           false,
		RegistryIDBSGBat:        false,
		RegistryIDBSG:           false,
	}
	for id, expected := range want {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, expected, ParticipatesInRangeFilter(id),
				"unexpected range-filter participation for %q", id)
		})
	}
	// Every registry entry must have an explicit expectation in the table above, so a
	// newly added or swapped-in model forces a participation decision here instead of
	// silently defaulting. A count check alone is swap-blind, so assert membership.
	for id := range ModelRegistry {
		_, ok := want[id]
		assert.True(t, ok, "want-table must include an explicit expectation for registry ID %q", id)
	}
}

func TestShouldApplyRangeFilter(t *testing.T) {
	t.Parallel()

	assert.False(t, ShouldApplyRangeFilter("Perch_V2", nil))

	tests := []struct {
		name               string
		modelID            string
		locationConfigured bool
		expected           bool
	}{
		{
			name:               "BirdNET V2.4 filtered when location configured",
			modelID:            "BirdNET_V2.4",
			locationConfigured: true,
			expected:           true,
		},
		{
			name:               "BirdNET V2.4 not filtered when location not configured",
			modelID:            "BirdNET_V2.4",
			locationConfigured: false,
			expected:           false,
		},
		{
			name:               "BirdNET V3.0 filtered when location configured",
			modelID:            "BirdNET_V3.0",
			locationConfigured: true,
			expected:           true,
		},
		{
			name:               "Perch V2 filtered when location configured",
			modelID:            "Perch_V2",
			locationConfigured: true,
			expected:           true,
		},
		{
			name:               "Perch V2 not filtered when location not configured",
			modelID:            "Perch_V2",
			locationConfigured: false,
			expected:           false,
		},
		{
			name:               "Bat never filtered",
			modelID:            "Bat",
			locationConfigured: true,
			expected:           false,
		},
		{
			name:               "BSG never filtered",
			modelID:            "BSG",
			locationConfigured: true,
			expected:           false,
		},
		{
			name:               "unknown/custom model ID is not range-filtered",
			modelID:            "SomeUnknownModel",
			locationConfigured: true,
			expected:           false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			settings := &conf.Settings{}
			settings.BirdNET.LocationConfigured = tt.locationConfigured

			result := ShouldApplyRangeFilter(tt.modelID, settings)
			assert.Equal(t, tt.expected, result)
		})
	}
}
