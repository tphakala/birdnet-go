//go:build integration

package v2

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
)

// TestMySQL_MigrationState_NewColumnsOnExistingTable adds the auxiliary outcome
// and related sync columns to a populated migration_states table through
// Initialize. It binds the related sync cursors to an attempt and records an
// auxiliary outcome, and checks that each attempt marker copied in SQL
// (related_sync_started_at, auxiliary_data_started_at) compares equal to
// started_at after a round trip (datetime(3) on both sides). A related sync marker
// that never compared equal would silently disable the tail sync on MySQL and
// MariaDB, and an auxiliary marker that never compared equal would make the
// recorded outcome read as unknown.
//
// It runs on the prefixed tables only: StateManager reaches the table through the
// GORM model, so the table prefix does not change the SQL under test.
func TestMySQL_MigrationState_NewColumnsOnExistingTable(t *testing.T) {
	dropAllTables(t, coexTestDB, coexTestDBName)

	mgr := newTestMySQLManager(t, true)
	t.Cleanup(func() {
		_ = mgr.Delete()
		_ = mgr.Close()
	})

	// A table from before the auxiliary and related sync columns existed, holding a completed row.
	table := mgr.TablePrefix() + "migration_states"
	started := time.Now().Add(-time.Hour)
	require.NoError(t, mgr.DB().Table(table).AutoMigrate(&preAuxMigrationState{}))
	require.NoError(t, mgr.DB().Table(table).Create(&preAuxMigrationState{
		ID: 1, State: entities.MigrationStatusCompleted, StartedAt: &started,
	}).Error)

	require.NoError(t, mgr.Initialize())

	sm := NewStateManager(mgr.DB())
	state, err := sm.GetState()
	require.NoError(t, err)
	assert.Equal(t, entities.MigrationStatusCompleted, state.State)
	assert.Equal(t, entities.AuxiliaryDataStatusUnknown, state.AuxiliaryDataOutcome(),
		"a row from before the columns existed must read as unknown")
	_, ok := state.RelatedSyncCursors()
	assert.False(t, ok, "a row from before the columns existed must read as unrecorded")

	// A new attempt binds the related sync cursors to it.
	require.NoError(t, mgr.DB().Table(table).Where("id = 1").Update("state", entities.MigrationStatusIdle).Error)
	require.NoError(t, sm.StartMigration(10))
	cursors, err := sm.BeginRelatedSync()
	require.NoError(t, err)
	assert.Equal(t, entities.RelatedSyncCursors{}, cursors)

	require.NoError(t, sm.SetRelatedCommentsCursor(6))
	require.NoError(t, sm.SetRelatedPredictionsCursor(4, 8))
	require.NoError(t, sm.SetRelatedReconciledAt(time.Now()))

	state, err = sm.GetState()
	require.NoError(t, err)
	resumed, ok := state.RelatedSyncCursors()
	require.True(t, ok, "the marker must equal started_at after a MySQL round trip")
	assert.Equal(t, entities.RelatedSyncCursors{CommentID: 6, PredictionNoteID: 4, PredictionResultID: 8}, resumed)
	assert.NotNil(t, state.RelatedReconciledAt)

	// The same attempt records an auxiliary outcome in the same UPDATE as the transition.
	require.NoError(t, sm.TransitionToDualWrite())
	require.NoError(t, sm.TransitionToMigrating())
	require.NoError(t, sm.TransitionToValidatingWithAuxiliaryOutcome(entities.AuxiliaryDataStatusFailed, "boom"))

	state, err = sm.GetState()
	require.NoError(t, err)
	assert.Equal(t, entities.AuxiliaryDataStatusFailed, state.AuxiliaryDataOutcome())
	assert.Equal(t, "boom", state.AuxiliaryDataError)
}
