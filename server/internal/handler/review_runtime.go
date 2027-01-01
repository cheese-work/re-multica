package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type reviewRuntimeEvidence struct {
	labs, models  []string
	ops, ordinary bool
}

type reviewRuntimeChoice struct {
	id           pgtype.UUID
	cleanSession bool
}

func chooseReviewRuntime(entries []db.ListRuntimeFallbackEntriesRow, evidence reviewRuntimeEvidence) reviewRuntimeChoice {
	var independent, clean reviewRuntimeChoice
	if len(evidence.labs) == 0 || slices.Contains(evidence.labs, "") {
		return independent
	}
	var independentLab string
	for _, entry := range entries {
		lab := agentreview.LabForProvider(entry.Provider)
		blocked := service.RuntimeFallbackBlocked(entry)
		if (lab != "openai" && lab != "anthropic") || len(entry.ExclusiveTags) != 0 || (blocked != "" && blocked != "provider_saver") {
			continue
		}
		if slices.Contains(evidence.labs, lab) {
			if !clean.id.Valid && !evidence.ops &&
				agentreview.CleanSessionAllowed(evidence.ordinary, evidence.labs, evidence.models, lab, entry.Model.String) {
				clean = reviewRuntimeChoice{entry.RuntimeID, true}
			}
			continue
		}
		// Saver capacity is available to eligible reviews. Otherwise prefer
		// OpenAI, followed by the configured order of the independent entries.
		if blocked == "provider_saver" {
			return reviewRuntimeChoice{id: entry.RuntimeID}
		}
		if !independent.id.Valid || lab == "openai" && independentLab != "openai" {
			independent.id, independentLab = entry.RuntimeID, lab
		}
	}
	if independent.id.Valid {
		return independent
	}
	return clean
}

func (h *Handler) reviewRuntimeInput(ctx context.Context, issue db.Issue, task db.AgentTaskQueue) (evidence reviewRuntimeEvidence, applicable bool, err error) {
	reviewer, err := h.isWorkflowReviewer(ctx, issue, task)
	if err != nil || !reviewer {
		return evidence, false, err
	}
	if task.TriggerCommentID.Valid {
		comment, err := h.Queries.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{ID: task.TriggerCommentID, WorkspaceID: issue.WorkspaceID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return evidence, false, err
		}
		// An explicit request starts with "OpsReview request:" and names the
		// workflow reviewer on that line. Discussion and verdicts are prose.
		firstLine, _, _ := strings.Cut(strings.TrimSpace(comment.Content), "\n")
		if comment.IssueID == issue.ID && strings.HasPrefix(strings.ToLower(firstLine), "opsreview request:") &&
			strings.Contains(firstLine, "](mention://agent/"+uuidToString(task.AgentID)+")") {
			evidence.ops = true
			if comment.AuthorType == "agent" && comment.AuthorID != task.AgentID {
				source, err := h.Queries.GetAgentTask(ctx, comment.SourceTaskID)
				if err == nil && source.StartedAt.Valid && source.AgentID == comment.AuthorID && source.IssueID == issue.ID {
					evidence.labs = []string{codeReviewRunLab(ctx, h.Queries, source.ID, issue.WorkspaceID)}
				}
			}
			return evidence, true, nil
		}
	}
	head, err := h.Queries.GetIssueReviewHeadSha(ctx, issue.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return evidence, false, nil
	}
	if err != nil {
		return evidence, false, err
	}
	prs, err := h.Queries.ListPullRequestsByIssue(ctx, issue.ID)
	if err != nil {
		return evidence, false, err
	}
	for _, link := range prs {
		if link.HeadSha != head || (link.State != "open" && link.State != "draft") {
			continue
		}
		if h.PRRefresh == nil || h.PRRefresh.Client() == nil {
			return evidence, true, nil
		}
		pr, err := h.Queries.GetGitHubPullRequestInWorkspace(ctx, db.GetGitHubPullRequestInWorkspaceParams{ID: link.ID, WorkspaceID: issue.WorkspaceID})
		if err != nil {
			return evidence, true, err
		}
		live, err := h.readAgentReviewPR(ctx, h.PRRefresh.Client(), pr)
		if err != nil {
			return evidence, true, err
		}
		if live.HeadSHA != head || live.Labels == nil {
			return evidence, true, nil
		}
		agent, err := h.Queries.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: task.AgentID, WorkspaceID: issue.WorkspaceID})
		if err != nil {
			return evidence, true, err
		}
		if slices.Contains(live.AuthorNames, agent.Name+" (Multica)") {
			return evidence, true, nil
		}
		for i, model := range live.AuthorModels {
			live.AuthorModels[i] = strings.ToLower(strings.TrimSpace(model))
		}
		return reviewRuntimeEvidence{
			labs: live.AuthorLabs, models: live.AuthorModels,
			ordinary: agentreview.Classify(live.Files, live.Labels).Tier == agentreview.Tier01,
		}, true, nil
	}
	return evidence, false, nil
}

