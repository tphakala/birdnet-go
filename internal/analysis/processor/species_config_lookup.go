// species_config_lookup.go provides helper functions for looking up species configurations.
package processor

import (
	"strings"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/openfauna"
)

// speciesMatchesList reports whether a species, named by either its common or its
// scientific name, matches any entry of a user-supplied species list
// (realtime.species.include, realtime.species.exclude, or a per-model list). Matching
// is case-insensitive on either name form, consistent with the range filter's
// matchesSpecies.
//
// An entry keyed on a legacy or alias scientific name matches the canonical name a
// detection now carries, and the reverse, through openfauna.CanonicalName. That is
// identity for a name with no reclassification, so a species that was never
// reclassified compares exactly as a plain case-insensitive match would.
//
// A blank entry and a blank name never match, so a stray empty line in a user's list
// cannot claim a detection from a model that emits scientific-name-only labels and so
// carries no common name.
func speciesMatchesList(commonName, scientificName string, list []string) bool {
	var canonicalSci string
	if strings.TrimSpace(scientificName) != "" {
		canonicalSci = openfauna.CanonicalName(scientificName)
	}
	for _, entry := range list {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		if commonName != "" && strings.EqualFold(commonName, entry) {
			return true
		}
		if canonicalSci != "" && strings.EqualFold(canonicalSci, openfauna.CanonicalName(entry)) {
			return true
		}
	}
	return false
}

// lookupSpeciesConfig looks up a species configuration by either common name or scientific name.
// This provides consistent behavior with include/exclude list matching (see matchesSpecies in range_filter.go).
//
// The function uses a two-tier lookup strategy:
//   - Fast path: O(1) lookup by lowercase common name (most common case)
//   - Fallback: O(n) iteration checking scientific name (allows users to configure by scientific name)
//
// Parameters:
//   - configMap: The species config map from settings (keys are normalized to lowercase)
//   - commonName: The common name to look up (e.g., "American Robin")
//   - scientificName: The scientific name to look up as fallback (e.g., "Turdus migratorius")
//
// Returns:
//   - config: The species configuration if found
//   - found: true if a matching config was found
func lookupSpeciesConfig(configMap map[string]conf.SpeciesConfig, commonName, scientificName string) (conf.SpeciesConfig, bool) {
	if configMap == nil {
		return conf.SpeciesConfig{}, false
	}

	// Fast path: O(1) lookup by lowercase common name (most common case)
	if commonName != "" {
		commonNameLower := strings.ToLower(commonName)
		if config, exists := configMap[commonNameLower]; exists {
			return config, true
		}
	}

	// Scientific-name lookup. Try an exact match first as an O(1) map lookup (keys are
	// normalized to lowercase, same as the common-name fast path above). The exact
	// match also wins deterministically over the canonical-alias fallback when the
	// config holds both a legacy name and its canonical replacement (Go map iteration
	// order is randomized).
	if scientificName != "" {
		if config, exists := configMap[strings.ToLower(scientificName)]; exists {
			return config, true
		}
		// Canonical-alias fallback: match a config entry keyed on a legacy/alias
		// scientific name against the canonical name the detection now carries.
		// CanonicalName is identity for non-aliased names, so this preserves existing
		// behavior for species without a reclassification.
		canonicalSci := openfauna.CanonicalName(scientificName)
		for key, config := range configMap {
			if strings.EqualFold(openfauna.CanonicalName(key), canonicalSci) {
				return config, true
			}
		}
	}

	return conf.SpeciesConfig{}, false
}
