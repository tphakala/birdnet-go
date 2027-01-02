// rangefilter.go

package classifier

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/detection"
	"github.com/tphakala/birdnet-go/internal/errors"
	onnx "github.com/tphakala/birdnet-go/internal/inference/onnx"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/openfauna"
	"github.com/tphakala/birdnet-go/internal/wallclock"
)

const syntheticOverrideScore = 1.0

// SpeciesScore holds a species label, its associated score, and override provenance.
// Synthetic provenance distinguishes score-1.0 rows appended solely to admit user
// overrides from native geomodel scores. IsUnmappedBackfill marks the score-0 rows
// PassUnmappedSpecies appends for classifier species the geomodel cannot score: they
// pass the range filter, but their zero is not an occurrence probability.
type SpeciesScore struct {
	Score               float64
	Label               string
	HasCustomConfig     bool
	IsManuallyIncluded  bool
	IsSyntheticOverride bool
	IsUnmappedBackfill  bool
}

// ByScore implements sort.Interface for []SpeciesScore based on the Score field.
type ByScore []SpeciesScore

func (a ByScore) Len() int           { return len(a) }
func (a ByScore) Swap(i, j int)      { a[i], a[j] = a[j], a[i] }
func (a ByScore) Less(i, j int) bool { return a[i].Score > a[j].Score } // For descending order

// UniversalSpeciesPredictor is implemented by range filters that can
// produce a species inclusion list from their own labels, independent
// of any specific classifier's label set.
type UniversalSpeciesPredictor interface {
	PredictSpeciesScores(lat, lon, week, threshold float32) ([]SpeciesScore, error)
	GeomodelLabels() []string
}

// writeIncludedSpeciesDebug dumps the included-species list to a debug file when
// RangeFilter.Debug is enabled. It prefers a user-private cache directory over the
// process CWD (pollution, read-only-root containers) and over a world-writable
// shared temp dir, which is open to symlink clobbering (CWE-377/CWE-59) and
// multi-user filename collisions on a fixed name; it falls back to the OS temp dir
// only when no per-user cache dir is available.
func writeIncludedSpeciesDebug(includedSpecies []string) {
	var content strings.Builder
	fmt.Fprintf(&content, "Updated at: %s\nSpecies count: %d\n\nSpecies list:\n",
		time.Now().Format(time.DateTime),
		len(includedSpecies))
	for _, species := range includedSpecies {
		content.WriteString(species)
		content.WriteByte('\n')
	}
	data := []byte(content.String())

	// A user-private cache directory (0700) is not world-writable, so a fixed
	// filename there is not exposed to symlink clobbering.
	var path string
	var err error
	if cacheDir, cdErr := os.UserCacheDir(); cdErr == nil {
		birdnetCacheDir := filepath.Join(cacheDir, "birdnet-go")
		if mkErr := os.MkdirAll(birdnetCacheDir, 0o700); mkErr == nil {
			path = filepath.Join(birdnetCacheDir, "debug_included_species.txt")
			err = os.WriteFile(path, data, 0o600)
		}
	}

	// No per-user cache dir: fall back to the world-writable temp dir, but use
	// os.CreateTemp so the file is created O_EXCL with a random name and cannot
	// follow a pre-planted symlink (CWE-377/CWE-59).
	if path == "" {
		f, ctErr := os.CreateTemp("", "debug_included_species_*.txt")
		if ctErr != nil {
			GetLogger().Warn("Failed to create included species debug file", logger.Error(ctErr))
			return
		}
		path = f.Name()
		_, err = f.Write(data)
		_ = f.Close()
	}

	if err != nil {
		GetLogger().Warn("Failed to write included species debug file",
			logger.Error(err),
			logger.String("debug_file", path),
			logger.Int("species_count", len(includedSpecies)))
	}
}