func (h *Handler) reviewRuntime(ctx context.Context, issue db.Issue, task db.AgentTaskQueue) (reviewRuntimeChoice, bool, error) {
	ws, err := h.Queries.GetWorkspace(ctx, issue.WorkspaceID)
	if err != nil || !runtimeFallbackEnabled(ws) {
		return reviewRuntimeChoice{}, false, err
	}
	evidence, applicable, err := h.reviewRuntimeInput(ctx, issue, task)
	if err != nil || !applicable {
		return reviewRuntimeChoice{}, applicable, err
	}
	entries, err := h.TaskService.ReviewRuntimeEntries(ctx, h.Queries, issue.WorkspaceID, task.AgentID)
	if err != nil {
		return reviewRuntimeChoice{}, true, err
	}
	if len(entries) == 0 {
		choice, err := h.reviewRuntimeBinding(ctx, issue, task, evidence)
		return choice, true, err
	}
	// Keep the provider admission policy authoritative for saver, including
	// direct requests and priority. A review route never overrides a stop.
	rows, err := h.DB.Query(ctx, `SELECT r.id FROM agent_task_queue t
		JOIN agent_runtime r ON r.workspace_id=$2 AND r.id=ANY($3::uuid[])
		WHERE t.id=$1 AND provider_wait_reason(t,r) IS NULL
		AND NOT runtime_fallback_holds_task(t.agent_id,r.id,t.issue_id,t.chat_session_id,t.autopilot_run_id)`,
		task.ID, issue.WorkspaceID, reviewRuntimeIDs(entries))
	if err != nil {
		return reviewRuntimeChoice{}, true, err
	}
	admitted, err := pgx.CollectRows(rows, pgx.RowTo[pgtype.UUID])
	entries = slices.DeleteFunc(entries, func(entry db.ListRuntimeFallbackEntriesRow) bool {
		return !slices.Contains(admitted, entry.RuntimeID)
	})
	return chooseReviewRuntime(entries, evidence), true, err
}

// A binding already admits normal work without an approved order. Use it
// for review only when its lab is known and independent of all authors.
func (h *Handler) reviewRuntimeBinding(ctx context.Context, issue db.Issue, task db.AgentTaskQueue, evidence reviewRuntimeEvidence) (reviewRuntimeChoice, error) {
	if len(evidence.labs) == 0 || slices.Contains(evidence.labs, "") {
		return reviewRuntimeChoice{}, nil
	}
	var id pgtype.UUID
	var provider string
	err := h.DB.QueryRow(ctx, `SELECT r.id, r.provider FROM agent_task_queue t
		JOIN agent a ON a.id=t.agent_id AND a.workspace_id=$2
		JOIN agent_runtime r ON r.id=a.runtime_id AND r.workspace_id=a.workspace_id
		WHERE t.id=$1 AND r.status='online' AND provider_wait_reason(t,r) IS NULL
		AND NOT runtime_fallback_holds_task(t.agent_id,r.id,t.issue_id,t.chat_session_id,t.autopilot_run_id)`,
		task.ID, issue.WorkspaceID).Scan(&id, &provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return reviewRuntimeChoice{}, nil
	}
	if err != nil {
		return reviewRuntimeChoice{}, err
	}
	lab := agentreview.LabForProvider(provider)
	if (lab != "openai" && lab != "anthropic") || slices.Contains(evidence.labs, lab) {
		return reviewRuntimeChoice{}, nil
	}
	return reviewRuntimeChoice{id: id}, nil
}

func reviewRuntimeIDs(entries []db.ListRuntimeFallbackEntriesRow) []pgtype.UUID {
	ids := make([]pgtype.UUID, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.RuntimeID)
	}
	return ids
}

const reviewRuntimeCleanReason = "Other labs had no eligible runtime in the approved order. Record the review with --same-lab-clean-session-reason and cite the fresh-session receipt."

type reviewRuntimeState struct {
	Selected bool `json:"review_runtime_selected"`
	Clean    bool `json:"review_runtime_clean"`
}

func readReviewRuntimeState(task db.AgentTaskQueue) reviewRuntimeState {
	var state reviewRuntimeState
	_ = json.Unmarshal(task.Context, &state)
	return state
}

