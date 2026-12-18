package v2

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
)

// TestInitialize_UpgradeAddsNullableColumnsToPopulatedTables verifies that
// Initialize upgrades populated tables created before their nullable columns
// existed, without losing rows. One database holds an old row in detections,
// without clip_sample_rate and original_label_id, and one in hourly_weathers,
// without precipitation and precipitation_type. After the second Initialize:
//   - each column is back and the schema passes validateV2SchemaIntegrity;
//   - old rows read NULL and survive, which requires the columns to stay
//     nullable.
//
// Before the upgrade it also checks that the fresh schema gives
// original_label_id no index and no foreign key: a foreign key would make
// AutoMigrate rebuild the table on SQLite, an index would make the migration
// heavier.
func TestInitialize_UpgradeAddsNullableColumnsToPopulatedTables(t *testing.T) {
	tmpDir := t.TempDir()

	mgr, err := NewSQLiteManager(Config{DataDir: tmpDir})
	require.NoError(t, err)
	t.Cleanup(func() { _ = mgr.Close() })
	require.NoError(t, mgr.Initialize())

	db := mgr.DB()
	colsWith, err := sqliteColumnLister(db, "detections")
	require.NoError(t, err)
	require.Contains(t, colsWith, "clip_sample_rate")
	require.Contains(t, colsWith, "original_label_id")

	var indexed int64
	require.NoError(t, db.Raw(
		"SELECT COUNT(*) FROM pragma_index_list('detections') il "+
			"JOIN pragma_index_info(il.name) ii WHERE ii.name = 'original_label_id'").Scan(&indexed).Error)
	require.Zero(t, indexed, "original_label_id has no index")
	var foreignKeys int64
	require.NoError(t, db.Raw(
		"SELECT COUNT(*) FROM pragma_foreign_key_list('detections') WHERE \"from\" = 'original_label_id'").
		Scan(&foreignKeys).Error)
	require.Zero(t, foreignKeys, "original_label_id has no foreign key")

	// Simulate a database created before the detection columns existed, with one old row.
	require.NoError(t, db.Exec("PRAGMA foreign_keys=OFF").Error)
	require.NoError(t, db.Exec(
		"INSERT INTO detections (model_id, label_id, detected_at, confidence, clip_name) VALUES (1, 1, 1000, 0.9, 'old.wav')").Error)
	require.NoError(t, db.Exec("ALTER TABLE detections DROP COLUMN clip_sample_rate").Error)
	require.NoError(t, db.Exec("ALTER TABLE detections DROP COLUMN original_label_id").Error)
	colsWithout, err := sqliteColumnLister(db, "detections")
	require.NoError(t, err)
	require.NotContains(t, colsWithout, "clip_sample_rate")
	require.NotContains(t, colsWithout, "original_label_id")
	require.NoError(t, db.Exec("PRAGMA foreign_keys=ON").Error)

	// Rebuild hourly_weathers as it was before the precipitation columns
	// existed, holding one observation.
	require.NoError(t, db.Exec("ALTER TABLE hourly_weathers DROP COLUMN precipitation").Error)
	require.NoError(t, db.Exec("ALTER TABLE hourly_weathers DROP COLUMN precipitation_type").Error)
	require.NoError(t, db.Exec("INSERT INTO hourly_weathers (daily_events_id, time) VALUES (1, CURRENT_TIMESTAMP)").Error)

	require.NoError(t, mgr.Initialize(), "populated old tables must upgrade")
	require.NoError(t, mgr.validateV2SchemaIntegrity())

	colsAfter, err := sqliteColumnLister(db, "detections")
	require.NoError(t, err)
	assert.Contains(t, colsAfter, "clip_sample_rate", "AutoMigrate must add the clip_sample_rate column")
	assert.ElementsMatch(t, colsWith, colsAfter, "AutoMigrate adds exactly the clip_sample_rate and original_label_id columns")

	var nullable int64
	require.NoError(t, db.Raw(
		"SELECT COUNT(*) FROM pragma_table_info('detections') WHERE name = 'original_label_id' AND \"notnull\" = 0").
		Scan(&nullable).Error)
	assert.Equal(t, int64(1), nullable, "the column is nullable")

	var det entities.Detection
	require.NoError(t, db.First(&det).Error)
	assert.Nil(t, det.ClipSampleRate, "pre-existing rows read NULL")
	assert.Nil(t, det.OriginalLabelID, "pre-existing rows read NULL")
	require.NotNil(t, det.ClipName)
	assert.Equal(t, "old.wav", *det.ClipName, "the existing row survives")

	weatherCols, err := sqliteColumnLister(db, "hourly_weathers")
	require.NoError(t, err)
	assert.Contains(t, weatherCols, "precipitation", "AutoMigrate must add the precipitation column")
	assert.Contains(t, weatherCols, "precipitation_type", "AutoMigrate must add the precipitation_type column")

	var row struct {
		Rows       int64
		NullPrecip int64
		NullType   int64
	}
	require.NoError(t, db.Raw(`SELECT COUNT(*) AS rows,
		COALESCE(SUM(precipitation IS NULL), 0) AS null_precip,
		COALESCE(SUM(precipitation_type IS NULL), 0) AS null_type
		FROM hourly_weathers`).Scan(&row).Error)
	assert.Equal(t, int64(1), row.Rows, "the existing observation must survive the upgrade")
	assert.Equal(t, int64(1), row.NullPrecip, "old rows must read NULL precipitation")
	assert.Equal(t, int64(1), row.NullType, "old rows must read NULL precipitation_type")
}