// BuildRangeFilter updates the range filter with current probable species.
// If the active range filter implements UniversalSpeciesPredictor, the
// species list is derived directly from the geomodel's own labels
// (typically ~12K species). Otherwise it falls back to probableSpeciesExcluding,
// which is limited to the BirdNET classifier's label set.
func BuildRangeFilter(o *Orchestrator) error {
	start := time.Now()
	today := wallclock.Noon(start)
	// Read settings via the atomic-safe accessor: o.Settings is reassigned at
	// runtime by Orchestrator.ReloadModel (under o.mu), so a raw field read here
	// would race with concurrent reloads.
	settings := o.CurrentSettings()

	var includedSpecies []string

	// Build the exclude matcher once for the whole rebuild: it reverse-resolves localized
	// common-name exclude entries through OpenFauna a single time, so the per-score
	// matches() in scoreProbableSpecies and the participant backfill below stay off the
	// dataset scan. Every branch (universal, fail-open, legacy) shares it, including the
	// default branch's probableSpeciesExcluding call.
	excluder := newExcludeMatcher(settings.Realtime.Species.Exclude, settings.BirdNET.Locale)

	// The range-filter service is created once at construction and never reassigned, so
	// a nil here means the orchestrator was torn down. NOT gated on BirdNET v2.4: the
	// fail-open paths below produce a valid inclusion list for a non-v2.4 or N=0 runtime
	// instead of dropping every detection.
	rfs, ok := o.rangeFilterReady()
	if !ok || rfs == nil {
		return errors.Newf("orchestrator has no range filter service").
			Component("classifier.orchestrator").
			Category(errors.CategorySystem).
			Build()
	}

	// The per-day occurrence index is built from this rebuild's inputs: the exclude
	// list drops a species from it entirely, so an entry cached under the old settings
	// would keep answering for the new ones until the day rolled over or the backend
	// reloaded. A rebuild runs on exactly the changes that can move those inputs
	// (exclude list, range-filter settings, location; the include list comes along with
	// them, though it cannot move an indexed score, since the index skips the synthetic
	// override rows). Deferred so a rebuild that fails partway still drops the index it
	// has invalidated, rather than leaving the stale one to answer for the rest of the
	// day.
	defer rfs.invalidateSpeciesCache()

	// Silent threshold clamp, matching the previous BuildRangeFilter (the
	// getProbableSpecies path logs a warning on an invalid value; this one did not).
	threshold := settings.BirdNET.RangeFilter.Threshold
	if threshold < 0 || threshold > 1 {
		threshold = 0.01
	}

	// predict runs the geomodel prediction under the service lock and returns the raw
	// geomodel scores, the full geomodel label set, the cached mapping and the covered
	// label space. syncUnmappedScore is true here so the batch-inference Predict path
	// sees the current PassUnmappedSpecies value without a full reload.
	week := getWeekForFilter(today)
	res, predErr := rfs.predict(settings, week, threshold, true)
	switch {
	case res.kind == predictUniversal && predErr == nil:
		// Score with the shared tail (exclude, user overrides, pass-unmapped backfill
		// over coveredLabels), then take the labels in order for the inclusion list.
		// debug is nil so the per-override debug line stays specific to the read path.
		scored, unmappedCount := scoreProbableSpecies(nil, excluder, res.scores, res.allGeoLabels, res.cachedMapping, res.coveredLabels, settings)
		includedSpecies = speciesScoreLabels(scored)
		// Add participants outside the mapping space (non-v2.4 classifiers when v2.4 is
		// loaded) via the shared helper, so the gate list matches the Settings preview
		// exactly (GetAllProbableSpeciesWithSettings uses the same helper). res.state is
		// predict's snapshot, so the participant walk stays on predict's generation.
		includedSpecies = append(includedSpecies, speciesScoreLabels(
			rfs.uncoveredParticipantSpecies(res.state, settings, res.geomodel, excluder, seenFromLabels(includedSpecies)))...)

		GetLogger().Info("Range filter updated via universal geomodel path",
			logger.Int("geomodel_species", len(res.scores)),
			logger.Int("included_species", len(includedSpecies)),
			logger.Int("unmapped_species_added", unmappedCount),
			logger.Float64("threshold", float64(threshold)),
			logger.String("duration", time.Since(start).String()))

	case res.kind == predictUniversal && predErr != nil:
		// A geomodel inference error must NOT abort the rebuild and leave the inclusion
		// list empty: with a location set that would drop every detection from a
		// participating classifier. Fail open over the covered labels instead, so
		// detections pass until the geomodel recovers.
		includedSpecies = speciesScoreLabels(failOpenScores(res.state.coveredLabels, excluder, settings, nil))
		// No geomodel vocabulary on the fail-open branch, so non-v2.4 participants fail
		// open wholesale too (nil geo), keeping the gate and the display list in step.
		// res.state is predict's snapshot, so covered labels and participants agree.
		includedSpecies = append(includedSpecies, speciesScoreLabels(
			rfs.uncoveredParticipantSpecies(res.state, settings, nil, excluder, seenFromLabels(includedSpecies)))...)
		GetLogger().Warn("Geomodel range-filter inference failed during rebuild; failing open over the covered labels (detections are not location-filtered until it recovers)",
			logger.Error(predErr),
			logger.Int("included_species", len(includedSpecies)),
			logger.String("duration", time.Since(start).String()))

	default:
		// Legacy classifier path, or the synthetic-zero fail-open list for a not-loaded
		// backend or unconfigured location. probableSpeciesExcluding shares the scoring
		// tail with the read path and, on the fail-open branch, returns failOpenScores
		// over the covered labels. It scores against this rebuild's settings snapshot
		// and the matcher built from it above, instead of re-reading settings through
		// o.GetProbableSpecies, which would build a second matcher.
		speciesScores, _, _, _, err := rfs.probableSpeciesExcluding(today, 0.0, settings, excluder)
		if err != nil {
			return errors.New(err).
				Category(errors.CategoryValidation).
				Context("date", today.Format(time.DateOnly)).
				Context("latitude", settings.BirdNET.Latitude).
				Context("longitude", settings.BirdNET.Longitude).
				Timing("range-filter-build", time.Since(start)).
				Build()
		}
		includedSpecies = speciesScoreLabels(speciesScores)
		// Legacy/none backend (mdata_v2, mdata_v1, or no backend): the backend maps only
		// v2.4, so non-v2.4 participants are not covered and fail open wholesale via the
		// shared helper (nil geo), matching the display list. res.state is predict's
		// snapshot (predictNotLoaded/predictLegacy still carry it).
		includedSpecies = append(includedSpecies, speciesScoreLabels(
			rfs.uncoveredParticipantSpecies(res.state, settings, nil, excluder, seenFromLabels(includedSpecies)))...)

		GetLogger().Info("Range filter updated via classifier path",
			logger.Int("included_species", len(includedSpecies)),
			logger.String("duration", time.Since(start).String()))
	}

	o.logRangeFilterParticipation()

	if settings.BirdNET.RangeFilter.Debug {
		writeIncludedSpeciesDebug(includedSpecies)
	}

	conf.UpdateIncludedSpecies(includedSpecies)
	if err := o.RebuildNameResolver(includedSpecies); err != nil {
		// Non-fatal: the resolver keeps its previous snapshot and on-demand Lookup
		// still resolves names. Log and continue so a name-index hiccup never blocks
		// the range-filter rebuild.
		GetLogger().Warn("Failed to rebuild OpenFauna name resolver after range filter rebuild",
			logger.Error(err))
	}
	o.notifyRangeFilterReload()
	return nil
}

