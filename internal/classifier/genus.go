// genus.go contains functions for working with local genus taxonomy data
package classifier

import (
	_ "embed" // For embedding data
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tphakala/birdnet-go/internal/ebird"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
)

//go:embed data/genus_taxonomy.json
var genusTaxonomyData []byte

// birdnetSynonyms maps BirdNET model scientific names to their current eBird/Clements
// taxonomy equivalents. The BirdNET model uses older taxonomic names for some species
// that have since been reclassified in the eBird/Clements taxonomy (which is the source
// for genus_taxonomy.json). Without these synonyms, genus lookups fail for affected
// species because their BirdNET names don't exist in the eBird species index.
//
// Format: "birdnet name (lowercase)" → "ebird name (lowercase)"
// All keys and values must be lowercase to match the normalized species index.
var birdnetSynonyms = map[string]string{
	// Cattle Egret: Bubulcus → Ardea (Ardeidae)
	"bubulcus ibis": "ardea ibis",

	// Bitterns: Ixobrychus → Botaurus (Ardeidae)
	"ixobrychus cinnamomeus": "botaurus cinnamomeus",
	"ixobrychus dubius":      "botaurus dubius",
	"ixobrychus eurhythmus":  "botaurus eurhythmus",
	"ixobrychus exilis":      "botaurus exilis",
	"ixobrychus flavicollis": "botaurus flavicollis",
	"ixobrychus involucris":  "botaurus involucris",
	"ixobrychus minutus":     "botaurus minutus",
	"ixobrychus sinensis":    "botaurus sinensis",

	// Owls: Ciccaba → Strix (Strigidae)
	"ciccaba albitarsis":   "strix albitarsis",
	"ciccaba huhula":       "strix huhula",
	"ciccaba nigrolineata": "strix nigrolineata",
	"ciccaba virgata":      "strix virgata",

	// Manakins: Antilophia → Chiroxiphia (Pipridae)
	"antilophia bokermanni": "chiroxiphia bokermanni",
	"antilophia galeata":    "chiroxiphia galeata",

	// Bulbuls: Brachypodius → Microtarsus (Pycnonotidae)
	"brachypodius eutilotus":      "microtarsus eutilotus",
	"brachypodius melanocephalos": "microtarsus melanocephalos",
	"brachypodius melanoleucos":   "microtarsus melanoleucos",
	"brachypodius priocephalus":   "microtarsus priocephalus",
	"brachypodius urostictus":     "microtarsus urostictus",

	// Magpie-Jays and Jays: Calocitta/Psilorhinus → Cyanocorax (Corvidae)
	"calocitta colliei": "cyanocorax colliei",
	"psilorhinus morio": "cyanocorax morio",

	// Caracaras: Milvago → Daptrius (Falconidae)
	"milvago chimachima": "daptrius chimachima",
	"milvago chimango":   "daptrius chimango",

	// Turacos: Musophaga → Tauraco (Musophagidae)
	"musophaga rossae": "tauraco rossae",

	// Rails: Micropygia → Rufirallus (Rallidae)
	"micropygia schomburgkii": "rufirallus schomburgkii",

	// Thrushes: Otocichla/Psophocichla → Turdus (Turdidae)
	"otocichla mupinensis":      "turdus mupinensis",
	"psophocichla litsitsirupa": "turdus litsitsirupa",

	// Parrotbills: Sinosuthora → Suthora (Sylviidae)
	"sinosuthora webbiana": "suthora webbiana",

	// Tanagers: Rhodothraupis → Periporphyrus (Cardinalidae)
	"rhodothraupis celaeno": "periporphyrus celaeno",

	// Australasian Robins: Tregellasia → Eopsaltria (Petroicidae)
	"tregellasia capito": "eopsaltria capito",

	// Australasian Robins: Peneothello → Melanodryas (Petroicidae)
	"peneothello sigillata": "melanodryas sigillata",
	"peneothello cyanus":    "melanodryas cyanus",

	// Rails: Hapalocrex → Laterallus (Rallidae)
	"hapalocrex flaviventer": "laterallus flaviventer",

	// Cockatoos: Lophochroa → Cacatua (Cacatuidae)
	"lophochroa leadbeateri": "cacatua leadbeateri",

	// Lories: Pseudeos → Chalcopsitta (Psittaculidae)
	"pseudeos cardinalis": "chalcopsitta cardinalis", //nolint:misspell // Latin species name, not English

	// Go-away-birds: Corythaixoides → Crinifer (Musophagidae)
	"corythaixoides concolor":    "crinifer concolor",
	"corythaixoides leucogaster": "crinifer leucogaster",

	// Hummingbirds: Leucolia → Ramosomyia (Trochilidae)
	"leucolia violiceps": "ramosomyia violiceps",

	// Hummingbirds: Clytolaema → Heliodoxa (Trochilidae)
	"clytolaema rubricauda": "heliodoxa rubricauda",

	// Woodpeckers: Reinwardtipicus → Chrysocolaptes (Picidae)
	"reinwardtipicus validus": "chrysocolaptes validus",

	// Eagles: Dryotriorchis → Circaetus (Accipitridae)
	"dryotriorchis spectabilis": "circaetus spectabilis",

	// Tyrant Flycatchers: Tumbezia → Ochthoeca (Tyrannidae)
	"tumbezia salvini": "ochthoeca salvini",

	// Mouse-Warblers: Crateroscelis → Origma (Acanthizidae)
	"crateroscelis murina":  "origma murina",
	"crateroscelis robusta": "origma robusta",

	// Magpie-Jays: Calocitta formosa → Cyanocorax formosus (Corvidae)
	// Note: epithet spelling change formosa → formosus
	"calocitta formosa": "cyanocorax formosus",

	// Parrotbills: Cholornis → Paradoxornis (Paradoxornithidae)
	"cholornis unicolor": "paradoxornis unicolor",

	// Parrotbills: Conostoma → Paradoxornis (Paradoxornithidae)
	// Note: epithet spelling change aemodium → aemodius
	"conostoma aemodium": "paradoxornis aemodius",

	// Lorikeets: Glossopsitta → Trichoglossus (Psittaculidae)
	// Note: epithet spelling change concinna → concinnus
	"glossopsitta concinna": "trichoglossus concinnus",

	// Lorikeets: Parvipsitta → Psitteuteles (Psittaculidae)
	// Note: epithet gender change porphyrocephala → porphyrocephalus
	"parvipsitta porphyrocephala": "psitteuteles porphyrocephalus",

	// Lorikeets: Parvipsitta → Psitteuteles (Psittaculidae)
	// Note: epithet gender change pusilla → pusillus
	"parvipsitta pusilla": "psitteuteles pusillus",

	// Parrotbills: Psittiparus → Paradoxornis (Paradoxornithidae)
	"psittiparus gularis": "paradoxornis gularis",

	// Plovers: Elseyornis → Anarhynchus (Charadriidae)
	"elseyornis melanops": "anarhynchus melanops",

	// Buntings: Spodiornis → Emberiza (Emberizidae)
	// Note: epithet change rusticus → rustica
	"spodiornis rusticus": "emberiza rustica",
}

