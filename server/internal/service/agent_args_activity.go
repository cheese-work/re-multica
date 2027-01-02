package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

// RecordAgentArgsChange adds a counts-only audit row in the caller's settings transaction.
func RecordAgentArgsChange(ctx context.Context, q *db.Queries, agent db.Agent, runtimeID, userID pgtype.UUID, before, after []string) error {
	if slices.Equal(before, after) {
		return nil
	}
	details, _ := json.Marshal(map[string]any{
		"agent_id": agent.ID, "runtime_id": runtimeID,
		"before_count": len(before), "after_count": len(after),
	})
	_, err := q.CreateActivity(ctx, db.CreateActivityParams{
		ID: dbid.NewV7(), WorkspaceID: agent.WorkspaceID,
		ActorType: pgtype.Text{String: string(publicapiv1.ActorMember), Valid: true}, ActorID: userID,
		Action: "agent_args_updated", Details: details,
	})
	return err
}

func (s *TaskService) auditRuntimeOrderArgs(ctx context.Context, q *db.Queries, agent db.Agent, entry db.UpsertRuntimeOrderEntryParams) error {
	plain, sealed := agent.CustomArgs, agent.CustomArgsSealed
	if entry.RuntimeID != agent.RuntimeID {
		stored, err := q.GetRuntimeArguments(ctx, db.GetRuntimeArgumentsParams{
			AgentID: agent.ID, WorkspaceID: agent.WorkspaceID, RuntimeID: entry.RuntimeID,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		plain, sealed = stored.CustomArgs, stored.CustomArgsSealed
	}
	before, err := s.fallbackArgs(agent.WorkspaceID, plain, sealed)
	if err != nil {
		return errors.New("could not read previous arguments")
	}
	after, err := s.fallbackArgs(agent.WorkspaceID, entry.CustomArgs, entry.CustomArgsSealed)
	if err != nil {
		return errors.New("could not read new arguments")
	}
	return RecordAgentArgsChange(ctx, q, agent, entry.RuntimeID, entry.AuthorizedBy, before, after)
}
