package service

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Check the target's current binding after the existing fallback worker has
// applied any approved move.
func evaluateProviderRoute(ctx context.Context, tx pgx.Tx, wake db.IssueWakeup) (bool, string, map[string]any, error) {
	var runtimeID pgtype.UUID
	var provider string
	err := tx.QueryRow(ctx, `
		SELECT r.id, r.provider
		FROM agent a
		JOIN agent_runtime r ON r.id=a.runtime_id AND r.workspace_id=a.workspace_id
		JOIN issue i ON i.id=$3 AND i.workspace_id=a.workspace_id
		CROSS JOIN LATERAL (SELECT a.id AS agent_id, i.id AS issue_id, i.status AS workflow_step,
			0 AS priority, 'issue_wakeup' AS originator_source) task
		WHERE a.id=$1 AND a.workspace_id=$2 AND a.archived_at IS NULL
		  AND `+RecoveryAllowedSQL("i.id", "a.id")+`
		  AND r.status='online' AND r.paused_at IS NULL AND r.pilot_generation IS NULL
		  AND r.owner_id IS NOT NULL AND a.owner_id IS NOT NULL
		  AND (r.owner_id=a.owner_id OR r.visibility='public' OR a.owner_id=ANY(r.shared_with))
		  AND r.metadata->>'provider_hold_since' IS NULL
		  AND provider_wait_reason(task,r) IS NULL
		  AND NOT runtime_fallback_holds_task(a.id,r.id,i.id,NULL,NULL)
		  AND NOT COALESCE(runtime_prompt_cache_held(r.id,a.workspace_id,now()),false)`,
		wake.AgentID, wake.WorkspaceID, wake.IssueID).Scan(&runtimeID, &provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil, nil
	}
	if err != nil {
		return false, "", nil, err
	}
	id := util.UUIDToString(runtimeID)
	return true, "provider-route:" + id, map[string]any{"runtime_id": id, "provider": provider}, nil
}
