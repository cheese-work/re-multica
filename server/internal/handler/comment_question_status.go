package handler

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/agentquestion"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// RC-345: an agent question is a decision a person has to make, so the issue
// waits in the workspace's cheese_decision status while a question is open.
// A workspace that does not define the status keeps the old behaviour.
const cheeseDecisionStatus = "cheese_decision"

// statusDefined reports whether the workspace has an active catalog entry
// for key.
func statusDefined(ctx context.Context, q *db.Queries, workspaceID pgtype.UUID, key string) bool {
	if issuestatus.IsBuiltIn(key) {
		return true
	}
	entry, err := q.GetIssueStatusEntryByKey(ctx, db.GetIssueStatusEntryByKeyParams{WorkspaceID: workspaceID, Key: key})
	return err == nil && !entry.ArchivedAt.Valid
}

// questionParksIssue reports whether a new question moves issue to
// cheese_decision: the workspace defines it, the issue is not there already
// and has not ended.
func questionParksIssue(ctx context.Context, q *db.Queries, issue db.Issue) bool {
	if issue.Status == cheeseDecisionStatus || !statusDefined(ctx, q, issue.WorkspaceID, cheeseDecisionStatus) {
		return false
	}
	category, err := issuestatus.CategoryWithError(ctx, q, issue.WorkspaceID, issue.Status)
	return err == nil && category != issuestatus.CategoryDone && category != issuestatus.CategoryClosed
}

// withQuestionPriorStatus records the status the question moves the issue out
// of in the stored payload, so the answer can put it back.
func withQuestionPriorStatus(encoded []byte, prior string) []byte {
	var p agentquestion.Payload
	if json.Unmarshal(encoded, &p) != nil {
		return encoded
	}
	p.PriorStatus = prior
	if out, err := json.Marshal(p); err == nil {
		return out
	}
	return encoded
}

func moveIssueStatus(ctx context.Context, q *db.Queries, issue db.Issue, status string, source pgtype.UUID) (db.Issue, error) {
	return q.UpdateIssueStatus(ctx, db.UpdateIssueStatusParams{ID: issue.ID, Status: status, WorkspaceID: issue.WorkspaceID, SourceTaskID: source})
}

// restoreIssueAfterAnswer runs in the answer's transaction, after the
// question is marked answered. When the issue still waits in cheese_decision
// and no other question is open, it returns to the status the card recorded;
// todo, backlog, nothing recorded and a status that is gone or ended all
// become in_progress, because the agent resumes work. The second result is
// false when the issue was left alone.
func restoreIssueAfterAnswer(ctx context.Context, q *db.Queries, issue db.Issue, question db.Comment) (db.Issue, bool, error) {
	current, err := q.GetIssue(ctx, issue.ID)
	if err != nil || current.Status != cheeseDecisionStatus {
		return current, false, err
	}
	open, err := q.CountOpenQuestionsOnIssue(ctx, db.CountOpenQuestionsOnIssueParams{IssueID: current.ID, WorkspaceID: current.WorkspaceID})
	if err != nil || open > 0 {
		return current, false, err
	}
	var p agentquestion.Payload
	_ = json.Unmarshal(question.Question, &p)
	target := p.PriorStatus
	if category, cerr := issuestatus.CategoryWithError(ctx, q, current.WorkspaceID, target); target == "" || target == issuestatus.Todo ||
		target == issuestatus.Backlog || cerr != nil || category == issuestatus.CategoryDone || category == issuestatus.CategoryClosed ||
		!statusDefined(ctx, q, current.WorkspaceID, target) {
		target = issuestatus.InProgress
	}
	updated, err := moveIssueStatus(ctx, q, current, target, pgtype.UUID{})
	return updated, err == nil, err
}

// publishQuestionStatus tells clients the question or its answer moved the
// issue, after the transaction committed.
func (h *Handler) publishQuestionStatus(ctx context.Context, prev, updated db.Issue, actorType, actorID string) {
	resp := issueToResponse(updated, h.getIssuePrefix(ctx, updated.WorkspaceID))
	h.fillStatusCategory(ctx, updated.WorkspaceID, projectaccess.Hidden{}, &resp)
	h.publish(protocol.EventIssueUpdated, uuidToString(updated.WorkspaceID), actorType, actorID, map[string]any{
		"issue":          resp,
		"status_changed": true,
		"prev_status":    prev.Status,
		"creator_type":   updated.CreatorType,
		"creator_id":     uuidToString(updated.CreatorID),
		"source":         "agent_question",
	})
}
