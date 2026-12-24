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

// releaseDeliveries finishes the held merges that are now deployed.
func (h *Handler) releaseDeliveries(ctx context.Context) error {
	waits, err := h.Queries.ListDeployedDeliveryWaits(ctx)
	for _, w := range waits {
		h.releaseDelivery(ctx, w.WorkspaceID, w.ID)
	}
	return err
}

func (h *Handler) releaseDelivery(ctx context.Context, workspaceID, issueID pgtype.UUID) {
	issue, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: issueID, WorkspaceID: workspaceID})
	var ws db.Workspace
	var prs []db.ListIssueLinkedPullRequestStatesRow
	var disabled bool
	if err == nil {
		ws, err = h.Queries.GetWorkspace(ctx, workspaceID)
	}
	if err == nil {
		prs, err = h.Queries.ListIssueLinkedPullRequestStates(ctx, issueID)
	}
	if err == nil {
		disabled, err = h.Queries.GetIssuePRAutoCompleteDisabled(ctx, issueID)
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
	// Removing the key claims the release, so it happens once.
	claimed, err := h.Queries.DeleteIssueMetadataKey(ctx, db.DeleteIssueMetadataKeyParams{ID: issueID, WorkspaceID: workspaceID, Key: deliveryWaitKey})
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("delivery: release failed", "err", err, "issue_id", uuidToString(issueID))
		}
		return
	}
	issue.Metadata, issue.Revision = claimed.Metadata, claimed.Revision
	// Someone moved the issue or turned the automation off since the merge:
	// their choice wins.
	if !deliveryGateOn(ws) || disabled || issue.Status != prMergeStatusSetting(ws) {
		return
	}
	if done {
		h.moveIssueFromPullRequests(ctx, ws, issue, prAutoCompleteDecision{Target: issuestatus.Done, PRs: prs}, "")
		return
	}
	if !h.stepHandlerAssigned(ctx, issue) {
		return
	}
	trigger, willRun := h.IssueService.WillEnqueueRun(ctx, service.IssueTriggerInput{
		Issue: issue, PrevStatus: issue.Status, AssigneeChanged: true, EnteredHandoffStep: true,
	}, service.IssueTriggerProbe{})
	logDeclinedIssueRun(ctx, issue, trigger)
	if willRun {
		h.dispatchIssueRun(ctx, issue, trigger, "system", "", "")
	}
}