// TaxonomyDatabase represents the complete genus/family taxonomy database.
// A database returned by LoadTaxonomyDatabase is shared by every caller and is
// read-only.
type TaxonomyDatabase struct {
	Version      string                     `json:"version"`
	Description  string                     `json:"description"`
	Source       string                     `json:"source"`
	UpdatedAt    string                     `json:"updated_at"`
	License      string                     `json:"license"`
	Attribution  string                     `json:"attribution"`
	GenusCount   int                        `json:"genus_count"`
	FamilyCount  int                        `json:"family_count"`
	Genera       map[string]*GenusMetadata  `json:"genera"`
	Families     map[string]*FamilyMetadata `json:"families"`
	SpeciesIndex map[string]string          `json:"species_index"`
}

// GenusMetadata represents metadata for a genus
type GenusMetadata struct {
	Class        string   `json:"class"`
	Family       string   `json:"family"`
	FamilyCommon string   `json:"family_common"`
	Order        string   `json:"order"`
	Species      []string `json:"species"`
}

// FamilyMetadata represents metadata for a family
type FamilyMetadata struct {
	Class        string   `json:"class"`
	FamilyCommon string   `json:"family_common"`
	Order        string   `json:"order"`
	Genera       []string `json:"genera"`
	SpeciesCount int      `json:"species_count"`
}