// logRangeFilterParticipation emits one INFO per successful range-filter (re)build naming
// the loaded model set and, within it, which models participate in range filtering and
// which do not, plus the current range-filter anchor. The per-model participation decision
// (ParticipatesInRangeFilter) is otherwise silent in the logs, so with several models loaded
// there is no way to confirm from a running system which models are range-filtered and which
// are not. Low-volume: once per (re)build, never per detection.
func (o *Orchestrator) logRangeFilterParticipation() {
	// LoadedModelPaths is the existing lock-correct snapshot of the loaded model set (its
	// keys are the loaded families, i.e. instance != nil); reuse it rather than duplicating
	// the snapshot-then-per-entry-lock walk.
	loaded := o.LoadedModelPaths()
	if len(loaded) == 0 {
		return
	}
	ids := slices.Sorted(maps.Keys(loaded))

	rangeFiltered := make([]string, 0, len(ids))
	notFiltered := make([]string, 0, len(ids))
	for _, id := range ids {
		if ParticipatesInRangeFilter(id) {
			rangeFiltered = append(rangeFiltered, id)
		} else {
			notFiltered = append(notFiltered, id)
		}
	}

	backend := string(rfKindNone)
	if rfs := o.rangeFilter; rfs != nil {
		backend = string(rfs.backendKind())
	}

	GetLogger().Info("Range filter participation across the loaded model set",
		logger.Any("loaded_models", ids),
		logger.Any("range_filtered", rangeFiltered),
		logger.Any("not_filtered", notFiltered),
		logger.String("backend", backend))
}

// matchingLabels returns every label that matches speciesName by its common or
// scientific name, in canonical "Scientific_Common" form so callers can append
// the label instead of the user's bare entry.
func matchingLabels(labels []string, speciesName string) []string {
	var matched []string
	for _, label := range labels {
		if matchesSpecies(label, speciesName) {
			matched = append(matched, label)
		}
	}
	return matched
}

