package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// A draft can have an effective checks wait even when no agent is queued.
// A conflict wait covers a different event. The run may have no local
// worktree. Resolve the author from GitHub before recording or dispatching.
var draftCIStallSource = `
	SELECT t.id FROM issue i
	JOIN issue_pull_request l ON l.issue_id=i.id
	JOIN github_pull_request p ON p.id=l.pull_request_id AND p.workspace_id=i.workspace_id
	JOIN agent_task_queue t ON t.issue_id=i.id AND ($7::uuid IS NULL OR t.agent_id=$7)
	WHERE i.id=$1 AND p.id=$2 AND p.head_sha=$3 AND p.snapshot_head_sha=$3
		AND p.state='draft' AND p.checks_rollup_state='FAILURE'
		AND i.status='in_progress' AND i.triage_state IS NULL
		AND NOT EXISTS (SELECT 1 FROM comment q WHERE q.issue_id=i.id AND q.workspace_id=i.workspace_id
			AND q.question IS NOT NULL AND q.question_answered_at IS NULL AND q.deleted_at IS NULL)
		AND (t.status IN ('completed','failed','cancelled') OR (t.id=$6 AND t.status='running'))
		AND ($6::uuid IS NULL OR t.id=$6) AND t.started_at IS NOT NULL
		AND ` + service.RecoveryAllowedSQL("i.id", "t.agent_id") + `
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
	return h.checkDraftCIStall(ctx, issueID, pr, pgtype.UUID{})
}

func (h *Handler) checkDraftCIStall(ctx context.Context, issueID pgtype.UUID, pr db.GithubPullRequest, completing pgtype.UUID) error {
	active := os.Getenv("MULTICA_FLOW_RECOVERY") == "enabled"
	note := reviewCITimeoutNote(pr.PrNumber, pr.HeadSha)
	var source pgtype.UUID
	err := h.DB.QueryRow(ctx, draftCIStallSource, issueID, pr.ID, pr.HeadSha, active, note, completing, pgtype.UUID{}).Scan(&source)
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
	author, err := h.draftCIHeadAuthor(ctx, issueID, pr)
	if err != nil || !author.Valid {
		return err
	}
	err = h.DB.QueryRow(ctx, draftCIStallSource, issueID, pr.ID, pr.HeadSha, active, note, completing, author).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if active {
		issue, err := h.Queries.GetIssue(ctx, issueID)
		if err != nil {
			return err
		}
		eligible := func(conn dbExecutor) (bool, error) {
			var currentSource pgtype.UUID
			err := conn.QueryRow(ctx, draftCIStallSource, issueID, pr.ID, pr.HeadSha, true, note, completing, author).Scan(&currentSource)
			if errors.Is(err, pgx.ErrNoRows) {
				return false, nil
			}
			return currentSource == source, err
		}
		// The task has already exited. Admission may decline or a concurrent
		// callback may cover this head. Neither requires it to report again.
		return h.queuePRStallFollowup(ctx, issue, pr, author, note, eligible)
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
		WHERE id=(`+draftCIStallSource+`)`, issueID, pr.ID, pr.HeadSha, false, note, completing, author)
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

// A managed GitHub account can represent several agents. Match the exact head's
// Git author to a unique agent with an issue run covering the author timestamp.
func (h *Handler) draftCIHeadAuthor(ctx context.Context, issueID pgtype.UUID, pr db.GithubPullRequest) (pgtype.UUID, error) {
	var author pgtype.UUID
	if !strings.HasSuffix(pr.AuthorLogin.String, "[bot]") {
		return author, nil
	}
	var commit agentReviewCommit
	path := fmt.Sprintf("/repos/%s/%s/commits/%s", url.PathEscape(pr.RepoOwner), url.PathEscape(pr.RepoName), url.PathEscape(pr.HeadSha))
	if err := h.PRRefresh.Client().GetFreshJSON(ctx, pr.InstallationID, path, &commit); err != nil {
		return author, err
	}
	if commit.SHA != pr.HeadSha || commit.Author.Type != "Bot" ||
		!strings.EqualFold(commit.Author.Login, pr.AuthorLogin.String) || commit.Commit.Author.Date.IsZero() {
		return author, nil
	}
	err := h.DB.QueryRow(ctx, `SELECT (
		SELECT (array_agg(a.id))[1] FROM agent a WHERE a.workspace_id=$2 AND (
			$3=a.name || ' (Multica)' OR
			right($3, length(a.name) + length(' () (Multica)'))=' (' || a.name || ') (Multica)')
		AND EXISTS (SELECT 1 FROM agent_task_queue t WHERE t.issue_id=$1 AND t.agent_id=a.id
			AND $4::timestamptz <= now() AND t.started_at < $4::timestamptz + interval '1 second'
			AND (t.completed_at >= $4 OR t.status='running'))
		HAVING count(*)=1)`, issueID, pr.WorkspaceID, commit.Commit.Author.Name, commit.Commit.Author.Date).Scan(&author)
	return author, err
}

// Protect the handoff before acknowledging a successful terminal report. A CI
// failure discovered after this point is handled by the snapshot callback.
func (h *Handler) checkDraftCIBeforeCompletion(ctx context.Context, task db.AgentTaskQueue) error {
	if os.Getenv("MULTICA_FLOW_RECOVERY") != "enabled" || !h.PRRefresh.Enabled() ||
		task.Status != "running" || !task.IssueID.Valid {
		return nil
	}
	prs, err := h.Queries.ListPullRequestsByIssue(ctx, task.IssueID)
	if err != nil {
		return err
	}
	for _, linked := range prs {
		if linked.State != "draft" || linked.ChecksRollupState.String != "FAILURE" {
			continue
		}
		pr, err := h.Queries.GetGitHubPullRequestByID(ctx, linked.ID)
		if err != nil {
			return err
		}
		if err := h.checkDraftCIStall(ctx, task.IssueID, pr, task.ID); err != nil {
			return err
		}
	}
	return nil
}
