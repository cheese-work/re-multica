package service

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

// RecoveryAllowedSQL is shared by candidate selection and the write-side check.
// Only pass SQL identifiers or placeholders as the issue and agent expressions.
func RecoveryAllowedSQL(issue, agent string) string {
	return fmt.Sprintf(`NOT EXISTS (
		SELECT 1 FROM agent_task_queue stopped
		WHERE stopped.issue_id=%[1]s AND stopped.agent_id=%[2]s
		  AND stopped.status='cancelled' AND stopped.cancelled_by_type='%[3]s'
		  AND NOT EXISTS (
			SELECT 1 FROM agent_task_queue resumed
			WHERE resumed.issue_id=stopped.issue_id AND resumed.agent_id=stopped.agent_id
			  AND resumed.created_at>stopped.completed_at AND resumed.retry_of_task_id IS NULL
			  AND ((resumed.context @> '{"member_started":true}' AND resumed.trigger_evidence_kind IS DISTINCT FROM 'comment')
			    OR (resumed.originator_source='direct_human' AND resumed.trigger_evidence_kind='rerun')
			    OR (resumed.originator_source='direct_human' AND resumed.trigger_evidence_kind='comment'
			      AND EXISTS (SELECT 1 FROM comment c WHERE c.id=resumed.trigger_evidence_ref_id
			        AND c.issue_id=stopped.issue_id AND c.author_type='%[3]s' AND c.created_at>stopped.completed_at)))
		  )
	)`, issue, agent, publicapiv1.ActorMember)
}

// RecoveryAllowed rechecks the actual enqueue target in the write transaction.
func RecoveryAllowed(ctx context.Context, tx pgx.Tx, issue, agent pgtype.UUID) (bool, error) {
	var allowed bool
	err := tx.QueryRow(ctx, `SELECT `+RecoveryAllowedSQL("$1", "$2"), issue, agent).Scan(&allowed)
	return allowed, err
}