// SpeciesTreeResult represents a complete taxonomic tree with related species
type SpeciesTreeResult struct {
	TaxonomyTree    *ebird.TaxonomyTree `json:"taxonomy_tree"`
	RelatedInGenus  []string            `json:"related_in_genus"`
	RelatedInFamily []string            `json:"related_in_family,omitempty"`
	TotalInGenus    int                 `json:"total_in_genus"`
	TotalInFamily   int                 `json:"total_in_family"`
}

// loadSharedTaxonomyDatabase decodes the embedded JSON once per process.
var loadSharedTaxonomyDatabase = sync.OnceValues(loadTaxonomyDatabase)

// LoadTaxonomyDatabase returns the embedded genus taxonomy database, decoded on
// the first call. Every caller gets the same instance, so callers must not
// modify it or anything it points to (its maps, the *GenusMetadata and
// *FamilyMetadata values, or their slices).
func LoadTaxonomyDatabase() (*TaxonomyDatabase, error) {
	return loadSharedTaxonomyDatabase()
}

// loadTaxonomyDatabase decodes and normalizes the embedded genus taxonomy database.
func loadTaxonomyDatabase() (*TaxonomyDatabase, error) {
	var db TaxonomyDatabase

	if err := json.Unmarshal(genusTaxonomyData, &db); err != nil {
		return nil, errors.New(err).
			Category(errors.CategoryProcessing).
			Component("birdnet-genus").
			Build()
	}

	// Validate database - require all core data structures to be populated and non-nil
	if db.Genera == nil || db.Families == nil || db.SpeciesIndex == nil ||
		len(db.Genera) == 0 || len(db.Families) == 0 || len(db.SpeciesIndex) == 0 {
		return nil, errors.Newf("taxonomy database is empty or invalid").
			Category(errors.CategoryValidation).
			Component("birdnet-genus").
			Build()
	}

	// Normalize all map keys to lowercase at load time
	// This prevents subtle lookup bugs from case mismatches
	db.Genera = normalizeGeneraKeys(db.Genera)
	db.Families = normalizeFamiliesKeys(db.Families)
	db.Families = normalizeFamilyGeneraValues(db.Families)
	db.SpeciesIndex = normalizeSpeciesIndexKeys(db.SpeciesIndex)
	db.SpeciesIndex = normalizeSpeciesIndexValues(db.SpeciesIndex)

	// Apply BirdNET taxonomy synonyms to the species index.
	// This adds entries for BirdNET model names that map to the same genus
	// as their current eBird equivalents, allowing genus lookup to succeed
	// for species whose scientific names have changed since the BirdNET model
	// was trained.
	applyBirdNETSynonyms(db.SpeciesIndex)

	return &db, nil
}

// normalizeGeneraKeys normalizes all genus names to lowercase
func normalizeGeneraKeys(genera map[string]*GenusMetadata) map[string]*GenusMetadata {
	normalized := make(map[string]*GenusMetadata, len(genera))
	for key, value := range genera {
		normalized[strings.ToLower(key)] = value
	}
	return normalized
}

// normalizeFamiliesKeys normalizes all family names to lowercase
func normalizeFamiliesKeys(families map[string]*FamilyMetadata) map[string]*FamilyMetadata {
	normalized := make(map[string]*FamilyMetadata, len(families))
	for key, value := range families {
		normalized[strings.ToLower(key)] = value
	}
	return normalized
}

