package main

import (
	"context"
	"log/slog"
	"slices"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// commentMentions are the mentions of a comment that may reach someone: a
// `mentioned` inbox row, an early delivery or a subscription. It drops the people
// an agent names outside a question card when the workspace's ask guard blocks
// (util.AskGuardMode). Who else hears about the comment is decided from
// parseMentions: dropping a name there would widen the audience.
func commentMentions(ctx context.Context, q *db.Queries, workspaceID, content, authorType string, isQuestion bool) []mention {
	mentions := parseMentions(content)
	person := func(m mention) bool { return util.IsPersonMention(m.Type) }
	if authorType != "agent" || isQuestion || !slices.ContainsFunc(mentions, person) {
		return mentions
	}
	ws, err := q.GetWorkspace(ctx, optionalUUID(workspaceID))
	if err != nil {
		slog.Warn("ask guard: load workspace failed; mentions are delivered", "workspace_id", workspaceID, "error", err)
		return mentions
	}
	if util.AskGuardMode(ws.Settings) != util.AskGuardBlock {
		return mentions
	}
	return slices.DeleteFunc(mentions, person)
}
