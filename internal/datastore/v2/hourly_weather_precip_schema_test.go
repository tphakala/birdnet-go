package v2

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInitialize_HourlyWeatherPrecipitationUpgradeKeepsRows guards the
// schema-corruption cascade the maintainer flagged: adding the precipitation
// columns to entities.HourlyWeather must let AutoMigrate add them to an
// hourly_weathers table that already holds rows (so they must stay nullable),
// and keep validateV2SchemaIntegrity clean, so v2 init never reports
// ErrV2SchemaCorrupted and falls back to the deprecated legacy path.
func TestInitialize_HourlyWeatherPrecipitationUpgradeKeepsRows(t *testing.T) {
	mgr, err := NewSQLiteManager(Config{DataDir: t.TempDir()})
	require.NoError(t, err)
	t.Cleanup(func() { _ = mgr.Close() })
	require.NoError(t, mgr.Initialize())
	db := mgr.DB()

	// Rebuild the table as it was before the precipitation columns existed,
	// holding one observation.
	require.NoError(t, db.Exec("ALTER TABLE hourly_weathers DROP COLUMN precipitation").Error)
	require.NoError(t, db.Exec("ALTER TABLE hourly_weathers DROP COLUMN precipitation_type").Error)
	require.NoError(t, db.Exec("INSERT INTO hourly_weathers (daily_events_id, time) VALUES (1, CURRENT_TIMESTAMP)").Error)

	require.NoError(t, mgr.Initialize(), "a populated old hourly_weathers table must upgrade")
	require.NoError(t, mgr.validateV2SchemaIntegrity())

	cols, err := sqliteColumnLister(db, "hourly_weathers")
	require.NoError(t, err)
	assert.Contains(t, cols, "precipitation", "AutoMigrate must add the precipitation column")
	assert.Contains(t, cols, "precipitation_type", "AutoMigrate must add the precipitation_type column")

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
