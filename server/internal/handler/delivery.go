package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// deliveryWaitKey is the issue metadata key of a merge held until it is
// deployed. Its value is the delivery class at the merge (RC-308).
const deliveryWaitKey = "delivery_wait"

// deliveryClass is the strictest class among the issue's merged pull requests.
// "" means unclassified (no readable delivery.toml, a non-GitHub pull request
// or no GitHub client), so the merge is not held or finished on its account.
func (h *Handler) deliveryClass(ctx context.Context, workspaceID pgtype.UUID, prs []db.ListIssueLinkedPullRequestStatesRow) string {
	if h.DeployAncestry == nil {
		return ""
	}
	// Runs inside a webhook delivery, which GitHub gives ten seconds.
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	class := ghsnapshot.DeliveryNone
	for _, row := range prs {
		if row.Provider != "github" {
			return ""
		}
		var one string
		pr, err := h.Queries.GetGitHubPullRequestInWorkspace(ctx, db.GetGitHubPullRequestInWorkspaceParams{ID: row.ID, WorkspaceID: workspaceID})
		if err == nil {
			one, err = h.DeployAncestry.DeliveryClass(ctx, pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber)
		}
		if err != nil {
			slog.Info("delivery: pull request not classified", "err", err, "pr_id", uuidToString(row.ID))
			return ""
		}
		class = ghsnapshot.StricterDelivery(class, one)
	}
	return class
}

// stepHandlerAssigned reports whether the issue is still assigned to the
// handler of the step it is on: the run a held merge owes is that handler's.
func (h *Handler) stepHandlerAssigned(ctx context.Context, issue db.Issue) bool {
	def, project, err := issueworkflow.ForProject(ctx, h.Queries, issue.WorkspaceID, issue.ProjectID)
	if err != nil || def == nil {
		return false
	}
	step, ok := def.Step(issue.Status)
	if !ok || !step.HandsOff() {
		return false
	}
	kind, id, ok := issueworkflow.ResolveHandler(step, project, issue.CreatorType, issue.CreatorID)
	return ok && issue.AssigneeType.String == kind && issue.AssigneeID == id
}

// deliveryWaitPage is how many deployed holds one query returns.
const deliveryWaitPage = 50

// releaseDeliveries finishes the held merges that are now deployed.
func (h *Handler) releaseDeliveries(ctx context.Context) error {
	// Pages by id, so holds that stay cannot crowd out the ones behind them.
	after := pgtype.UUID{Valid: true}
	for {
		waits, err := h.Queries.ListDeployedDeliveryWaits(ctx, db.ListDeployedDeliveryWaitsParams{After: after})
		if err != nil {
			return err
		}
		for _, w := range waits {
			h.releaseDelivery(ctx, w.WorkspaceID, w.ID)
			after = w.ID
		}
		if len(waits) < deliveryWaitPage {
			return nil
		}
	}
}

func (h *Handler) releaseDelivery(ctx context.Context, workspaceID, issueID pgtype.UUID) {
	issue, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: issueID, WorkspaceID: workspaceID})
	var prs []db.ListIssueLinkedPullRequestStatesRow
	if err == nil {
		prs, err = h.Queries.ListIssueLinkedPullRequestStates(ctx, issueID)
	}
	if err != nil {
		slog.Warn("delivery: load held merge failed", "err", err, "issue_id", uuidToString(issueID))
		return
	}
	var metadata map[string]any
	_ = json.Unmarshal(issue.Metadata, &metadata)
	// A pull request merged while waiting can need more than the first one did.
	done := metadata[deliveryWaitKey] == ghsnapshot.DeliveryPipeline
	if done {
		class := h.deliveryClass(ctx, workspaceID, prs)
		done = class == ghsnapshot.DeliveryNone || class == ghsnapshot.DeliveryPipeline
	}
	if err := h.claimDelivery(ctx, workspaceID, issueID, prs, done); err != nil {
		slog.Warn("delivery: release failed", "err", err, "issue_id", uuidToString(issueID))
	}
}