// normalizeSpeciesIndexKeys normalizes all species names to lowercase
func normalizeSpeciesIndexKeys(speciesIndex map[string]string) map[string]string {
	normalized := make(map[string]string, len(speciesIndex))
	for key, value := range speciesIndex {
		normalized[strings.ToLower(key)] = value
	}
	return normalized
}

// normalizeSpeciesIndexValues lower-cases all genus values in the species index
func normalizeSpeciesIndexValues(si map[string]string) map[string]string {
	normalized := make(map[string]string, len(si))
	for k, v := range si {
		normalized[k] = strings.ToLower(v)
	}
	return normalized
}

// normalizeFamilyGeneraValues lower-cases genera lists in each family
func normalizeFamilyGeneraValues(families map[string]*FamilyMetadata) map[string]*FamilyMetadata {
	normalized := make(map[string]*FamilyMetadata, len(families))
	for key, fm := range families {
		// Create normalized genera slice
		genera := make([]string, len(fm.Genera))
		for i, g := range fm.Genera {
			genera[i] = strings.ToLower(g)
		}
		// Create new FamilyMetadata with normalized genera
		normalized[key] = &FamilyMetadata{
			Class:        fm.Class,
			FamilyCommon: fm.FamilyCommon,
			Order:        fm.Order,
			Genera:       genera,
			SpeciesCount: fm.SpeciesCount,
		}
	}
	return normalized
}

// applyBirdNETSynonyms adds BirdNET model names as aliases in the species index.
// For each synonym, it looks up the eBird equivalent to find the genus, then adds
// the BirdNET name pointing to the same genus. Synonyms whose eBird target does not
// exist in the species index are skipped with a warning log.
func applyBirdNETSynonyms(speciesIndex map[string]string) {
	log := GetLogger()
	applied := 0
	for birdnetName, ebirdName := range birdnetSynonyms {
		genus, exists := speciesIndex[ebirdName]
		if !exists {
			log.Warn("BirdNET synonym target not found in species index",
				logger.String("target", ebirdName),
				logger.String("synonym", birdnetName))
			continue
		}
		// Only add if the BirdNET name is not already in the index
		if _, alreadyExists := speciesIndex[birdnetName]; !alreadyExists {
			speciesIndex[birdnetName] = genus
			applied++
		}
	}
	log.Debug("Applied BirdNET taxonomy synonyms to species index",
		logger.Int("count", applied))
}

// LookupGenusByScientificName retrieves genus metadata by scientific name without
// generating telemetry errors for missing species. This is the preferred method for
// batch lookups where not-found results are expected (e.g., non-bird species in
// BirdNET labels like frogs, insects, or mammals).
// Returns the genus name, metadata, and a boolean indicating whether the lookup succeeded.
func (db *TaxonomyDatabase) LookupGenusByScientificName(scientificName string) (string, *GenusMetadata, bool) {
	if db == nil || db.SpeciesIndex == nil {
		return "", nil, false
	}

	// Normalize the scientific name (lowercase for case-insensitive lookup)
	normalized := strings.ToLower(strings.TrimSpace(scientificName))

	// Look up genus from species index
	genusName, exists := db.SpeciesIndex[normalized]
	if !exists {
		return "", nil, false
	}

	// Get genus metadata
	genusMetadata, exists := db.Genera[genusName]
	if !exists {
		return "", nil, false
	}

	return genusName, genusMetadata, true
}

