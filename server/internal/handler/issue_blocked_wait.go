package handler

import (
	"context"
	"errors"
	"fmt"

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
func checkAgentBlockedWait(ctx context.Context, q *db.Queries, prev db.Issue, status string) error {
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
	return nil
}
