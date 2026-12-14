//go:build integration

package v2

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
)

// TestMySQLManager_ExistsAndInitialize runs a manager against the shared test server
// for both table layouts: the bare names of a fresh install and the v2_ prefixed names
// of the migration. Exists must report false on an empty database and true once
// Initialize created the schema, and the core tables must carry the layout's prefix.
func TestMySQLManager_ExistsAndInitialize(t *testing.T) {
	tests := []struct {
		name        string
		useV2Prefix bool
		wantPrefix  string
	}{
		{name: "bare tables", useV2Prefix: false, wantPrefix: ""},
		{name: "v2 prefixed tables", useV2Prefix: true, wantPrefix: v2TablePrefix},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dropAllTables(t, coexTestDB, coexTestDBName)
			t.Cleanup(func() { dropAllTables(t, coexTestDB, coexTestDBName) })

			mgr := newTestMySQLManager(t, tt.useV2Prefix)
			t.Cleanup(func() { _ = mgr.Close() })

			assert.True(t, mgr.IsMySQL())
			assert.Equal(t, tt.wantPrefix, mgr.TablePrefix())
			assert.Contains(t, mgr.Path(), coexTestHost)
			assert.Contains(t, mgr.Path(), coexTestDBName)

			assert.False(t, mgr.Exists(), "an empty database holds no v2 schema")

			require.NoError(t, mgr.Initialize())

			assert.True(t, mgr.Exists(), "Initialize creates the migration_states table Exists looks for")
			for _, base := range []string{"labels", "ai_models", "detections", "migration_states"} {
				assert.True(t, mgr.DB().Migrator().HasTable(tt.wantPrefix+base), "table %s%s", tt.wantPrefix, base)
			}
		})
	}
}

// TestCheckMySQLHasFreshV2Schema_RequiresDetectionsTable reproduces the GitHub #3575
// wedge against a real MySQL server: a no-prefix migration_states "completed" marker
// must NOT be treated as a usable fresh v2 schema when the detections data table is
// missing. Otherwise initializeV2OnlyMode picks useV2Prefix=false and every v2 query
// targets a bare `detections` table that does not exist.
func TestCheckMySQLHasFreshV2Schema_RequiresDetectionsTable(t *testing.T) {
	dropAllTables(t, coexTestDB, coexTestDBName)
	t.Cleanup(func() { dropAllTables(t, coexTestDB, coexTestDBName) })
	settings := buildTestSettings(coexTestHost, coexTestPort, coexTestDBName, coexTestUser, coexTestPassword)

	// Build a healthy fresh (no v2_ prefix) v2 schema.
	mgr := newTestMySQLManager(t, false)
	t.Cleanup(func() { _ = mgr.Close() })
	require.NoError(t, mgr.Initialize())
	require.NoError(t, mgr.DB().Model(&entities.MigrationState{}).
		Where("id = 1").
		Update("state", entities.MigrationStatusCompleted).Error)

	// Healthy: completed marker AND detections table present.
	fresh, err := CheckMySQLHasFreshV2Schema(settings)
	require.NoError(t, err)
	assert.True(t, fresh, "a completed marker with a detections table is a usable fresh v2 schema")

	// #3575: drop the detections data table but leave the completed marker behind.
	require.NoError(t, mgr.DB().Migrator().DropTable("detections"))
	fresh, err = CheckMySQLHasFreshV2Schema(settings)
	require.NoError(t, err)
	assert.False(t, fresh, "a stale completed marker without a detections table must not be treated as fresh v2")
}
