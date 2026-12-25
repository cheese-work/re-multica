package main

import (
	"context"
	"log/slog"
	"slices"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// commentMentions are the mentions of a comment that count for notifying,
// subscribing and unread state. It drops the people an agent names outside a
// question card when the workspace's ask guard blocks (util.AskGuardMode).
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

func storedCommentMentions(ctx context.Context, q *db.Queries, c db.Comment) []mention {
	return commentMentions(ctx, q, util.UUIDToString(c.WorkspaceID), c.Content, c.AuthorType, isAgentQuestionPayload(c.Question))
}
