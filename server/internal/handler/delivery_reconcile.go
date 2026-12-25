package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/transitiongate"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// What the reconciler does, or would do, with one issue.
const (
	reconcileComplete = "complete" // move to done: the change needs no deployment
	reconcileHold     = "hold"     // wait for the deployment like a new merge

	reconcileWaiting      = "waiting_for_deploy"
	reconcileAutoOff      = "auto_complete_off"
	reconcileUnclassified = "unclassified"
	reconcileRefused      = "refused"
	reconcileNoHandler    = "no_handler"
	reconcileWithPerson   = "assigned_to_person"
	reconcileHasRun       = "has_run"
	reconcileChanged      = "changed" // the issue moved on while being read
	reconcileFailed       = "failed"
)

type deliveryReconcileItem struct {
	ID         string `json:"id"`
	Identifier string `json:"identifier"`
	Class      string `json:"class"`
	Outcome    string `json:"outcome"`
	Detail     string `json:"detail"`
}

// ReconcileDelivery (POST /api/workspaces/{id}/delivery/reconcile) picks up
// merges left in the merge status with no hold and no run (RC-308): merged
// before the gate was on, a move the transition gate refused, a run that was
// never queued or that failed. It starts no run itself: an issue that needs one
// goes back under the deployment hold, which the sweep releases once deployed.
// It reports only, unless dry_run=false. Pages of 50, continued with ?after.
func (h *Handler) ReconcileDelivery(w http.ResponseWriter, r *http.Request) {
	if isMachineCredentialActor(r) {
		writeError(w, http.StatusForbidden, humanActorOnlyMessage)
		return
	}
	workspaceID := chi.URLParam(r, "id")
	if _, ok := h.requireWorkspaceRole(w, r, workspaceID, "workspace not found", "owner", "admin"); !ok {
		return
	}
	wsID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace_id")
	if !ok {
		return
	}
	after := pgtype.UUID{Valid: true}
	if v := r.URL.Query().Get("after"); v != "" {
		if after, ok = parseUUIDOrBadRequest(w, v, "after"); !ok {
			return
		}
	}
	dryRun := r.URL.Query().Get("dry_run") != "false"
	// An apply outlives a client that hangs up, as the merge itself does.
	ctx := context.WithoutCancel(r.Context())
	ws, err := h.Queries.GetWorkspace(ctx, wsID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load workspace")
		return
	}
	if !dryRun && !deliveryGateOn(ws) {
		writeError(w, http.StatusConflict, "turn on delivery_gate before reconciling; a dry run works without it")
		return
	}
	status, next := prMergeStatusSetting(ws), ""
	items := []deliveryReconcileItem{}
	if status != prMergeStatusNone && status != issuestatus.Done {
		issues, err := h.Queries.ListStrandedDeliveries(ctx, db.ListStrandedDeliveriesParams{WorkspaceID: wsID, Status: status, After: after})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to list issues")
			return
		}
		prefix := h.getIssuePrefix(ctx, wsID)
		for _, issue := range issues {
			item := deliveryReconcileItem{ID: uuidToString(issue.ID), Identifier: issueToResponse(issue, prefix).Identifier}
			if err := h.reconcileDelivery(ctx, ws, issue, dryRun, &item); err != nil {
				slog.Warn("delivery: reconcile failed", "err", err, "issue_id", item.ID)
				item.Outcome = reconcileFailed
			}
			items = append(items, item)
		}
		if len(issues) == 50 {
			next = uuidToString(issues[49].ID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"dry_run": dryRun, "gate_enabled": deliveryGateOn(ws), "merge_status": status, "issues": items, "next_after": next,
	})
}