// claimDelivery removes the hold and acts on it under the issue's row lock.
// Classification calls GitHub, so pull requests, deployments, the switches and
// the issue may all have changed: what authorizes the release is read here.
func (h *Handler) claimDelivery(ctx context.Context, workspaceID, issueID pgtype.UUID, classified []db.ListIssueLinkedPullRequestStatesRow, done bool) error {
	tx, err := h.beginWakeupWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	// The lock holds off new pull request links until the release is written.
	issue, err := q.LockIssueByIDForUpdate(ctx, issueID)
	if err != nil {
		return err
	}
	ready, err := q.ListDeployedDeliveryWaits(ctx, db.ListDeployedDeliveryWaitsParams{IssueID: issueID, After: pgtype.UUID{Valid: true}})
	if err != nil {
		return err
	}
	prs, err := q.ListIssueLinkedPullRequestStates(ctx, issueID)
	// Not what was classified, or no longer deployed: the next sweep starts over.
	if err != nil || len(ready) == 0 || !samePullRequests(classified, prs) {
		return err
	}
	// Removing the key claims the release, so it happens once.
	claimed, err := q.DeleteIssueMetadataKey(ctx, db.DeleteIssueMetadataKeyParams{ID: issueID, WorkspaceID: workspaceID, Key: deliveryWaitKey})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	issue.Metadata, issue.Revision = claimed.Metadata, claimed.Revision
	ws, err := q.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return err
	}
	disabled, err := q.GetIssuePRAutoCompleteDisabled(ctx, issueID)
	if err != nil {
		return err
	}
	// Someone moved the issue or turned the automation off since the merge:
	// their choice wins.
	stays := !deliveryGateOn(ws) || disabled || issue.Status != prMergeStatusSetting(ws)
	if !stays && done {
		// Commits the claim with the move; a failed write rolls back both.
		h.moveIssueFromPullRequests(ctx, tx, ws, issue, prAutoCompleteDecision{Target: issuestatus.Done, PRs: prs}, "")
		// A move refused before writing leaves the claim to commit here, so a
		// refusal is not retried on every sweep.
		if err := tx.Commit(ctx); !errors.Is(err, pgx.ErrTxClosed) {
			return err
		}
		return nil
	}
	if err := tx.Commit(ctx); err != nil || stays || !h.stepHandlerAssigned(ctx, issue) {
		return err
	}
	trigger, willRun := h.IssueService.WillEnqueueRun(ctx, service.IssueTriggerInput{
		Issue: issue, PrevStatus: issue.Status, AssigneeChanged: true, EnteredHandoffStep: true,
	}, service.IssueTriggerProbe{})
	logDeclinedIssueRun(ctx, issue, trigger)
	if !willRun {
		return nil
	}
	status, reason := h.dispatchIssueRun(ctx, issue, trigger, "system", "", service.RunActor{}, "")
	if status != DispatchBlocked {
		return nil
	}
	if finalDeliveryRefusal(reason) {
		slog.Warn("delivery: run refused, hold dropped", "reason", reason, "issue_id", uuidToString(issueID))
		return nil
	}
	// Nothing was queued: hold again so the next sweep retries.
	live, _ := json.Marshal(ghsnapshot.DeliveryLive)
	_, err = h.Queries.SetIssueMetadataKey(ctx, db.SetIssueMetadataKeyParams{ID: issueID, WorkspaceID: workspaceID, Key: deliveryWaitKey, Value: live})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// finalDeliveryRefusal reports a refusal that waiting does not clear: someone
// has to change the issue, the agent or the settings. Retrying it on every
// sweep does nothing; ReconcileDelivery picks the merge up after the change.
func finalDeliveryRefusal(reason DispatchReasonCode) bool {
	switch reason {
	case ReasonAttributionBlocked, ReasonProjectAccessBlocked, ReasonIssueInTriage,
		ReasonInvocationNotAllowed, ReasonTargetUnavailable, ReasonAgentRuntimeRequired,
		ReasonRuntimeUnusable, ReasonRuntimeAccessDenied, ReasonRuntimeProfileMissing:
		return true
	}
	return false
}
