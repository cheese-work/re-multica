package service

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// FreezeRunPreset pins a reserved issue task's run preset to this claim
// attempt. It runs in the claim delivery transaction, after the delivery
// authorization locks, and holds the claim generation first so a superseded,
// cancelled or started task returns ErrClaimGenerationSuperseded and is left
// to its current generation.
//
// A task without a reservation, or whose workspace or agent has run presets
// turned off, claims as before and gets nil. Otherwise the reservation is
// rechecked with RunPresetState: a lapsed one, or a daemon that cannot apply
// presets, is refused with a ClaimDeliveryAuthzError so the task is settled
// before launch. An active one is copied into a new attempt row keyed by the
// claim generation. The reservation itself is never edited.
func FreezeRunPreset(ctx context.Context, qtx *db.Queries, task db.AgentTaskQueue, capable bool, now time.Time, launchArgs func(db.Agent) ([]string, error)) (*db.AgentTaskRunPresetAttempt, error) {
	if _, err := qtx.GetAgentTaskRunPreset(ctx, task.ID); errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if err := lockClaimGeneration(ctx, qtx, task.ID, claimGenerationOf(task)); err != nil {
		return nil, err
	}
	row, why, err := RunPresetState(ctx, qtx, task.ID, now, launchArgs)
	if err != nil {
		return nil, err
	}
	// Disabled is checked first: switching presets off restores the legacy
	// claim, whatever else has changed since the reservation.
	if _, perr := runPresetPolicy(ctx, qtx, db.Agent{ID: row.AgentID, WorkspaceID: row.WorkspaceID}); errors.Is(perr, ErrRunPresetDisabled) {
		return nil, nil
	}
	switch {
	case why != "active":
		return nil, &ClaimDeliveryAuthzError{Reason: "error_run_preset_lapsed", Detail: why}
	case !capable:
		return nil, &ClaimDeliveryAuthzError{Reason: "error_run_preset_unsupported", Detail: "daemon cannot apply run presets"}
	}
	attempt, err := qtx.CreateAgentTaskRunPresetAttempt(ctx, db.CreateAgentTaskRunPresetAttemptParams{TaskID: task.ID, DispatchedAt: task.DispatchedAt})
	if errors.Is(err, pgx.ErrNoRows) {
		// Only the handler that dispatched this generation may freeze it.
		return nil, ErrClaimGenerationSuperseded
	} else if err != nil {
		return nil, err
	}
	return &attempt, nil
}
