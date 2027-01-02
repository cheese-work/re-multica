package handler

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// A draft can have an effective checks wait even when no agent is queued.
// A conflict wait covers a different event. Require the finished task's
// branch to match the draft so a reviewer cannot be mistaken for its author.
// Check the latest ended run across the issue so an older author run cannot override Stop.
const draftCIStallSource = `
	SELECT t.id FROM issue i
	JOIN issue_pull_request l ON l.issue_id=i.id
	JOIN github_pull_request p ON p.id=l.pull_request_id AND p.workspace_id=i.workspace_id
	JOIN agent_task_queue t ON t.issue_id=i.id AND (t.branch_name=p.branch OR (t.id=$6 AND p.branch=$7))
	WHERE i.id=$1 AND p.id=$2 AND p.head_sha=$3 AND p.snapshot_head_sha=$3
		AND p.state='draft' AND p.checks_rollup_state='FAILURE'
		AND i.status='in_progress' AND i.triage_state IS NULL
		AND NOT EXISTS (SELECT 1 FROM comment q WHERE q.issue_id=i.id AND q.workspace_id=i.workspace_id
			AND q.question IS NOT NULL AND q.question_answered_at IS NULL AND q.deleted_at IS NULL)
		AND (t.status IN ('completed','failed','cancelled') OR (t.id=$6 AND t.status='running'))
		AND ($6::uuid IS NULL OR t.id=$6) AND t.started_at IS NOT NULL
		AND NOT COALESCE((SELECT latest.status='cancelled'
			AND (latest.cancellation_actor_type='member' OR latest.cancellation_actor_type='agent')
			FROM (SELECT ended.status, ended.cancelled_by_type AS cancellation_actor_type
				FROM agent_task_queue ended WHERE ended.issue_id=i.id AND ended.status IN ('completed','failed','cancelled')
				ORDER BY ended.completed_at DESC NULLS LAST, ended.id DESC LIMIT 1) latest), false)
		AND NOT issue_has_open_blockers(i.workspace_id, i.id)
		AND NOT EXISTS (SELECT 1 FROM agent_task_queue active WHERE active.issue_id=i.id AND active.id IS DISTINCT FROM $6::uuid
			AND active.status IN ('queued','dispatched','running','waiting_local_directory','deferred'))
		AND NOT EXISTS (SELECT 1 FROM issue_wakeup w WHERE w.issue_id=i.id AND w.workspace_id=i.workspace_id
			AND w.enabled AND w.paused_reason IS NULL AND (w.expires_at IS NULL OR w.expires_at > now())
			AND (w.max_fires IS NULL OR w.fire_count < w.max_fires)
			AND w.condition @> '{"type":"pull_request","event":"checks_finished"}')
		AND NOT EXISTS (SELECT 1 FROM agent_task_queue marked WHERE marked.issue_id=i.id
			AND (marked.handoff_note=$5 OR (NOT $4::boolean AND marked.context->'draft_ci_stall_heads' ? $3)))
	ORDER BY t.completed_at DESC NULLS LAST, t.id DESC LIMIT 1`

func (h *Handler) observeDraftCIStall(ctx context.Context, issueID pgtype.UUID, pr db.GithubPullRequest) error {
	return h.checkDraftCIStall(ctx, issueID, pr, pgtype.UUID{}, "")
}

func (h *Handler) checkDraftCIStall(ctx context.Context, issueID pgtype.UUID, pr db.GithubPullRequest, completing pgtype.UUID, branch string) error {
	active := os.Getenv("MULTICA_FLOW_RECOVERY") == "enabled"
	note := reviewCITimeoutNote(pr.PrNumber, pr.HeadSha)
	var source pgtype.UUID
	err := h.DB.QueryRow(ctx, draftCIStallSource, issueID, pr.ID, pr.HeadSha, active, note, completing, branch).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	live, _, red, err := fetchLiveReviewCI(ctx, h.PRRefresh, pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber, pr.HeadSha)
	if err != nil || !red || live.Lifecycle.State != "draft" || live.Labels == nil ||
		slices.ContainsFunc(live.Labels, func(label struct{ Name string }) bool { return strings.EqualFold(label.Name, "hold") }) {
		return err
	}
	if active {
		issue, err := h.Queries.GetIssue(ctx, issueID)
		if err != nil {
			return err
		}
		author, err := h.Queries.GetAgentTask(ctx, source)
		if err != nil {
			return err
		}
		eligible := func(conn dbExecutor) (bool, error) {
			var currentSource pgtype.UUID
			err := conn.QueryRow(ctx, draftCIStallSource, issueID, pr.ID, pr.HeadSha, true, note, completing, branch).Scan(&currentSource)
			if errors.Is(err, pgx.ErrNoRows) {
				return false, nil
			}
			return currentSource == source, err
		}
		// The task has already exited. Admission may decline or a concurrent
		// callback may cover this head. Neither requires it to report again.
		return h.queuePRStallFollowup(ctx, issue, pr, author.AgentID, note, eligible)
	}
	tx, err := h.beginWakeupWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('draft-ci-stall:' || $1::text, 0))", issueID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE agent_task_queue
		SET context=COALESCE(context, '{}'::jsonb) || jsonb_build_object('draft_ci_stall_heads',
			COALESCE(context->'draft_ci_stall_heads','{}'::jsonb) || jsonb_build_object($3::text,true))
		WHERE id=(`+draftCIStallSource+`)`, issueID, pr.ID, pr.HeadSha, false, note, completing, branch)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		slog.Info("draft required CI recovery candidate", "issue_id", uuidToString(issueID),
			"pr_id", uuidToString(pr.ID), "head_sha", pr.HeadSha)
	}
	return nil
}

// Protect the handoff before acknowledging a successful terminal report. A CI
// failure discovered after this point is handled by the snapshot callback.
func (h *Handler) checkDraftCIBeforeCompletion(ctx context.Context, task db.AgentTaskQueue, branch string) error {
	if os.Getenv("MULTICA_FLOW_RECOVERY") != "enabled" || !h.PRRefresh.Enabled() ||
		task.Status != "running" || !task.IssueID.Valid {
		return nil
	}
	if branch == "" {
		branch = task.BranchName.String
	}
	if branch == "" {
		return nil
	}
	prs, err := h.Queries.ListPullRequestsByIssue(ctx, task.IssueID)
	if err != nil {
		return err
	}
	for _, linked := range prs {
		if linked.Branch.String != branch || linked.State != "draft" || linked.ChecksRollupState.String != "FAILURE" {
			continue
		}
		pr, err := h.Queries.GetGitHubPullRequestByID(ctx, linked.ID)
		if err != nil {
			return err
		}
		if err := h.checkDraftCIStall(ctx, task.IssueID, pr, task.ID, branch); err != nil {
			return err
		}
	}
	return nil
}
