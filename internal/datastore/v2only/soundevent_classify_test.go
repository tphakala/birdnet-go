package v2only

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
	"github.com/tphakala/birdnet-go/internal/detection"
	"github.com/tphakala/birdnet-go/internal/labels/soundevent"
)

// perchModelInfo returns a ModelInfo for a Perch/multi-taxa model.
// ResolveModelType("Perch", "1.0") returns ModelTypeMulti, so taxonomicClassForModel
// returns nil, matching the expected behavior for non-bird sound classes.
func perchModelInfo() detection.ModelInfo {
	return detection.ModelInfo{
		Name:    "Perch",
		Version: "1.0",
		Variant: "default",
	}
}

// birdModelInfo returns a ModelInfo that resolves to ModelTypeBird.
func birdModelInfo() detection.ModelInfo {
	return detection.ModelInfo{
		Name:    "BirdNET",
		Version: "2.4",
		Variant: "default",
	}
}

// TestSave_BatchMixed_CorrectLabelTypesPerPrediction verifies that when a Note has
// both a bird prediction and a non-bird sound-class prediction in results, each
// resolved label gets the correct label type: species for the bird, and the
// appropriate non-bird category for the sound class.
func TestSave_BatchMixed_CorrectLabelTypesPerPrediction(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	// Primary detection is a non-bird sound class.
	note := &datastore.Note{
		Date:           "2024-06-01",
		Time:           "13:00:00",
		ScientificName: "speech",
		CommonName:     "Speech",
		Confidence:     0.80,
		Model:          perchModelInfo(),
		RawLabel:       "speech",
	}

	// Predictions contain a mix: one bird label (no category match) and one sound class.
	results := []datastore.Results{
		{
			// Bird prediction from Perch (should stay species type since no sound-event category).
			Species:    "Turdus merula_Common Blackbird",
			Confidence: 0.15,
			RawLabel:   "Turdus merula_Common Blackbird",
		},
		{
			// Non-bird sound class prediction.
			Species:    "speech",
			Confidence: 0.80,
			RawLabel:   "speech",
		},
	}

	require.NoError(t, ds.Save(note, results))

	ctx := t.Context()
	perchModel, err := ds.model.GetOrCreate(ctx, "Perch", "1.0", "default", "multi", nil)
	require.NoError(t, err)

	// Check bird prediction label: should be species type. Use a read-only lookup so the
	// assertion fails if Save never actually created the label (GetOrCreate would create it).
	birdLabel, err := ds.label.GetByScientificNameAndModel(ctx, "Turdus merula", perchModel.ID)
	require.NoError(t, err)
	assert.Equal(t, ds.speciesLabelTypeID, birdLabel.LabelTypeID,
		"bird prediction must keep species label type")

	// Check sound-class prediction label: should be human type.
	wantHumanTypeID := ds.nonBirdLabelTypeIDs[soundevent.CategoryHuman]
	require.NotZero(t, wantHumanTypeID)

	speechLabel, err := ds.label.GetByScientificNameAndModel(ctx, "speech", perchModel.ID)
	require.NoError(t, err)
	assert.Equal(t, wantHumanTypeID, speechLabel.LabelTypeID,
		"'speech' prediction must use the Human non-bird label type")
	assert.Nil(t, speechLabel.TaxonomicClassID,
		"sound-class prediction must have nil taxonomic class")
}

// TestSave_Relabel_CorrectsMisclassifiedSpeciesRow verifies the relabel path: if a label
// row for a non-bird sound class already exists with the wrong (species) label type - as
// would be the case for data written before the fix - Save must update its label type to
// the correct non-bird category type.
func TestSave_Relabel_CorrectsMisclassifiedSpeciesRow(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	ctx := t.Context()

	// Pre-create a label for "power" with the WRONG species type (simulating legacy data).
	perchModel, err := ds.model.GetOrCreate(ctx, "Perch", "1.0", "default", "multi", nil)
	require.NoError(t, err)

	preLabel, err := ds.label.GetOrCreate(ctx, "power", perchModel.ID, ds.speciesLabelTypeID, ds.avesClassID)
	require.NoError(t, err)
	require.Equal(t, ds.speciesLabelTypeID, preLabel.LabelTypeID,
		"pre-condition: label must start with species type")

	// Now Save a Note with the correct RawLabel. This should trigger the relabel.
	note := &datastore.Note{
		Date:           "2024-06-01",
		Time:           "14:00:00",
		ScientificName: "power",
		CommonName:     "Power Tool",
		Confidence:     0.91,
		Model:          perchModelInfo(),
		RawLabel:       "power_tool",
	}

	require.NoError(t, ds.Save(note, nil))

	// Fetch the label again and verify it was relabeled.
	wantTypeID := ds.nonBirdLabelTypeIDs[soundevent.CategoryMechanical]
	require.NotZero(t, wantTypeID)

	// Read the row back (read-only) and verify it was relabeled.
	updatedLabel, err := ds.label.GetByScientificNameAndModel(ctx, "power", perchModel.ID)
	require.NoError(t, err)

	assert.Equal(t, wantTypeID, updatedLabel.LabelTypeID,
		"Save must relabel a pre-existing species row to the correct non-bird type")
	assert.Nil(t, updatedLabel.TaxonomicClassID,
		"relabel must clear the stale taxonomic class (Aves) on the corrected non-bird row")
}