// canonicalOverrideLabels resolves a user override entry to canonical labels,
// preferring the geomodel's own labels and falling back to the active
// classifier's localized labels. The geomodel labels are "Scientific_English",
// so a localized common name (e.g. the Finnish "sinitiainen") matches none of
// them; the active classifier's labels carry "Scientific_LocalizedCommon"
// (e.g. "Cyanistes caeruleus_sinitiainen") and do match. Resolving against both
// keeps a localized override from being appended verbatim and then mis-keyed as
// a scientific name by the inclusion gate and the OpenFauna name resolver.
// Returns nil when the entry matches no biological label (e.g.
// non-bird classes like "drone"/"heatpump"), so callers append the raw entry
// and the name resolver legitimately reports it as unresolved.
func canonicalOverrideLabels(speciesName string, geoLabels, classifierLabels []string) []string {
	if matched := matchingLabels(geoLabels, speciesName); len(matched) > 0 {
		return matched
	}
	return matchingLabels(classifierLabels, speciesName)
}

// overrideSource records which user setting named an override entry. A species
// can be listed in realtime.species.include and keyed in realtime.species.config
// at the same time, so the two flags are independent rather than exclusive.
type overrideSource struct {
	manuallyIncluded bool
	customConfig     bool
}

// overrideSpeciesEntry pairs a raw user override entry with the setting that named it.
type overrideSpeciesEntry struct {
	name   string
	source overrideSource
}

// overrideSpeciesEntries returns the user's force-include overrides in canonical
// order (the realtime.species.include entries, then the realtime.species.config
// keys) together with the setting each one came from. The provenance is what lets
// the settings UI tell an "Included" badge from a "Configured" one after alias
// resolution has replaced the user's key with a canonical model label (issue #3974).
func overrideSpeciesEntries(settings *conf.Settings) []overrideSpeciesEntry {
	// Sort the config keys: Go map iteration is non-deterministic, and the override
	// order flows into the inclusion working set, debug logs, and the species-list API.
	configKeys := slices.Collect(maps.Keys(settings.Realtime.Species.Config))
	slices.Sort(configKeys)

	entries := make([]overrideSpeciesEntry, 0, len(settings.Realtime.Species.Include)+len(configKeys))
	for _, name := range settings.Realtime.Species.Include {
		entries = append(entries, overrideSpeciesEntry{name: name, source: overrideSource{manuallyIncluded: true}})
	}
	for _, name := range configKeys {
		entries = append(entries, overrideSpeciesEntry{name: name, source: overrideSource{customConfig: true}})
	}
	return entries
}

// overrideSpeciesNames returns the user's force-include overrides: the
// realtime.species.include entries followed by the realtime.species.config keys.
func overrideSpeciesNames(settings *conf.Settings) []string {
	entries := overrideSpeciesEntries(settings)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.name)
	}
	return names
}