// GetGenusByScientificName retrieves genus metadata by scientific name.
// Returns the genus name and metadata, or a telemetry-reported error if not found.
// For batch lookups where not-found is expected, use LookupGenusByScientificName instead.
func (db *TaxonomyDatabase) GetGenusByScientificName(scientificName string) (string, *GenusMetadata, error) {
	genusName, meta, ok := db.LookupGenusByScientificName(scientificName)
	if !ok {
		if db == nil || db.SpeciesIndex == nil {
			return "", nil, errors.Newf("taxonomy database not initialized").
				Category(errors.CategorySystem).
				Component("birdnet-genus").
				Build()
		}

		// Normalize for error context
		normalized := strings.ToLower(strings.TrimSpace(scientificName))
		if _, exists := db.SpeciesIndex[normalized]; !exists {
			return "", nil, errors.Newf("species '%s' not found in taxonomy database", scientificName).
				Category(errors.CategoryNotFound).
				Context("scientific_name", scientificName).
				Component("birdnet-genus").
				Build()
		}

		// Species found but genus metadata missing (data integrity issue)
		genusName := db.SpeciesIndex[normalized]
		return "", nil, errors.Newf("genus '%s' metadata not found", genusName).
			Category(errors.CategoryNotFound).
			Context("genus", genusName).
			Context("scientific_name", scientificName).
			Component("birdnet-genus").
			Build()
	}

	return genusName, meta, nil
}

// LookupAllSpeciesInGenus returns all species in a given genus without generating
// telemetry errors. Returns nil if the genus is not found or the database is not initialized.
// This is the preferred method when not-found results are expected.
func (db *TaxonomyDatabase) LookupAllSpeciesInGenus(genusName string) []string {
	if db == nil || db.Genera == nil {
		return nil
	}

	normalized := strings.ToLower(strings.TrimSpace(genusName))

	genusMetadata, exists := db.Genera[normalized]
	if !exists {
		return nil
	}

	return slices.Clone(genusMetadata.Species)
}

// GetAllSpeciesInGenus returns all species in a given genus.
// For batch lookups where not-found is expected, use LookupAllSpeciesInGenus instead.
func (db *TaxonomyDatabase) GetAllSpeciesInGenus(genusName string) ([]string, error) {
	species := db.LookupAllSpeciesInGenus(genusName)
	if species != nil {
		return species, nil
	}

	if db == nil || db.Genera == nil {
		return nil, errors.Newf("taxonomy database not initialized").
			Category(errors.CategorySystem).
			Component("birdnet-genus").
			Build()
	}

	return nil, errors.Newf("genus '%s' not found in taxonomy database", genusName).
		Category(errors.CategoryNotFound).
		Context("genus", genusName).
		Component("birdnet-genus").
		Build()
}

// LookupAllSpeciesInFamily returns all species in a given family without generating
// telemetry errors. Returns nil if the family is not found or the database is not initialized.
// This is the preferred method when not-found results are expected.
func (db *TaxonomyDatabase) LookupAllSpeciesInFamily(familyName string) []string {
	if db == nil || db.Families == nil || db.Genera == nil {
		return nil
	}

	normalized := strings.ToLower(strings.TrimSpace(familyName))

	familyMetadata, exists := db.Families[normalized]
	if !exists {
		return nil
	}

	allSpecies := make([]string, 0, familyMetadata.SpeciesCount)
	for _, genusName := range familyMetadata.Genera {
		genusMetadata, exists := db.Genera[genusName]
		if exists {
			allSpecies = append(allSpecies, genusMetadata.Species...)
		}
	}

	return allSpecies
}

// GetAllSpeciesInFamily returns all species in a given family.
// For batch lookups where not-found is expected, use LookupAllSpeciesInFamily instead.
func (db *TaxonomyDatabase) GetAllSpeciesInFamily(familyName string) ([]string, error) {
	species := db.LookupAllSpeciesInFamily(familyName)
	if species != nil {
		return species, nil
	}

	if db == nil || db.Families == nil || db.Genera == nil {
		return nil, errors.Newf("taxonomy database not initialized").
			Category(errors.CategorySystem).
			Component("birdnet-genus").
			Build()
	}

	return nil, errors.Newf("family '%s' not found in taxonomy database", familyName).
		Category(errors.CategoryNotFound).
		Context("family", familyName).
		Component("birdnet-genus").
		Build()
}

