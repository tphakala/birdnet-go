//go:build integration

package v2only

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
)

// TestV2OnlyDatastore_GetNewSpecies_MySQL runs the new-species query against a real MySQL
// backend, on plain and on v2_ prefixed tables. The query reads each label's first and last
// detection with ORDER BY ... LIMIT 1 scalar subqueries and skips false positives with NOT IN,
// so its syntax and results are checked on MySQL as well as on the SQLite test path.
func TestV2OnlyDatastore_GetNewSpecies_MySQL(t *testing.T) {
	for _, tc := range []struct {
		name        string
		useV2Prefix bool
	}{
		{name: "plain tables", useV2Prefix: false},
		{name: "v2_ prefixed tables", useV2Prefix: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := setupMySQLDatastoreWith(t, mysqlDatastoreOptions{useV2Prefix: tc.useV2Prefix})
			ctx := t.Context()
			day := func(d int) time.Time { return time.Date(2024, 6, d, 8, 30, 0, 0, time.UTC) }
			millis := func(ts time.Time) *int64 { v := ts.UnixMilli(); return &v }

			save := func(sciName string, at time.Time, confidence float64, beginMillis *int64) *entities.Detection {
				t.Helper()
				label, err := ds.label.GetOrCreate(ctx, sciName, ds.defaultModelID, ds.speciesLabelTypeID, ds.avesClassID)
				require.NoError(t, err)
				det := &entities.Detection{
					ModelID:    ds.defaultModelID,
					LabelID:    label.ID,
					DetectedAt: at.Unix(),
					Confidence: confidence,
					BeginTime:  beginMillis,
				}
				require.NoError(t, ds.detection.Save(ctx, det))
				return det
			}
			reviewFalsePositive := func(det *entities.Detection) {
				t.Helper()
				require.NoError(t, ds.manager.DB().Create(&entities.DetectionReview{
					DetectionID: det.ID,
					Verified:    entities.VerificationFalsePositive,
				}).Error)
			}

			// The earliest detection, which also has the earliest begin time, is a false positive.
			reviewFalsePositive(save("Sylvia atricapilla", day(6), 0.95, millis(day(6))))
			// A false positive at the first timestamp, saved first so it has the lowest ID and the
			// highest confidence: it must not become the representative first detection.
			reviewFalsePositive(save("Sylvia atricapilla", day(8), 0.99, nil))
			firstBegin := day(8).Add(-5 * time.Second)
			first := save("Sylvia atricapilla", day(8), 0.7, millis(firstBegin))
			save("Sylvia atricapilla", day(8), 0.8, nil) // same first timestamp, no begin time
			save("Sylvia atricapilla", day(12), 0.6, millis(day(12)))
			reviewFalsePositive(save("Sylvia atricapilla", day(20), 0.9, millis(day(20))))
			save("Sylvia atricapilla", day(30), 0.6, millis(day(30))) // after the window
			save("Turdus merula", day(2), 0.9, millis(day(2)))        // seen before the window: not new
			save("Turdus merula", day(10), 0.9, millis(day(10)))

			got, err := ds.detection.GetNewSpecies(ctx, day(5).Unix(), day(25).Unix(), 100, 0)
			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.Equal(t, "Sylvia atricapilla", got[0].ScientificName)
			assert.Equal(t, day(8).Unix(), got[0].FirstDetected)
			assert.Equal(t, day(30).Unix(), got[0].LastDetected)
			assert.Equal(t, firstBegin.UnixMilli(), got[0].FirstBeginTime)
			assert.Equal(t, first.ID, got[0].DetectionID)
			assert.InDelta(t, 0.8, got[0].Confidence, 1e-9)
			assert.Equal(t, 3, got[0].CountInPeriod)
		})
	}
}
