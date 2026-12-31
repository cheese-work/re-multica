package handler

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/multica-ai/multica/server/internal/issuestatus"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// An agent that stops on a wait has to leave one the platform can end: a
// comment describing it resumes nothing, so the issue stays parked until
// someone notices.
const (
	blockedWithoutTypedWaitCode = "blocked_without_typed_wait"
	blockedWithoutTypedWaitHint = "an agent can move an issue to blocked only with a typed wait: add a blocked_by edge, an --until-* wakeup, or a decision card first"
)

var errBlockedWithoutTypedWait = errors.New(blockedWithoutTypedWaitHint)

// checkAgentBlockedWait refuses an agent's run moving prev to status "blocked"
// when nothing typed would end the wait. A write calls it in its own
// transaction after all its changes, so q reads the blockers it would commit,
// not the ones it found.
func checkAgentBlockedWait(ctx context.Context, q *db.Queries, sql dbExecutor, prev db.Issue, status string) error {
	actor, _ := ctx.Value(wakeupActorKey{}).(wakeupActor)
	if actor.kind != "agent" || status != issuestatus.Blocked || prev.Status == issuestatus.Blocked {
		return nil
	}
	waiting, err := q.IssueHasTypedWait(ctx, db.IssueHasTypedWaitParams{WorkspaceID: prev.WorkspaceID, IssueID: prev.ID})
	if err != nil {
		return fmt.Errorf("check the issue's waits: %w", err)
	}
	if !waiting {
		return errBlockedWithoutTypedWait
	}
	edit, _ := ctx.Value(deadlineEditKey{}).(deadlineEdit)
	if edit.present && edit.basis != "" && edit.instant.After(time.Now()) {
		return nil
	}
	var scheduled bool
	err = sql.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM issue_wakeup
    WHERE workspace_id=$1 AND issue_id=$2 AND system_rule IS NULL
      AND enabled AND condition IS NOT NULL AND on_timeout='wake' AND expires_at > now()
)`, prev.WorkspaceID, prev.ID).Scan(&scheduled)
	if err != nil {
		return fmt.Errorf("check the next deadline review: %w", err)
	}
	if !scheduled {
		return errBlockedWithoutDeadline
	}
	return nil
}

const blockedWithoutDeadlineCode = "blocked_without_deadline"
const blockedWithoutDeadlineHint = "run multica issue wakeup create <issue-id> --until-issue <dependency-id> --expires-at <RFC3339> --on-timeout wake, then multica issue status <issue-id> blocked. For an editable date, run multica issue update <issue-id> --status blocked --due-date <RFC3339> --deadline-basis '<reason>'"

var errBlockedWithoutDeadline = errors.New(blockedWithoutDeadlineHint)
