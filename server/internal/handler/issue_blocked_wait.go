package handler

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// blockedWithoutTypedWaitCode and blockedWithoutTypedWaitHint refuse an
// agent's move into blocked that leaves nothing the platform tracks (RC-316).
// A comment that names the wait does not end it: nobody is woken when the
// review lands or the dependency closes, so the issue sits until someone
// notices. The hint names the three waits that do end by themselves.
const (
	blockedWithoutTypedWaitCode = "blocked_without_typed_wait"
	blockedWithoutTypedWaitHint = "an agent can move an issue to blocked only with a typed wait: add a blocked_by edge, an --until-* wakeup, or a decision card first"
)

// agentBlockedMoveLacksWait reports whether this write is an agent's run
// moving the issue into blocked while no typed wait holds it there. Members
// are not checked, an issue already in blocked is not a move into it, and
// blockers the same request adds count as the wait.
func (h *Handler) agentBlockedMoveLacksWait(ctx context.Context, callerType string, prev db.Issue, next pgtype.Text, addsBlockers bool) (bool, error) {
	if callerType != "agent" || !next.Valid || next.String != issuestatus.Blocked || prev.Status == issuestatus.Blocked || addsBlockers {
		return false, nil
	}
	waiting, err := h.Queries.IssueHasTypedWait(ctx, db.IssueHasTypedWaitParams{WorkspaceID: prev.WorkspaceID, IssueID: prev.ID})
	if err != nil {
		return false, err
	}
	return !waiting, nil
}