// LookupAllSpeciesInOrder returns all species belonging to a taxonomic order without
// generating telemetry errors. Returns nil if the order is not found or the database
// is not initialized. This is the preferred method when not-found results are expected.
func (db *TaxonomyDatabase) LookupAllSpeciesInOrder(orderName string) []string {
	if db == nil || db.Families == nil || db.Genera == nil {
		return nil
	}

	normalized := strings.ToLower(strings.TrimSpace(orderName))
	var allSpecies []string

	for familyName, familyMeta := range db.Families {
		if strings.EqualFold(familyMeta.Order, normalized) {
			species := db.LookupAllSpeciesInFamily(familyName)
			if species != nil {
				allSpecies = append(allSpecies, species...)
			}
		}
	}

	return allSpecies
}

// GetAllSpeciesInOrder returns all species belonging to a taxonomic order.
// This iterates over all families to find those matching the order.
// For batch lookups where not-found is expected, use LookupAllSpeciesInOrder instead.
func (db *TaxonomyDatabase) GetAllSpeciesInOrder(orderName string) ([]string, error) {
	species := db.LookupAllSpeciesInOrder(orderName)
	if species != nil {
		return species, nil
	}

	if db == nil || db.Families == nil || db.Genera == nil {
		return nil, errors.Newf("taxonomy database not initialized").
			Category(errors.CategorySystem).
			Component("birdnet-genus").
			Build()
	}

	return nil, errors.Newf("order '%s' not found in taxonomy database", orderName).
		Category(errors.CategoryNotFound).
		Context("order", orderName).
		Component("birdnet-genus").
		Build()
}

// GetSpeciesTree builds a complete taxonomic tree for a species
// This returns the same structure as eBird API for compatibility
func (db *TaxonomyDatabase) GetSpeciesTree(scientificName string) (*SpeciesTreeResult, error) {
	if db == nil {
		return nil, errors.Newf("taxonomy database not initialized").
			Category(errors.CategorySystem).
			Component("birdnet-genus").
			Build()
	}

	// Get genus information
	_, genusMetadata, err := db.GetGenusByScientificName(scientificName)
	if err != nil {
		return nil, err
	}

	// Extract genus from scientific name
	parts := strings.Fields(scientificName)
	if len(parts) == 0 {
		return nil, errors.Newf("invalid scientific name format: '%s'", scientificName).
			Category(errors.CategoryValidation).
			Context("scientific_name", scientificName).
			Component("birdnet-genus").
			Build()
	}
	genus := parts[0]

	// Get family metadata
	familyName := strings.ToLower(genusMetadata.Family)
	familyMetadata, exists := db.Families[familyName]
	if !exists {
		return nil, errors.Newf("family '%s' not found in taxonomy database", genusMetadata.Family).
			Category(errors.CategoryNotFound).
			Context("family", genusMetadata.Family).
			Context("scientific_name", scientificName).
			Component("birdnet-genus").
			Build()
	}

	// Build taxonomy tree compatible with eBird API
	// Use deterministic timestamp from DB metadata when available
	updatedAt := time.Now().UTC()
	if t, err := time.Parse(time.RFC3339, db.UpdatedAt); err == nil {
		updatedAt = t
	}

	class := genusMetadata.Class
	if class == "" {
		class = "Aves"
	}

	tree := &ebird.TaxonomyTree{
		Kingdom:       "Animalia",
		Phylum:        phylumForClass(class),
		Class:         class,
		Order:         genusMetadata.Order,
		Family:        genusMetadata.Family,
		FamilyCommon:  genusMetadata.FamilyCommon,
		Genus:         genus,
		Species:       scientificName,
		SpeciesCommon: "",
		UpdatedAt:     updatedAt,
	}

	// Build result with related species
	result := &SpeciesTreeResult{
		TaxonomyTree:   tree,
		RelatedInGenus: slices.Clone(genusMetadata.Species), // Clone to prevent mutation
		TotalInGenus:   len(genusMetadata.Species),
		TotalInFamily:  familyMetadata.SpeciesCount,
	}

	return result, nil
}