// resolveOverrideLabelsWithSource canonicalizes the user's force-include overrides
// (the realtime.species.include entries and .config keys) into concrete model
// labels, for addUserOverrideSpeciesScores. Each entry resolves, in order, to its
// matching geomodel labels, the active classifier's localized labels, or, for a
// species another model emits as a scientific-only label named by its localized
// common name (e.g. the Finnish bat/mammal "kettu"/"ilves"), the scientific
// name(s) reverse-resolved from OpenFauna. The forward, scientific-keyed label
// matching cannot reverse those, since the localized name lives only in OpenFauna.
// Entries that resolve to nothing are kept verbatim, so the name resolver
// legitimately reports a genuinely unresolvable entry. Reverse resolution for every
// otherwise-unresolved entry is batched into one dataset scan, keeping the cost off
// the per-entry path on the (cold) range-filter rebuild.
//
// It additionally reports, per resolved label, whether the label was reached from
// realtime.species.include, from a realtime.species.config key, or from both.
func resolveOverrideLabelsWithSource(settings *conf.Settings, geoLabels []string) (labels []string, sources map[string]overrideSource) {
	entries := overrideSpeciesEntries(settings)
	labels = make([]string, 0, len(entries))
	sources = make(map[string]overrideSource, len(entries))

	// mark unions the provenance rather than overwriting it: the same label can be
	// reached from both lists, either because the user named the species in both or
	// because two different entries resolve to one canonical label.
	mark := func(label string, src overrideSource) {
		existing := sources[label]
		existing.manuallyIncluded = existing.manuallyIncluded || src.manuallyIncluded
		existing.customConfig = existing.customConfig || src.customConfig
		sources[label] = existing
	}

	// collect appends every resolved label for one entry and records its provenance.
	collect := func(resolved []string, src overrideSource) {
		for _, label := range resolved {
			labels = append(labels, label)
			mark(label, src)
		}
	}

	var unresolved []overrideSpeciesEntry
	for _, entry := range entries {
		resolved := canonicalOverrideLabels(entry.name, geoLabels, settings.BirdNET.Labels)
		if len(resolved) == 0 {
			unresolved = append(unresolved, entry)
			continue
		}
		collect(resolved, entry.source)
	}

	if len(unresolved) > 0 {
		names := make([]string, len(unresolved))
		for i := range unresolved {
			names[i] = unresolved[i].name
		}
		reverse := openfauna.LookupScientificNames(names, settings.BirdNET.Locale)
		for _, entry := range unresolved {
			// An entry OpenFauna cannot reverse-resolve is kept verbatim, so the name
			// resolver still reports a genuinely unresolvable entry to the user.
			resolved := reverse[entry.name]
			if len(resolved) == 0 {
				resolved = []string{entry.name}
			}
			collect(resolved, entry.source)
		}
	}
	return labels, sources
}

// addUserOverrideSpeciesScores appends species from the explicit include list
// and species with configured actions to a SpeciesScore slice with score 1.0.
// Used by both the universal and legacy scoring paths (via scoreProbableSpecies and
// directly from probableSpecies). Each entry is canonicalized via
// resolveOverrideLabelsWithSource so localized common names enter the set as their
// canonical model labels rather than the raw user string.
//
// Every entry the overrides name also carries its provenance
// (HasCustomConfig/IsManuallyIncluded), including entries the range filter had
// already scored, which are flagged in place without disturbing their score.
// Once an alias resolves to a canonical label the user's original key is gone,
// so the settings UI cannot recover that provenance by string-matching the
// displayed names against the settings; carrying it here is what keeps the
// "Configured" and "Included" badges correct (issue #3974).
//
// Dedup here is by exact label and intentionally narrow: it only avoids
// re-appending a label already present verbatim. An exact match keeps its native
// score and gains manual-inclusion provenance. A force-included species that the
// geomodel also scored under a different label can therefore appear twice: its
// native range-filter row plus a synthetic score-1.0 row. Same-taxon
// near-duplicates are collapsed for the user at the display boundary
// (dedupeSpeciesForDisplay in internal/api/v2/range/range.go), not here, so the
// functional inclusion set keeps every scientific name.
func addUserOverrideSpeciesScores(debug debugFunc, speciesScores *[]SpeciesScore, settings *conf.Settings, geoLabels []string) {
	labels, sources := resolveOverrideLabelsWithSource(settings, geoLabels)

	// Flag the entries the range filter already scored. An override does not
	// re-append those, but the settings UI still has to badge them, and the score
	// they carry must survive untouched.
	seen := make(map[string]bool, len(*speciesScores))
	for i := range *speciesScores {
		label := (*speciesScores)[i].Label
		seen[label] = true
		src := sources[label]
		if src.customConfig {
			(*speciesScores)[i].HasCustomConfig = true
		}
		if src.manuallyIncluded {
			(*speciesScores)[i].IsManuallyIncluded = true
		}
	}

	for _, label := range labels {
		if seen[label] {
			continue
		}
		src := sources[label]
		if debug != nil {
			debug("Adding override species with max score: %s", label)
		}
		*speciesScores = append(*speciesScores, SpeciesScore{
			Score:               syntheticOverrideScore,
			Label:               label,
			HasCustomConfig:     src.customConfig,
			IsManuallyIncluded:  src.manuallyIncluded,
			IsSyntheticOverride: true,
		})
		seen[label] = true
	}
}

// speciesScoreLabels extracts the label of each scored species in order, for callers
// that need only the inclusion list (the scores and override provenance flags are
// dropped). BuildRangeFilter uses it on both the universal and legacy paths.
func speciesScoreLabels(scores []SpeciesScore) []string {
	labels := make([]string, 0, len(scores))
	for _, s := range scores {
		labels = append(labels, s.Label)
	}
	return labels
}

