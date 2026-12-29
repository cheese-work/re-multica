package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var (
	// ErrSwitchWorkspaceGone means the workspace was deleted meanwhile.
	ErrSwitchWorkspaceGone = errors.New("workspace not found")
	// ErrSwitchRuntimeInvalid means the target runtime is gone or belongs to
	// another workspace.
	ErrSwitchRuntimeInvalid = errors.New("invalid runtime")
	// ErrSwitchFenced means the agent or runtime was removed during the switch,
	// so the caller must roll back rather than strand queued tasks.
	ErrSwitchFenced = errors.New("the agent or runtime was removed while switching runtimes")
)

// RuntimeSwitch is a locked, not yet written, agent runtime change.
type RuntimeSwitch struct {
	Runtime db.AgentRuntime
	Agent   db.Agent // as it was before the switch
	// Moved is false when the agent was already bound to Runtime.
	Moved bool
}

// PrepareRuntimeSwitch locks what a runtime change needs and moves the agent's
// queued and deferred tasks to the target. The caller then writes the agent
// row on the same transaction and, after commit, wakes the new runtime with
// NotifyRuntimeMayHaveWork when Moved is set. Dispatched, running and waiting
// tasks stay with the daemon that holds them.
//
// Every path that rebinds a live agent goes through here, because the lock
// order matters: workspace (KEY SHARE), runtime (NO KEY UPDATE), then agent
// (UPDATE). The runtime lock is the one access revocation takes, so authorize
// judges a row that cannot change until the binding commits. It must allow
// KEY SHARE, or an enqueue that holds the agent and waits for the runtime would
// deadlock with this. FOR UPDATE on the agent waits out such an enqueue, so its
// row is committed on the old runtime before the move sees it.
func PrepareRuntimeSwitch(ctx context.Context, qtx *db.Queries, workspaceID, agentID, runtimeID pgtype.UUID, authorize func(db.AgentRuntime) error) (RuntimeSwitch, error) {
	if _, err := qtx.LockWorkspaceForChatSessionCreate(ctx, workspaceID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RuntimeSwitch{}, ErrSwitchWorkspaceGone
		}
		return RuntimeSwitch{}, fmt.Errorf("lock workspace: %w", err)
	}
	runtime, err := qtx.LockAgentRuntimeForAccessChange(ctx, runtimeID)
	if err != nil {
		return RuntimeSwitch{}, fmt.Errorf("%w: %w", ErrSwitchRuntimeInvalid, err)
	}
	if runtime.WorkspaceID != workspaceID || runtime.PilotGeneration.Valid {
		return RuntimeSwitch{}, ErrSwitchRuntimeInvalid
	}
	if err := authorize(runtime); err != nil {
		return RuntimeSwitch{}, err
	}
	agent, err := qtx.GetAgentForUpdate(ctx, agentID)
	if err != nil {
		return RuntimeSwitch{}, fmt.Errorf("lock agent: %w", err)
	}
	if agent.RuntimeID == runtime.ID {
		return RuntimeSwitch{Runtime: runtime, Agent: agent}, nil
	}
	moved, err := qtx.ReassignPendingAgentTasksToRuntime(ctx, db.ReassignPendingAgentTasksToRuntimeParams{
		AgentID:      agentID,
		NewRuntimeID: runtime.ID,
	})
	if err != nil {
		return RuntimeSwitch{}, fmt.Errorf("move queued tasks: %w", err)
	}
	if !moved.FenceOk {
		return RuntimeSwitch{}, ErrSwitchFenced
	}
	return RuntimeSwitch{Runtime: runtime, Agent: agent, Moved: true}, nil
}
