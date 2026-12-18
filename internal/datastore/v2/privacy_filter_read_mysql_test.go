//go:build integration

package v2

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/repository"
	"gorm.io/gorm"
)

// TestMySQL_PrivacyFilterRepositories runs the privacy filter repositories on
// MySQL under both table layouts, on one schema build per layout. It catches
// MySQL-only DDL, cascade, rendering or semantics differences (GREATEST and ON
// DUPLICATE KEY with expressions in the hourly upsert), a wrong v2_ table name in
// a write or a read, and a drop list that orders a table after audio_sources
// (the foreign keys would make Delete fail).
//
// The discard check goes first because it counts whole tables; the other two
// read only their own rows: the hourly check by source id, the reads check by
// its own time ranges. The Delete at the end is asserted under both layouts.
func TestMySQL_PrivacyFilterRepositories(t *testing.T) {
	for _, useV2Prefix := range []bool{true, false} {
		t.Run(fmt.Sprintf("useV2Prefix=%t", useV2Prefix), func(t *testing.T) {
			dropAllTables(t, coexTestDB, coexTestDBName)

			mgr := newTestMySQLManager(t, useV2Prefix)
			t.Cleanup(func() { _ = mgr.Close() })
			require.NoError(t, mgr.Initialize())

			t.Run("discards", func(t *testing.T) {
				exercisePrivacyDiscardRepository(t, mgr.DB(), useV2Prefix, true)
			})
			t.Run("hourly additive upsert", func(t *testing.T) {
				exercisePrivacyHourlyAdditiveUpsertMySQL(t, mgr.DB(), useV2Prefix)
			})
			t.Run("reads", func(t *testing.T) {
				exercisePrivacyReads(t, mgr.DB(), useV2Prefix, true)
			})

			require.NoError(t, mgr.Delete())
		})
	}
}

// exercisePrivacyHourlyAdditiveUpsertMySQL adds hourly deltas for one source
// and checks that the rows of that source accumulate: hits, margin and discards
// add up, and the max score keeps the highest value.
func exercisePrivacyHourlyAdditiveUpsertMySQL(t *testing.T, db *gorm.DB, useV2Prefix bool) {
	t.Helper()
	src := entities.AudioSource{SourceURI: "mysql-test", NodeName: "n", SourceType: entities.SourceTypeFile}
	require.NoError(t, db.Create(&src).Error)

	repo := repository.NewPrivacyFilterHourlyRepository(db, nil, useV2Prefix, true)
	ctx := t.Context()
	row := func(modelID string, threshold int, hits int64, score float64) *entities.PrivacyFilterHourly {
		return &entities.PrivacyFilterHourly{
			HourStart: 3600 * 100, SourceID: src.ID, ModelID: modelID, TriggerType: "label",
			ThresholdMilli: threshold, Hits: hits, MarginLt50: hits, Discards: 1, MaxScore: score,
		}
	}
	// Lower score first, then higher, then lower again: GREATEST must keep 0.9.
	require.NoError(t, repo.AddDelta(ctx, row("m", 50, 2, 0.7)))
	require.NoError(t, repo.AddDelta(ctx, row("m", 50, 3, 0.9)))
	require.NoError(t, repo.AddDelta(ctx, row("m", 50, 1, 0.8)))
	require.NoError(t, repo.AddDelta(ctx, row("m", 60, 1, 0.5)))
	require.NoError(t, repo.AddDelta(ctx, row("other", 50, 1, 0.5)))

	table := "privacy_filter_hourlies"
	if useV2Prefix {
		table = v2TablePrefix + table
	}
	var rows []entities.PrivacyFilterHourly
	require.NoError(t, db.Table(table).Where("source_id = ?", src.ID).Order("id").Find(&rows).Error)
	require.Len(t, rows, 3)
	assert.Equal(t, int64(6), rows[0].Hits)
	assert.Equal(t, int64(6), rows[0].MarginLt50)
	assert.Equal(t, int64(3), rows[0].Discards)
	assert.InDelta(t, 0.9, rows[0].MaxScore, 1e-9)
}
