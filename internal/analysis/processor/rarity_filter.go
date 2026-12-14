package processor

import (
	"fmt"
	"math"
	"time"

	"github.com/tphakala/birdnet-go/internal/conf"
)

// Discard reasons for a pending detection that did not reach its confirmation count.
// They prefix the discard_detection log's reason, which the detection events API
// aggregates, so a rarity rejection is reported separately from a false positive.
const (
	reasonFalsePositive = "false positive"
	reasonRarityFilter  = "rarity filter"
)

// minDetectionRequirement is the confirmation count a pending detection must reach,
// and whether the rarity filter raised it above the false positive filter's count.
type minDetectionRequirement struct {
	count         int
	rarityApplied bool
	// bandCount is what the matching band asked for, before the cap at the
	// confirmations the item's collection window can hold. Reported on the discard log
	// so a band the window cannot deliver shows up as the gap between the two rather
	// than as a silently weaker filter.
	bandCount int
}

// discardReason formats the discard reason for a detection that matched only
// matched times against this requirement.
func (r minDetectionRequirement) discardReason(matched int) string {
	reason := reasonFalsePositive
	if r.rarityApplied {
		reason = reasonRarityFilter
	}
	return fmt.Sprintf("%s, matched %d/%d times", reason, matched, r.count)
}

// rarityMinDetections resolves the minimum confirmation count the rarity filter
// requires for a species with the given occurrence probability. The strictest
// requirement among every band the occurrence falls under applies, so the result
// depends on neither the order of rf.Bands nor on the counts decreasing as the
// occurrence bounds grow. Taking the tightest band's count alone would let a
// non-monotonic configuration (which validation accepts, since only the bounds must
// be distinct) require FEWER confirmations for a rarer species than for a commoner
// one: with bands {0.10: 2} and {0.90: 5}, an occurrence of 0.05 matches both and
// would take 2, while 0.5 matches only the second and takes 5.
//
// Returns 0 (no override) when the filter is disabled, when no band matches, or when
// the occurrence is not a genuine score (occurrenceValid false, or NaN), i.e. the
// detection carries the synthetic zero from a missing location or range filter, so
// "no data" is never mistaken for "extremely rare" (#3935).
func rarityMinDetections(rf *conf.RarityFilterSettings, occurrenceValid bool, occurrence float64) int {
	if !rf.Enabled || !occurrenceValid || math.IsNaN(occurrence) {
		return 0
	}

	minDetections := 0
	for _, band := range rf.Bands {
		// A non-finite bound never describes a band: occurrence >= NaN is false, so a
		// NaN-bounded band would otherwise match every species. ValidateSettings
		// rejects these, so this only guards structs built in code.
		if math.IsNaN(band.MaxOccurrence) {
			continue
		}
		if occurrence >= band.MaxOccurrence {
			continue
		}
		if band.MinDetections > minDetections {
			minDetections = band.MinDetections
		}
	}
	return minDetections
}

// speciesManuallyIncluded reports whether the user named this species in
// realtime.species.include, which exempts it from the rarity filter.
//
// The answer is resolved here, from the settings snapshot the flush runs under, never
// carried forward from when the species was scored: the include list hot-reloads, and
// a captured answer would keep applying the list as it stood at scoring time.
//
// It matches the detection's own names against the raw list entries, through the
// matcher realtime.species.exclude uses, so the two lists cannot disagree about what
// names a species. The range-filter rebuild resolves an entry further than this —
// through the geomodel's Scientific_English labels, the active classifier's localized
// labels, and an OpenFauna reverse lookup (resolveOverrideLabelsWithSource in
// internal/classifier/range_filter.go). An entry that names the species in none of the
// forms the detection carries, such as an English common name under a non-English
// birdnet.locale, is therefore force-included by the range filter and badged as
// included in the settings UI, yet is not exempted here.
//
// The rebuild also force-includes every realtime.species.config key, which this does
// not: a species is exempt because the user listed it, not because it has a custom
// threshold or action.
func speciesManuallyIncluded(commonName, scientificName string, include []string) bool {
	return speciesMatchesList(commonName, scientificName, include)
}

// reachableConfirmations returns how many confirming detections the item can collect
// in the window it is held for: one per analysis step from the hit that created it up
// to its flush deadline, not counting a hit landing exactly on the deadline, which
// races the flush. At the default 12s window and the 3s clip with no overlap that is
// 4. The deadline is read from the item, so an extended capture's longer window counts
// the windows it really gets.
//
// The step is the best model's, so an item that a faster-stepping model also
// contributes to can reach more than this. The cap is then looser than it needs to be,
// which can only lower the requirement, never raise it.
//
// The rarity filter is capped at this count. A band may ask for more confirmations
// than the configured window can produce — realtime.audio.export.length minus
// precapture, at the model's analysis step — and an unreachable count would silently
// discard every species under that band instead of filtering it.
func reachableConfirmations(settings *conf.Settings, item *PendingDetection, baseOverlap time.Duration) int {
	window := item.FlushDeadline.Sub(item.CreatedAt)
	step := analysisStepForModel(settings, item.BestModelID, baseOverlap)
	if window <= 0 || step <= 0 {
		return 1
	}
	return max(1, int(math.Ceil(float64(window)/float64(step))))
}

// effectiveMinDetections returns the confirmation count a pending detection must reach
// before it is accepted: the false positive filter's count for the item's model,
// raised to the rarity filter's count when that is higher. The rarity filter never
// lowers the count, and it skips every bat-group model, whose species the range filter
// does not score, and every species the user force-included: a species goes on
// realtime.species.include precisely because it is rare where the user listens, so its
// occurrence lands in the strictest band, and filtering it would hold back the very
// detections the list exists to admit.
func effectiveMinDetections(settings *conf.Settings, item *PendingDetection, baseOverlap time.Duration) minDetectionRequirement {
	fpCount := MinDetectionsForModel(settings, item.BestModelID, baseOverlap)
	if isBatGroupModel(item.BestModelID) {
		return minDetectionRequirement{count: fpCount}
	}

	result := &item.Detection.Result
	bandCount := rarityMinDetections(&settings.Realtime.RarityFilter, result.OccurrenceValid, result.Occurrence)
	// The include list is only consulted once a band actually claims the species, so a
	// disabled or non-matching filter does not pay for the scan.
	if bandCount == 0 || speciesManuallyIncluded(result.Species.CommonName,
		result.Species.ScientificName, settings.Realtime.Species.Include) {
		return minDetectionRequirement{count: fpCount}
	}

	rarityCount := min(bandCount, reachableConfirmations(settings, item, baseOverlap))
	if rarityCount > fpCount {
		return minDetectionRequirement{count: rarityCount, rarityApplied: true, bandCount: bandCount}
	}
	// A band matched but did not raise the count, either because the false positive
	// filter already asks for more or because the cap cut it below that. bandCount is
	// still reported, so a band the window cannot deliver is visible on the flush log
	// instead of looking like a filter that does nothing.
	return minDetectionRequirement{count: fpCount, bandCount: bandCount}
}