// BuildFamilyTree builds a family tree compatible with eBird API
// This method provides compatibility with the existing eBird client interface
func (db *TaxonomyDatabase) BuildFamilyTree(scientificName string) (*ebird.TaxonomyTree, error) {
	result, err := db.GetSpeciesTree(scientificName)
	if err != nil {
		return nil, err
	}
	return result.TaxonomyTree, nil
}

// phylumForClass returns the phylum for a given taxonomic class.
func phylumForClass(class string) string {
	switch strings.ToLower(class) {
	case "insecta", "arachnida", "malacostraca":
		return "Arthropoda"
	case "gastropoda", "bivalvia", "cephalopoda":
		return "Mollusca"
	case "hydrozoa":
		return "Cnidaria"
	case "trematoda":
		return "Platyhelminthes"
	default:
		return "Chordata"
	}
}

// GetFamilyInfo retrieves family information including all genera
func (db *TaxonomyDatabase) GetFamilyInfo(familyName string) (*FamilyMetadata, error) {
	if db == nil || db.Families == nil {
		return nil, errors.Newf("taxonomy database not initialized").
			Category(errors.CategorySystem).
			Component("birdnet-genus").
			Build()
	}

	// Normalize family name (lowercase)
	normalized := strings.ToLower(strings.TrimSpace(familyName))

	familyMetadata, exists := db.Families[normalized]
	if !exists {
		return nil, errors.Newf("family '%s' not found in taxonomy database", familyName).
			Category(errors.CategoryNotFound).
			Context("family", familyName).
			Component("birdnet-genus").
			Build()
	}

	return familyMetadata, nil
}

// GetGenusInfo retrieves genus information including all species
func (db *TaxonomyDatabase) GetGenusInfo(genusName string) (*GenusMetadata, error) {
	if db == nil || db.Genera == nil {
		return nil, errors.Newf("taxonomy database not initialized").
			Category(errors.CategorySystem).
			Component("birdnet-genus").
			Build()
	}

	// Normalize genus name (lowercase)
	normalized := strings.ToLower(strings.TrimSpace(genusName))

	genusMetadata, exists := db.Genera[normalized]
	if !exists {
		return nil, errors.Newf("genus '%s' not found in taxonomy database", genusName).
			Category(errors.CategoryNotFound).
			Context("genus", genusName).
			Component("birdnet-genus").
			Build()
	}

	return genusMetadata, nil
}

// SearchGenus performs a case-insensitive search for genera matching a pattern
func (db *TaxonomyDatabase) SearchGenus(pattern string) []string {
	if db == nil || db.Genera == nil {
		return nil
	}

	pattern = strings.ToLower(pattern)
	var matches []string

	for genusName := range db.Genera {
		if strings.Contains(genusName, pattern) {
			matches = append(matches, genusName)
		}
	}

	// Sort results alphabetically for stable output
	slices.Sort(matches)

	return matches
}

// SearchFamily performs a case-insensitive search for families matching a pattern
func (db *TaxonomyDatabase) SearchFamily(pattern string) []string {
	if db == nil || db.Families == nil {
		return nil
	}

	pattern = strings.ToLower(pattern)
	var matches []string

	for familyName := range db.Families {
		if strings.Contains(familyName, pattern) {
			matches = append(matches, familyName)
		}
	}

	// Sort results alphabetically for stable output
	slices.Sort(matches)

	return matches
}

// Stats returns statistics about the taxonomy database
func (db *TaxonomyDatabase) Stats() map[string]any {
	if db == nil {
		return map[string]any{
			"error": "database not initialized",
		}
	}

	return map[string]any{
		"version":       db.Version,
		"description":   db.Description,
		"updated_at":    db.UpdatedAt,
		"genus_count":   len(db.Genera),
		"family_count":  len(db.Families),
		"species_count": len(db.SpeciesIndex),
		"source":        db.Source,
		"license":       db.License,
		"attribution":   db.Attribution,
	}
}