// reconcileDelivery decides one stranded issue and, unless dryRun, applies it.
func (h *Handler) reconcileDelivery(ctx context.Context, ws db.Workspace, issue db.Issue, dryRun bool, item *deliveryReconcileItem) error {
	var metadata map[string]any
	_ = json.Unmarshal(issue.Metadata, &metadata)
	if metadata[deliveryWaitKey] != nil {
		item.Outcome = reconcileWaiting
		return nil
	}
	disabled, err := h.Queries.GetIssuePRAutoCompleteDisabled(ctx, issue.ID)
	if err != nil || disabled {
		item.Outcome = reconcileAutoOff
		return err
	}
	prs, err := h.Queries.ListIssueLinkedPullRequestStates(ctx, issue.ID)
	if err != nil {
		return err
	}
	if item.Class = h.deliveryClass(ctx, ws.ID, prs); item.Class == "" {
		item.Outcome = reconcileUnclassified
		return nil
	}
	if item.Class != ghsnapshot.DeliveryLive {
		if err := transitiongate.Check(ctx, h.Queries, ws.ID, issue.ID, issue.Status, issuestatus.Done, ""); err != nil {
			item.Outcome, item.Detail = reconcileRefused, err.Error()
			return nil
		}
	}
	hold := db.HoldStrandedDeliveryParams{ID: issue.ID, WorkspaceID: ws.ID, Revision: issue.Revision, Class: item.Class}
	switch item.Class {
	case ghsnapshot.DeliveryNone:
		item.Outcome = reconcileComplete
		if dryRun {
			return nil
		}
		h.moveIssueFromPullRequests(ctx, nil, ws, issue, prAutoCompleteDecision{Target: issuestatus.Done, PRs: prs}, "")
		moved, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: issue.ID, WorkspaceID: ws.ID})
		if err == nil && moved.Status != issuestatus.Done {
			item.Outcome = reconcileFailed
		}
		return err
	case ghsnapshot.DeliveryLive:
		def, project, err := issueworkflow.ForProject(ctx, h.Queries, ws.ID, issue.ProjectID)
		if err != nil {
			return err
		}
		item.Outcome = reconcileNoHandler
		if def == nil {
			return nil
		}
		step, ok := def.Step(issue.Status)
		if !ok || !step.HandsOff() {
			return nil
		}
		kind, id, ok := issueworkflow.ResolveHandler(step, project, issue.CreatorType, issue.CreatorID)
		if !ok || h.handoffTargetRetired(ctx, ws.ID, kind, id) {
			return nil
		}
		if issue.AssigneeType.String != kind || issue.AssigneeID != id {
			hold.AssigneeType, hold.AssigneeID = pgtype.Text{String: kind, Valid: true}, id
			item.Detail = "assigns the step's handler"
		} else if kind == "member" {
			item.Outcome = reconcileWithPerson
			return nil
		}
		ran, err := h.Queries.HasDeliveryRun(ctx, db.HasDeliveryRunParams{IssueID: issue.ID, Step: issue.Status, HandlerID: id})
		if err != nil || ran {
			item.Outcome, item.Detail = reconcileHasRun, ""
			return err
		}
	}
	item.Outcome = reconcileHold
	if dryRun {
		return nil
	}
	updated, err := h.Queries.HoldStrandedDelivery(ctx, hold)
	if errors.Is(err, pgx.ErrNoRows) {
		item.Outcome = reconcileChanged
		return nil
	}
	if err != nil {
		return err
	}
	resp := issueToResponse(updated, h.getIssuePrefix(ctx, ws.ID))
	h.fillStatusCategory(ctx, ws.ID, projectaccess.Hidden{}, &resp)
	h.publish(protocol.EventIssueUpdated, uuidToString(ws.ID), "system", "", map[string]any{
		"issue": resp, "assignee_changed": hold.AssigneeID.Valid,
		"prev_assignee_type": textToPtr(issue.AssigneeType), "prev_assignee_id": uuidToPtr(issue.AssigneeID),
		"creator_type": issue.CreatorType, "creator_id": uuidToString(issue.CreatorID),
	})
	return nil
}
