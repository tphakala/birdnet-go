package entities

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestMigrationState_AuxiliaryDataOutcome(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	other := started.Add(time.Minute)
	state := func(status AuxiliaryDataStatus, s MigrationStatus, startedAt, auxStartedAt *time.Time) *MigrationState {
		return &MigrationState{State: s, StartedAt: startedAt, AuxiliaryDataStatus: status, AuxiliaryDataStartedAt: auxStartedAt}
	}

	tests := []struct {
		name  string
		state *MigrationState
		want  AuxiliaryDataStatus
	}{
		{"recorded for the current attempt", state(AuxiliaryDataStatusSucceeded, MigrationStatusCompleted, &started, &started), AuxiliaryDataStatusSucceeded},
		{"recorded while in cutover", state(AuxiliaryDataStatusSucceeded, MigrationStatusCutover, &started, &started), AuxiliaryDataStatusSucceeded},
		{"recorded on a failed migration", state(AuxiliaryDataStatusFailed, MigrationStatusFailed, &started, &started), AuxiliaryDataStatusFailed},
		{"failed while validating", state(AuxiliaryDataStatusFailed, MigrationStatusValidating, &started, &started), AuxiliaryDataStatusFailed},
		{"not required", state(AuxiliaryDataStatusNotRequired, MigrationStatusCompleted, &started, &started), AuxiliaryDataStatusNotRequired},
		{"nothing stored", state(AuxiliaryDataStatusUnknown, MigrationStatusCompleted, &started, &started), AuxiliaryDataStatusUnknown},
		{"idle row with leftover columns", state(AuxiliaryDataStatusSucceeded, MigrationStatusIdle, &started, &started), AuxiliaryDataStatusUnknown},
		{"attempt marker differs", state(AuxiliaryDataStatusSucceeded, MigrationStatusCompleted, &other, &started), AuxiliaryDataStatusUnknown},
		{"no attempt marker", state(AuxiliaryDataStatusSucceeded, MigrationStatusCompleted, &started, nil), AuxiliaryDataStatusUnknown},
		{"no start time", state(AuxiliaryDataStatusSucceeded, MigrationStatusCompleted, nil, &started), AuxiliaryDataStatusUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.state.AuxiliaryDataOutcome())
		})
	}
}

// TestMigrationState_StatusPredicates pins IsActive, CanPause, CanResume,
// CanCancel and CanRetryValidation for every status. The api v2 migration
// status endpoint reports CanPause, CanResume, CanCancel and
// CanRetryValidation to the UI (internal/api/v2/imports/migration.go:392-395).
func TestMigrationState_StatusPredicates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		state              MigrationStatus
		active             bool
		canPause           bool
		canResume          bool
		canCancel          bool
		canRetryValidation bool
	}{
		{MigrationStatusIdle, false, false, false, false, false},
		{MigrationStatusInitializing, true, false, false, true, false},
		{MigrationStatusDualWrite, true, true, false, true, false},
		{MigrationStatusPaused, false, false, true, true, false},
		{MigrationStatusMigrating, true, true, false, true, false},
		{MigrationStatusValidating, true, false, false, true, false},
		{MigrationStatusCutover, true, false, false, true, false},
		{MigrationStatusCompleted, false, false, false, false, false},
		{MigrationStatusFailed, false, false, false, true, true},
	}

	for _, tt := range tests {
		t.Run(string(tt.state), func(t *testing.T) {
			t.Parallel()
			state := &MigrationState{State: tt.state}
			assert.Equal(t, tt.active, state.IsActive(), "IsActive")
			assert.Equal(t, tt.canPause, state.CanPause(), "CanPause")
			assert.Equal(t, tt.canResume, state.CanResume(), "CanResume")
			assert.Equal(t, tt.canCancel, state.CanCancel(), "CanCancel")
			assert.Equal(t, tt.canRetryValidation, state.CanRetryValidation(), "CanRetryValidation")
		})
	}
}
