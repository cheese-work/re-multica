package handler

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/service"
)

var mergeStallCandidates = `
	SELECT p.id, pass.issue_id, pass.task_id, pass.head_sha, pass.base_sha, pass.labels
	FROM agent_review_pass pass
	JOIN github_pull_request p ON p.id=pass.pull_request_id AND p.workspace_id=pass.workspace_id
	JOIN issue_pull_request linked ON linked.issue_id=pass.issue_id AND linked.pull_request_id=p.id
	JOIN issue i ON i.id=pass.issue_id AND i.workspace_id=p.workspace_id
	JOIN agent_task_queue review ON review.id=pass.task_id AND review.issue_id=i.id
	WHERE pass.created_at <= $1 AND p.state IN ('open','draft')
		AND p.head_sha=pass.head_sha AND p.snapshot_head_sha=p.head_sha
		AND p.checks_rollup_state='SUCCESS' AND starts_with(pass.last_status_key, pass.head_sha || ' success ')
		AND i.status IN ('agent_review','in_review') AND i.assignee_type='agent' AND i.triage_state IS NULL
		AND ` + service.RecoveryAllowedSQL("i.id", "i.assignee_id") + `
		AND NOT issue_has_open_blockers(i.workspace_id,i.id)
		AND NOT EXISTS (SELECT 1 FROM agent_task_queue active WHERE active.issue_id=i.id
			AND active.status IN ('queued','dispatched','running','waiting_local_directory','deferred'))
		AND NOT EXISTS (SELECT 1 FROM comment q WHERE q.issue_id=i.id AND q.workspace_id=i.workspace_id
			AND q.question IS NOT NULL AND q.question_answered_at IS NULL AND q.deleted_at IS NULL)
		AND ($2::boolean OR NOT COALESCE(review.context->'merge_stall_heads' ? p.head_sha,false))
		AND NOT EXISTS (SELECT 1 FROM agent_task_queue fired WHERE fired.issue_id=i.id
			AND fired.handoff_note=format('Check merge readiness for passed pull request #%s on %s.',p.pr_number,p.head_sha))`

type mergeStallCandidate struct {
	PRID, IssueID, TaskID pgtype.UUID
	Head, Base            string
	Labels                []string
}

func mergeStallEvidence(pr *ghsnapshot.PRSnapshot, candidate mergeStallCandidate, green bool) bool {
	if !green || pr == nil || !pr.HasChecks || pr.HeadSHA != candidate.Head || pr.BaseSHA != candidate.Base ||
		pr.Labels == nil || pr.Lifecycle == nil || (pr.Lifecycle.State != "open" && pr.Lifecycle.State != "draft") {
		return false
	}
	if !slices.ContainsFunc(pr.Contexts, func(check ghsnapshot.CheckContext) bool { return isReviewInput(check.Name) }) {
		return false
	}
	names := make([]string, 0, len(pr.Labels))
	for _, label := range pr.Labels {
		if strings.EqualFold(label.Name, "hold") {
			return false
		}
		names = append(names, strings.ToLower(label.Name))
	}
	expected := slices.Clone(candidate.Labels)
	for i := range expected {
		expected[i] = strings.ToLower(expected[i])
	}
	slices.Sort(names)
	slices.Sort(expected)
	return slices.Equal(names, expected)
}

func (h *Handler) observeMergeStalls(ctx context.Context) error {
	if !h.PRRefresh.Enabled() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cutoff := time.Now().Add(-30 * time.Minute)
	active := os.Getenv("MULTICA_FLOW_RECOVERY") == "enabled"
	// Rotation keeps a stale hold or unreadable PR from permanently occupying
	// the same positions in each bounded batch.
	rows, err := h.DB.Query(ctx, mergeStallCandidates+" ORDER BY hashtextextended(p.id::text,$3) LIMIT 10", cutoff, active, time.Now().Unix()/60)
	if err != nil {
		return err
	}
	candidates, err := pgx.CollectRows(rows, pgx.RowToStructByPos[mergeStallCandidate])
	if err != nil {
		return err
	}
	for _, candidate := range candidates {
		pr, err := h.Queries.GetGitHubPullRequestByID(ctx, candidate.PRID)
		if err != nil {
			continue
		}
		live, green, _, err := fetchLiveReviewCI(ctx, h.PRRefresh, pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber, candidate.Head)
		if err != nil || !mergeStallEvidence(live, candidate, green) {
			continue
		}
		if active {
			issue, err := h.Queries.GetIssue(ctx, candidate.IssueID)
			if err != nil || !issue.AssigneeID.Valid {
				continue
			}
			note := fmt.Sprintf("Check merge readiness for passed pull request #%d on %s.", pr.PrNumber, candidate.Head)
			err = h.queuePRStallFollowup(ctx, issue, pr, issue.AssigneeID, note, func(conn dbExecutor) (bool, error) {
				var eligible bool
				err := conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM (`+mergeStallCandidates+`) candidate
					WHERE candidate.id=$3 AND candidate.task_id=$4 AND candidate.head_sha=$5
					  AND candidate.base_sha=$6 AND candidate.labels=$7)`,
					cutoff, true, candidate.PRID, candidate.TaskID, candidate.Head, candidate.Base, candidate.Labels).Scan(&eligible)
				return eligible, err
			})
			if err != nil {
				return err
			}
			continue
		}
		tag, err := h.DB.Exec(ctx, `UPDATE agent_task_queue review
			SET context=COALESCE(review.context,'{}'::jsonb) || jsonb_build_object('merge_stall_heads',
				COALESCE(review.context->'merge_stall_heads','{}'::jsonb) || jsonb_build_object($5::text,true))
			WHERE id=$3 AND NOT COALESCE(review.context->'merge_stall_heads' ? $5,false)
			  AND EXISTS (SELECT 1 FROM (`+mergeStallCandidates+`) candidate
				WHERE candidate.id=$4 AND candidate.task_id=$3 AND candidate.head_sha=$5
				  AND candidate.base_sha=$6 AND candidate.labels=$7)`,
			cutoff, false, candidate.TaskID, candidate.PRID, candidate.Head, candidate.Base, candidate.Labels)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			slog.Info("passed PR merge follow-up candidate", "issue_id", uuidToString(candidate.IssueID),
				"pr_id", uuidToString(candidate.PRID), "head_sha", candidate.Head)
		}
	}
	return ctx.Err()
}