// scoreProbableSpecies applies the unlocked scoring tail shared by probableSpecies
// and BuildRangeFilter, taking the raw geomodel scores produced under the service
// lock by rangeFilterService.predict. It drops excluded species, applies
// the user overrides (tagging synthetic rows and flagging natively scored ones in
// place), and backfills unmapped classifier species when PassUnmappedSpecies is set.
//
// It does NOT sort: the read path (probableSpecies) sorts by score afterwards, while
// BuildRangeFilter keeps the geomodel-then-override-then-unmapped order for its
// persisted inclusion list, so both stay byte-identical to their pre-dedup output.
// unmappedAdded is the number of pass-unmapped rows appended, for BuildRangeFilter's
// log (counting here avoids a fragile subtraction that miscounts overrides already
// scored). debug is nil on the build path so its per-override log line stays specific
// to the read path, as before; excluder is passed in so it is built once per call.
func scoreProbableSpecies(debug debugFunc, excluder excludeMatcher, rawScores []SpeciesScore, allGeoLabels []string, cachedMapping []int, coveredLabels []string, settings *conf.Settings) (speciesScores []SpeciesScore, unmappedAdded int) {
	speciesScores = make([]SpeciesScore, 0, len(rawScores))
	for _, ss := range rawScores {
		if !excluder.matches(ss.Label) {
			speciesScores = append(speciesScores, ss)
		}
	}

	addUserOverrideSpeciesScores(debug, &speciesScores, settings, allGeoLabels)

	if settings.BirdNET.RangeFilter.PassUnmappedSpecies {
		seen := make(map[string]bool, len(speciesScores))
		for _, ss := range speciesScores {
			seen[ss.Label] = true
		}
		// coveredLabels is the classifier label space the backend's mapping was built
		// from: v2.4's labels on a v2.4 install (byte-identical to the former
		// settings.BirdNET.Labels backfill), the participant union otherwise. It is empty
		// only for a non-mapped universal backend (none in production today; test fakes)
		// or an N=0 runtime, where falling back to the configured labels keeps the
		// backfill behaving as before.
		labels := coveredLabels
		if len(labels) == 0 {
			labels = settings.BirdNET.Labels
		}
		mapping := cachedMapping
		if mapping == nil {
			mapping = buildSpeciesMapping(labels, allGeoLabels)
		}
		// cachedMapping (mappedRangeFilter.classifierToGeo) is sized from labels at load
		// time and can be longer than the live snapshot during a concurrent
		// model/settings reload, so bounds-check the snapshot index before reading it.
		for i, geoIdx := range mapping {
			if geoIdx == -1 && i < len(labels) {
				label := labels[i]
				if !seen[label] && !excluder.matches(label) {
					speciesScores = append(speciesScores, SpeciesScore{Score: 0.0, Label: label, IsUnmappedBackfill: true})
					seen[label] = true
					unmappedAdded++
				}
			}
		}
	}

	return speciesScores, unmappedAdded
}

// seenFromLabels returns the set of canonical species keys present in labels, for
// deduping additional inclusion-list rows against an already-built label list.
func seenFromLabels(labels []string) map[string]bool {
	seen := make(map[string]bool, len(labels))
	for _, l := range labels {
		seen[canonicalSpeciesKey(l)] = true
	}
	return seen
}