// TestSave_NonBirdDetection_AppearsInGetAllNotes proves that non-bird Perch detections
// are not hidden from general detection queries. The detection system queries by label_id,
// not by label_type, so non-species labels must still surface in GetAllNotes.
func TestSave_NonBirdDetection_AppearsInGetAllNotes(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	note := &datastore.Note{
		Date:           "2024-06-01",
		Time:           "15:00:00",
		ScientificName: "power",
		CommonName:     "Power Tool",
		Confidence:     0.95,
		Model:          perchModelInfo(),
		RawLabel:       "power_tool",
	}

	require.NoError(t, ds.Save(note, nil))

	// The detection must appear in the general notes list.
	notes, err := ds.GetAllNotes()
	require.NoError(t, err)

	require.NotEmpty(t, notes, "non-bird detection must appear in GetAllNotes")

	found := false
	for _, n := range notes {
		if n.ScientificName == "power" {
			found = true
			break
		}
	}
	assert.True(t, found, "GetAllNotes must include the non-bird detection with scientific_name='power'")

	// Verify the detection was saved (note.ID should be populated after Save).
	// The note pointer is updated in-place, so note.ID > 0 confirms Save propagated the ID.
	assert.Positive(t, note.ID,
		"Save must propagate the detection ID back into note.ID")

	// Also verify via GetLastDetections.
	last, err := ds.GetLastDetections(10)
	require.NoError(t, err)
	require.NotEmpty(t, last)

	found = false
	for i := range last {
		if last[i].ScientificName == "power" {
			found = true
			break
		}
	}
	assert.True(t, found, "GetLastDetections must include the non-bird detection")

	// Finally check the label type is correct after this end-to-end flow.
	ctx := t.Context()
	perchModel, err := ds.model.GetOrCreate(ctx, "Perch", "1.0", "default", "multi", nil)
	require.NoError(t, err)
	wantTypeID := ds.nonBirdLabelTypeIDs[soundevent.CategoryMechanical]
	label, err := ds.label.GetOrCreate(ctx, "power", perchModel.ID, wantTypeID, nil)
	require.NoError(t, err)
	assert.Equal(t, wantTypeID, label.LabelTypeID,
		"end-to-end: label type must be Mechanical after saving via GetAllNotes flow")

	// Check detection count matches expectations.
	assert.Len(t, notes, 1, "exactly one detection was saved")

	// The saved date reads back unchanged.
	assert.Equal(t, "2024-06-01", notes[0].Date, "detection date must round-trip through Save")
}

// TestSave_LabelTypeForRawLabel_Helper verifies the labelTypeForRawLabel helper directly,
// covering each case: non-bird category, empty rawLabel, and bird (unrecognized) label.
func TestSave_LabelTypeForRawLabel_Helper(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	speciesTaxID := ds.avesClassID

	t.Run("non-bird rawLabel returns category type and nil taxClass", func(t *testing.T) {
		typeID, taxID, isNonBird := ds.labelTypeForRawLabel("power_tool", speciesTaxID)
		assert.Equal(t, ds.nonBirdLabelTypeIDs[soundevent.CategoryMechanical], typeID)
		assert.Nil(t, taxID)
		assert.True(t, isNonBird)
	})

	t.Run("empty rawLabel returns species type and species taxClass", func(t *testing.T) {
		typeID, taxID, isNonBird := ds.labelTypeForRawLabel("", speciesTaxID)
		assert.Equal(t, ds.speciesLabelTypeID, typeID)
		assert.Equal(t, speciesTaxID, taxID)
		assert.False(t, isNonBird)
	})

	t.Run("bird rawLabel returns species type and species taxClass", func(t *testing.T) {
		typeID, taxID, isNonBird := ds.labelTypeForRawLabel("Turdus merula_Common Blackbird", speciesTaxID)
		assert.Equal(t, ds.speciesLabelTypeID, typeID)
		assert.Equal(t, speciesTaxID, taxID)
		assert.False(t, isNonBird)
	})

	t.Run("human rawLabel returns human category type", func(t *testing.T) {
		typeID, taxID, isNonBird := ds.labelTypeForRawLabel("speech", speciesTaxID)
		assert.Equal(t, ds.nonBirdLabelTypeIDs[soundevent.CategoryHuman], typeID)
		assert.Nil(t, taxID)
		assert.True(t, isNonBird)
	})
}