func (h *Handler) checkReviewRuntime(ctx context.Context, issue db.Issue, task *db.AgentTaskQueue) *claimBuildFailure {
	choice, applicable, err := h.reviewRuntime(ctx, issue, *task)
	state := readReviewRuntimeState(*task)
	if err == nil && ((!applicable && !state.Selected) || (applicable && choice.id.Valid && choice.id == task.RuntimeID && choice.cleanSession == state.Clean && (!state.Clean || task.ForceFreshSession))) {
		return nil
	}
	if err != nil {
		slog.Warn("review runtime evidence unavailable", "task_id", uuidToString(task.ID), "err", err)
	}
	if err == nil && applicable && !choice.id.Valid {
		requeued, err := h.delayClaimRetry(ctx, task, time.Minute, false, "no eligible review runtime", map[string]any{})
		if err != nil {
			return h.rejectClaimSourceLoad(ctx, task, fmt.Errorf("defer review without a runtime: %w", err), "review runtime", uuidToString(issue.ID))
		}
		if requeued {
			slog.Info("task returned to the queue", "reason", "no eligible review runtime", "task_id", uuidToString(task.ID))
		}
		return &claimBuildFailure{outcome: "no_eligible_review_runtime", settled: true}
	}
	_, delayErr := h.DB.Exec(ctx, `UPDATE agent_task_queue SET not_before=GREATEST(not_before, now()+interval '1 minute')
  WHERE id=$1 AND runtime_id=$2 AND dispatched_at=$3 AND started_at IS NULL`,
		task.ID, task.RuntimeID, task.DispatchedAt)
	if delayErr == nil {
		_, delayErr = h.TaskService.RequeueUnstartedClaim(ctx, *task, "review runtime")
	}
	if delayErr != nil && !errors.Is(delayErr, pgx.ErrNoRows) {
		return h.rejectClaimSourceLoad(ctx, task, fmt.Errorf("defer review runtime: %w", delayErr), "review runtime", uuidToString(issue.ID))
	}
	return &claimBuildFailure{outcome: "review_runtime_wait", settled: true}
}

func (h *Handler) routeQueuedReviews(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	rows, err := h.DB.Query(ctx, `SELECT t.id FROM agent_task_queue t
  JOIN issue i ON i.id=t.issue_id
  JOIN workspace w ON w.id=i.workspace_id
  LEFT JOIN comment c ON c.id=t.trigger_comment_id AND c.workspace_id=w.id
  WHERE t.status='queued' AND t.started_at IS NULL AND t.pilot_runtime_id IS NULL
    AND (t.context @> '{"review_runtime_selected":true}' OR
      (w.settings->>'runtime_fallback_enabled'='true' AND
       (t.workflow_step='agent_review' OR (i.status='agent_review' AND i.assignee_id=t.agent_id)
        OR c.content ~* '^[[:space:]]*OpsReview request:')))
  ORDER BY t.context->>'review_runtime_checked_at' NULLS FIRST, t.created_at, t.id
  LIMIT 50`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[pgtype.UUID])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := h.routeQueuedReview(ctx, id); err != nil && !errors.Is(err, pgx.ErrNoRows) && !service.IsLockNotAvailable(err) {
			slog.Warn("review runtime routing failed", "task_id", uuidToString(id), "err", err)
		}
	}
	return nil
}

func (h *Handler) routeQueuedReview(ctx context.Context, id pgtype.UUID) error {
	// Record the attempt before reading GitHub so transient failures cannot
	// monopolize the batch ahead of later reviews.
	tag, err := h.DB.Exec(ctx, `UPDATE agent_task_queue
  SET context=COALESCE(context, '{}') || jsonb_build_object('review_runtime_checked_at', now())
  WHERE id=$1 AND status='queued' AND started_at IS NULL`, id)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	task, err := h.Queries.GetAgentTask(ctx, id)
	if err != nil || task.Status != "queued" {
		return err
	}
	issue, err := h.Queries.GetIssue(ctx, task.IssueID)
	if err != nil {
		return err
	}
	choice, applicable, err := h.reviewRuntime(ctx, issue, task)
	if err != nil {
		return err
	}
	state := readReviewRuntimeState(task)
	if applicable && !choice.id.Valid {
		return h.noticeReviewWithoutRuntime(ctx, issue, task)
	}
	if !applicable && !state.Selected {
		return nil
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	agent, err := q.GetAgentForUpdate(ctx, task.AgentID)
	if err != nil || agent.WorkspaceID != issue.WorkspaceID {
		return err
	}
	target := choice.id
	if !applicable {
		target = agent.RuntimeID
	}
	if !target.Valid {
		return nil
	}
	if applicable && target == task.RuntimeID && state.Clean == choice.cleanSession {
		return nil
	}
	if _, err := q.LockCapacitySpillTask(ctx, id); err != nil {
		return err
	}
	// Reuse the per-task route and its normal settings loading, access and claim
	// fences. Only queued reviews are moved; the agent binding stays independent.
	tag, err = tx.Exec(ctx, `UPDATE agent_task_queue SET
  runtime_id=$2,
  capacity_spill_from_runtime_id=CASE WHEN $2<>$3 THEN $3 END,
  capacity_spilled_at=CASE WHEN $2<>$3 THEN now() END,
  force_fresh_session=force_fresh_session OR $5,
  context=context || jsonb_build_object('review_runtime_selected',$4::bool,'review_runtime_clean',$5::bool)
  WHERE id=$1 AND status='queued' AND started_at IS NULL AND pilot_runtime_id IS NULL
    AND runtime_id=$6
    AND lock_task_owner_rows(agent_id, issue_id, $2)`,
		id, target, agent.RuntimeID, applicable, choice.cleanSession, task.RuntimeID)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if tag.RowsAffected() != 0 {
		h.TaskService.NotifyRuntimeMayHaveWork(target)
	}
	return nil
}