// uncoveredParticipantSpecies returns the always-active rows for range-filter
// participants that lie OUTSIDE the loaded backend's mapping space, so the gate
// (BuildRangeFilter) and the display (GetAllProbableSpeciesWithSettings) include the same
// species and cannot disagree (Phase 4 PR B2).
//
// The mapping space is BirdNET v2.4 when v2.4 is loaded (state.anchoredOnV24): there
// scoreProbableSpecies already backfilled v2.4's own residual over coveredLabels, so this
// returns rows for the non-v2.4 participants. When v2.4 is NOT loaded, coveredLabels is the
// participant union and scoreProbableSpecies already covered every participant, so this
// returns nothing.
//
// For each such participant label (deduped by canonical scientific name against seen,
// exclude honored):
//   - geomodel backend, species IN the geomodel vocabulary: already decided by the
//     geomodel scores (in range is in seen; out of range is deliberately excluded), skip.
//   - geomodel backend, species NOT in the vocabulary: add iff PassUnmappedSpecies.
//   - no geomodel vocabulary (legacy MData, strict ONNX, none, or a failed geomodel
//     prediction): add wholesale, regardless of the toggle, because no backend maps the
//     participant's labels so it fails open.
//
// Rows carry score 1.0 ("always active"), matching what the display has always shown for
// secondary-model species; the gate uses only the labels. Lock-free: it reads only the
// caller's immutable state snapshot and the immutable geomodel vocabulary, so it adds no
// lock edges. The caller passes the SAME snapshot predict read (predictResult.state), so the
// participant walk cannot straddle a concurrent reload and mix two generations into the list.
func (rfs *rangeFilterService) uncoveredParticipantSpecies(state *rangeFilterState, settings *conf.Settings, geo *LabelVocabulary, excluder excludeMatcher, seen map[string]bool) []SpeciesScore {
	if !state.anchoredOnV24 {
		// coveredLabels is the participant union; scoreProbableSpecies already covered
		// every participant, so nothing lies outside the mapping space.
		return nil
	}
	passUnmapped := settings.BirdNET.RangeFilter.PassUnmappedSpecies
	hasVocab := geo != nil
	var out []SpeciesScore
	for i := range state.participants {
		p := state.participants[i]
		if p.id == RegistryIDBirdNETV24 {
			continue // v2.4 is the mapping space; its residual is scoreProbableSpecies' job
		}
		for _, label := range p.labels {
			sci := canonicalSpeciesKey(label)
			switch {
			case seen[sci]:
				continue
			case hasVocab && geo.HasCanonical(sci):
				// The geomodel knows this species but it is not above threshold, so the
				// range filter excludes it (an in-range species is already in seen).
				continue
			case hasVocab && !passUnmapped:
				continue // geomodel-unmapped and the user did not opt in
			case excluder.matches(label):
				continue
			default:
				out = append(out, SpeciesScore{Label: label, Score: 1.0})
				seen[sci] = true
			}
		}
	}
	return out
}

// zeroScoresForAllLabels creates a slice of SpeciesScore with zero scores for all provided labels,
// excluding any species the matcher rejects. This ensures that excluded species are
// filtered even when the range filter model is not active or location is not configured.
func zeroScoresForAllLabels(labels []string, excl excludeMatcher) []SpeciesScore {
	speciesScores := make([]SpeciesScore, 0, len(labels))
	for _, label := range labels {
		if !excl.matches(label) {
			speciesScores = append(speciesScores, SpeciesScore{Score: 0.0, Label: label})
		}
	}
	return speciesScores
}

// failOpenScores is the synthetic-zero inclusion list for the fail-open path (no
// range-filter backend loaded, or no location configured): every covered label at
// score 0, minus excludes, plus the user include-overrides. Applying overrides here
// (they were previously only applied on the scored paths) keeps a force-included
// species that is not a classifier label admitted even when there is no backend, and
// keeps the inclusion list non-empty over the loaded participant union so an install
// running Perch v2, BirdNET v3.0 or BirdNET+ v3.0 without BirdNET v2.4 loaded, with a
// location set but no backend, does not drop every detection. That combination is a
// flawed state, not a supported mode; failing open is its degraded path.
func failOpenScores(coveredLabels []string, excluder excludeMatcher, settings *conf.Settings, debug debugFunc) []SpeciesScore {
	scores := zeroScoresForAllLabels(coveredLabels, excluder)
	// Resolve overrides against coveredLabels (the participant classifier label space this
	// fail-open list is built over), NOT nil. canonicalOverrideLabels' classifier fallback
	// is settings.BirdNET.Labels, which is empty on an install running Perch v2, BirdNET
	// v3.0 or BirdNET+ v3.0 without BirdNET v2.4 loaded, so passing nil would leave an
	// override for a participant species unresolved; if that species is also excluded,
	// zeroScoresForAllLabels dropped its canonical label and the override must restore it
	// as the canonical covered label rather than the raw entry.
	// There is no loaded geomodel on the fail-open path, so coveredLabels is the right
	// preferred match source here.
	addUserOverrideSpeciesScores(debug, &scores, settings, coveredLabels)
	return scores
}