// TestSave_LabelTypeByRawLabel verifies the label type and taxonomic class Save stores for a
// label, chosen by its raw label: each non-bird sound class gets its category's label type and a
// nil taxonomic class (rather than the species type and Aves), while a bird label and an empty
// RawLabel (non-processor paths or older callers, which leave Model unset too) keep the species
// label type and the bird model's Aves class. soundevent.CategoryOf("") returns false, so the
// empty string naturally takes the species branch. Every row saves into one datastore under its
// own scientific name and reads the label back without creating it, so the row fails if Save
// never stored the label.
func TestSave_LabelTypeByRawLabel(t *testing.T) {
	ds, cleanup := setupTestDatastore(t)
	defer cleanup()

	tests := []struct {
		name      string
		rawLabel  string
		sciName   string
		saveModel detection.ModelInfo // zero value: Save falls back to the default model
		readModel detection.ModelInfo
		modelType entities.ModelType
		wantCat   soundevent.Category // empty: species label type and the Aves class
	}{
		{"human", "speech", "speech", perchModelInfo(), perchModelInfo(), "multi", soundevent.CategoryHuman},
		{"mechanical", "power_tool", "power", perchModelInfo(), perchModelInfo(), "multi", soundevent.CategoryMechanical},
		{"animal", "dog", "dog", perchModelInfo(), perchModelInfo(), "multi", soundevent.CategoryAnimal},
		{"music", "music", "music", perchModelInfo(), perchModelInfo(), "multi", soundevent.CategoryMusic},
		{"environment", "rain", "rain", perchModelInfo(), perchModelInfo(), "multi", soundevent.CategoryEnvironment},
		{"bird label", "Turdus merula_Common Blackbird", "Turdus merula", birdModelInfo(), birdModelInfo(), "bird", ""},
		{"empty raw label", "", "Passer domesticus", detection.ModelInfo{}, birdModelInfo(), "bird", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, ds.Save(&datastore.Note{
				Date:           "2024-06-01",
				Time:           "17:00:00",
				ScientificName: tt.sciName,
				Confidence:     0.85,
				Model:          tt.saveModel,
				RawLabel:       tt.rawLabel,
			}, nil))

			ctx := t.Context()
			model, err := ds.model.GetOrCreate(ctx, tt.readModel.Name, tt.readModel.Version, tt.readModel.Variant, tt.modelType, nil)
			require.NoError(t, err)

			label, err := ds.label.GetByScientificNameAndModel(ctx, tt.sciName, model.ID)
			require.NoError(t, err)

			if tt.wantCat == "" {
				assert.Equal(t, ds.speciesLabelTypeID, label.LabelTypeID,
					"rawLabel=%q must keep the species label type", tt.rawLabel)
				require.NotNil(t, label.TaxonomicClassID,
					"species label under a bird model must have a taxonomic class")
				assert.Equal(t, *ds.avesClassID, *label.TaxonomicClassID,
					"species label under a bird model must have the Aves class")
				return
			}

			wantTypeID := ds.nonBirdLabelTypeIDs[tt.wantCat]
			require.NotZero(t, wantTypeID, "category %q must be in nonBirdLabelTypeIDs", tt.wantCat)
			assert.Equal(t, wantTypeID, label.LabelTypeID,
				"rawLabel=%q must yield category %q type", tt.rawLabel, tt.wantCat)
			assert.Nil(t, label.TaxonomicClassID,
				"non-bird label must have nil taxonomic class")
		})
	}
}

// TestSave_SpeciesLabelClassFollowsModelType pins the taxonomic class the save path
// stores with a species label by model type: Aves for a bird model, Chiroptera for a
// bat model and none for a multi-taxa model. The change-species path mirrors this
// rule through entities.ModelType.TaxonomicClass.
func TestSave_SpeciesLabelClassFollowsModelType(t *testing.T) {
	tests := []struct {
		name      string
		model     detection.ModelInfo
		modelType string
		wantClass func(ds *Datastore) *uint
	}{
		{"bird model", detection.ModelInfo{Name: "BirdNET", Version: "2.4", Variant: "default"}, "bird", func(ds *Datastore) *uint { return ds.avesClassID }},
		{"bat model", detection.ModelInfo{Name: detection.ModelNameBSGBat, Version: "1", Variant: "default"}, "bat", func(ds *Datastore) *uint { return ds.chiropteraClassID }},
		{"multi-taxa model", detection.ModelInfo{Name: "Perch", Version: "2", Variant: "default"}, "multi", func(*Datastore) *uint { return nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ds, cleanup := setupTestDatastore(t)
			defer cleanup()

			require.NoError(t, ds.Save(&datastore.Note{
				Date: "2024-06-01", Time: "10:00:00", ScientificName: "Pipistrellus pipistrellus",
				CommonName: "Common Pipistrelle", Confidence: 0.9, Model: tt.model,
				RawLabel: "Pipistrellus pipistrellus_Common Pipistrelle",
			}, nil))

			ctx := t.Context()
			model, err := ds.model.GetOrCreate(ctx, tt.model.Name, tt.model.Version, tt.model.Variant, entities.ModelType(tt.modelType), nil)
			require.NoError(t, err)
			label, err := ds.label.GetByScientificNameAndModel(ctx, "Pipistrellus pipistrellus", model.ID)
			require.NoError(t, err)

			want := tt.wantClass(ds)
			if want == nil {
				assert.Nil(t, label.TaxonomicClassID)
				return
			}
			require.NotNil(t, label.TaxonomicClassID)
			assert.Equal(t, *want, *label.TaxonomicClassID)
		})
	}
}
