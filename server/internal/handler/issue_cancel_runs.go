package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const issueCancelRunsCode = "cancel_runs_choice_required"

type issueCancelRunsRequired struct{ ids []string }

func (e *issueCancelRunsRequired) Error() string {
	return `Choose cancel_runs="stop" or "keep" (--cancel-runs stop or keep). Active run IDs: ` + strings.Join(e.ids, ", ")
}

func validateIssueCancelRuns(w http.ResponseWriter, action string) bool {
	if action == "" || action == "keep" || action == "stop" {
		return true
	}
	writeError(w, http.StatusBadRequest, "cancel_runs must be stop or keep")
	return false
}

type issueCancelRunsKey struct{}

type issueCancelRuns struct {
	action string
	caller pgtype.UUID
	actor  service.TaskCancellationActor
}

func (h *Handler) withIssueCancelRuns(ctx context.Context, target, action, actorType, actorID string, caller *db.AgentTaskQueue) context.Context {
	if target != issuestatus.Cancelled {
		return ctx
	}
	choice := issueCancelRuns{action: action}
	if caller != nil {
		choice.caller = caller.ID
	}
	if action == "stop" {
		choice.actor = h.taskCancellationActor(ctx, actorType, actorID)
	}
	return context.WithValue(ctx, issueCancelRunsKey{}, choice)
}

// Called under the issue row lock, after its existing wakeup cleanup. The
// cleanup belongs to closing the wakeup rules, so their automatically stopped
// runs are outside the ordinary run choice.
func applyIssueCancelRuns(ctx context.Context, q *db.Queries, issueID pgtype.UUID, dryRun bool) ([]db.AgentTaskQueue, error) {
	choice, _ := ctx.Value(issueCancelRunsKey{}).(issueCancelRuns)
	if choice.action == "keep" || (dryRun && choice.action == "stop") {
		return nil, nil
	}
	tasks, err := q.ListActiveTasksByIssue(ctx, issueID)
	if err != nil {
		return nil, err
	}
	ids := make([]pgtype.UUID, 0, len(tasks))
	for _, task := range tasks {
		if task.ID != choice.caller && !(dryRun && closesWithWakeup(task)) {
			ids = append(ids, task.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if choice.action == "stop" {
		return service.CancelIssueRunsByUser(ctx, q, ids, choice.actor)
	}
	required := &issueCancelRunsRequired{ids: make([]string, 0, len(ids))}
	for _, id := range ids {
		required.ids = append(required.ids, uuidToString(id))
	}
	return nil, required
}

// Dry runs report the same choice as a write without disabling queued wakeups.
func closesWithWakeup(task db.AgentTaskQueue) bool {
	if task.Status != "queued" || task.StartedAt.Valid {
		return false
	}
	var context struct {
		WakeupID *string `json:"wakeup_id"`
	}
	return json.Unmarshal(task.Context, &context) == nil && context.WakeupID != nil
}