// excludeMatcher matches model labels against the user's realtime.species.exclude
// list for one rebuild/prediction pass. It forward-matches each label's scientific and
// common name against the raw entries (like the include side), plus carries a set of
// scientific names reverse-resolved from localized common-name entries via OpenFauna. A
// non-primary model emits scientific-only labels (e.g. "Vulpes vulpes"), whose parsed
// common name falls back to the scientific name, so a localized exclude entry (the
// Finnish "Kettu") would never forward-match; that localized name lives only in
// OpenFauna. The reverse resolution is batched once at construction (one dataset scan),
// keeping the per-label match off OpenFauna so it stays safe on the hot paths the
// matcher runs on (per geomodel score during rebuild, zeroScoresForAllLabels). This
// mirrors the include-side reverse lookup in resolveOverrideLabelsWithSource.
type excludeMatcher struct {
	entries    []string            // raw exclude entries, forward-matched per label
	reverseSci map[string]struct{} // lower-cased scientific names of localized entries
}

// newExcludeMatcher precomputes the reverse-resolution set for excludeList at the
// BirdNET locale. An empty exclude list yields a zero-value matcher whose matches() is
// a cheap no-op and skips the OpenFauna scan entirely.
func newExcludeMatcher(excludeList []string, locale string) excludeMatcher {
	m := excludeMatcher{entries: excludeList}
	if len(excludeList) == 0 {
		return m
	}
	// Reverse-resolve localized common-name entries to a flat set of lower-cased
	// scientific names via the shared helper, which centralizes the lower-casing and
	// locale handling (matches() also lower-cases the label's scientific name).
	// Leave reverseSci nil when nothing resolves so matches() keeps its nil-guard
	// fast path and skips the per-label ToLower + map lookup on the hot rebuild loop
	// (matches() runs per geomodel score during a range-filter rebuild).
	if sciSet := openfauna.ReverseResolveToScientificSet(excludeList, locale); len(sciSet) > 0 {
		m.reverseSci = sciSet
	}
	return m
}

// matches reports whether label is excluded: a forward scientific/common-name match
// against an entry, or a reverse match of the label's scientific name to a localized
// common-name entry resolved through OpenFauna.
func (m excludeMatcher) matches(label string) bool {
	sp := detection.ParseSpeciesString(label)
	for _, entry := range m.entries {
		if strings.EqualFold(sp.ScientificName, entry) || strings.EqualFold(sp.CommonName, entry) {
			return true
		}
	}
	if m.reverseSci != nil {
		if _, ok := m.reverseSci[strings.ToLower(sp.ScientificName)]; ok {
			return true
		}
	}
	return false
}

// matchesSpecies checks if a label matches a species name (either common or scientific)
func matchesSpecies(label, speciesName string) bool {
	sp := detection.ParseSpeciesString(label)
	return strings.EqualFold(sp.ScientificName, speciesName) || strings.EqualFold(sp.CommonName, speciesName)
}

// getWeekForFilter calculates the BirdNET week number for the filter model.
// BirdNET assumes 4 weeks per month, so days 29-31 are clamped to week 4 of
// their month; the result is always in [1, 48]. It delegates to the canonical
// onnx.CalculateWeek instead of reimplementing the formula: a drifted, un-clamped
// copy here was the original source of the out-of-range week (e.g. 49 for
// Dec 29-31) fed into the range filter model.
func getWeekForFilter(date time.Time) float32 {
	if date.IsZero() {
		date = time.Now()
	}
	return onnx.CalculateWeek(int(date.Month()), date.Day())
}

// debug functions

// PrintSpeciesScores prints out the list of species scores in a human-readable format.
func PrintSpeciesScores(date time.Time, speciesScores []SpeciesScore) {
	// Get settings
	threshold := conf.Setting().BirdNET.RangeFilter.Threshold
	lat := conf.Setting().BirdNET.Latitude
	lon := conf.Setting().BirdNET.Longitude

	week := int(getWeekForFilter(date))
	fmt.Printf("Included species for %v, %v on date %s, week %d, threshold %.6f\n\n", lat, lon, date.Format(time.DateOnly), week, threshold)

	// Get number of species in speciesScores slice
	numSpecies := len(speciesScores)

	// Print header
	fmt.Printf("%-33s %-33s %-6s\n", "Scientific Name", "Common Name", "Score")
	fmt.Println(strings.Repeat("-", 33), strings.Repeat("-", 33), strings.Repeat("-", 6))

	for _, speciesScore := range speciesScores {
		sp := detection.ParseSpeciesString(speciesScore.Label)
		fmt.Printf("%-33s %-33s %.4f\n", sp.ScientificName, sp.CommonName, speciesScore.Score)
	}

	fmt.Printf("\nTotal number of species: %d\n", numSpecies)
}
