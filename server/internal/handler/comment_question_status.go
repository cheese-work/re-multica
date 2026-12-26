package handler

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/agentquestion"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/transitiongate"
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
// and has not ended. issue must be the locked row.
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

// questionParking is what a new question did to its issue.
type questionParking struct {
	payload []byte   // the question as stored, with the status to go back to
	prev    db.Issue // the locked issue before the question
	parked  db.Issue // the issue after it
	moved   bool     // the question moved the issue to cheese_decision
}

// parkForQuestion runs first in the transaction that saves a question. It
// locks the issue and decides on that row, not on one read before the
// transaction, so a status a person set in the meantime is never overwritten.
// A question that parks the issue records the status it left; one asked while
// the issue already waits copies it from the card that parked it, so the
// original status survives whichever card is answered last.
func parkForQuestion(ctx context.Context, q *db.Queries, issue db.Issue, payload []byte, source pgtype.UUID) (questionParking, error) {
	locked, err := q.LockIssueForQuestionStatus(ctx, db.LockIssueForQuestionStatusParams{ID: issue.ID, WorkspaceID: issue.WorkspaceID})
	if err != nil {
		return questionParking{payload: payload}, err
	}
	out := questionParking{payload: payload, prev: locked, parked: locked}
	var card agentquestion.Payload
	if err = json.Unmarshal(payload, &card); err != nil {
		return out, err
	}
	if card.HoldsStep != "" {
		// A scoped wait keeps the decision gate even though it does not move status.
		err = transitiongate.Check(ctx, q, locked.WorkspaceID, locked.ID, locked.Status, cheeseDecisionStatus, card.DecisionKind)
		return out, err
	}
	switch {
	case locked.Status == cheeseDecisionStatus:
		if open, err := q.GetOldestOpenQuestionOnIssue(ctx, db.GetOldestOpenQuestionOnIssueParams{IssueID: locked.ID, WorkspaceID: locked.WorkspaceID}); err == nil {
			var p agentquestion.Payload
			if json.Unmarshal(open, &p) == nil && p.PriorStatus != "" {
				out.payload = withQuestionPriorStatus(payload, p.PriorStatus)
			}
		}
	case questionParksIssue(ctx, q, locked):
		var card agentquestion.Payload
		if err = json.Unmarshal(payload, &card); err != nil {
			return out, err
		}
		if err = transitiongate.Check(ctx, q, locked.WorkspaceID, locked.ID, locked.Status, cheeseDecisionStatus, card.DecisionKind); err != nil {
			return out, err
		}
		out.payload = withQuestionPriorStatus(payload, locked.Status)
		out.parked, err = moveIssueStatus(ctx, q, locked, cheeseDecisionStatus, source)
		out.moved = err == nil
	}
	return out, err
}

func moveIssueStatus(ctx context.Context, q *db.Queries, issue db.Issue, status string, source pgtype.UUID) (db.Issue, error) {
	return q.UpdateIssueStatus(ctx, db.UpdateIssueStatusParams{ID: issue.ID, Status: status, WorkspaceID: issue.WorkspaceID, SourceTaskID: source})
}

// restoreIssueAfterAnswer runs in the transaction that closes a question by
// answer, dismissal or delete, after the question is closed. When the issue
// still waits in cheese_decision and no other question is open, it returns to
// the status the card recorded; nothing recorded and a status that is gone or
// ended become in_progress. agentResumes is set for an answer, which starts the
// asking agent, so todo and backlog become in_progress too. The second result
// is false when the issue was left alone. The status set, or none when a
// person had moved the issue, is recorded for a later delete of an answer.
func restoreIssueAfterAnswer(ctx context.Context, q *db.Queries, issue db.Issue, question db.Comment, agentResumes bool) (db.Issue, bool, error) {
	current, err := q.LockIssueForQuestionStatus(ctx, db.LockIssueForQuestionStatusParams{ID: issue.ID, WorkspaceID: issue.WorkspaceID})
	if err != nil {
		return current, false, err
	}
	var card agentquestion.Payload
	_ = json.Unmarshal(question.Question, &card)
	if card.HoldsStep != "" && current.Status != cheeseDecisionStatus {
		return current, false, nil
	}
	record := func(status string) error {
		return q.SetCommentQuestionReleasedStatus(ctx, db.SetCommentQuestionReleasedStatusParams{
			Status: status, IssueID: current.ID, WorkspaceID: current.WorkspaceID,
		})
	}
	if current.Status != cheeseDecisionStatus {
		return current, false, record("")
	}
	open, err := q.CountOpenQuestionsOnIssue(ctx, db.CountOpenQuestionsOnIssueParams{IssueID: current.ID, WorkspaceID: current.WorkspaceID})
	if err != nil || open > 0 {
		return current, false, err
	}
	var p agentquestion.Payload
	_ = json.Unmarshal(question.Question, &p)
	status := statusAfterQuestion(ctx, q, current.WorkspaceID, p.PriorStatus, agentResumes)
	// RC-343: the candidate may have gone stale while the question was open.
	// A workspace can gate in_progress too, so the fallback is checked the same
	// way; when both are refused the issue stays in cheese_decision.
	gate := func(to string) error {
		return transitiongate.Check(ctx, q, current.WorkspaceID, current.ID, current.Status, to, transitiongate.DecisionRisk)
	}
	var refused *transitiongate.Rejection
	if err = gate(status); errors.As(err, &refused) {
		status = issuestatus.InProgress
		err = gate(status)
	}
	if errors.As(err, &refused) {
		return current, false, record("")
	}
	if err != nil {
		return current, false, err
	}
	updated, err := moveIssueStatus(ctx, q, current, status, pgtype.UUID{})
	if err != nil {
		return updated, false, err
	}
	return updated, true, record(updated.Status)
}

// statusAfterQuestion is the status an issue returns to when its last open
// question closes.
func statusAfterQuestion(ctx context.Context, q *db.Queries, workspaceID pgtype.UUID, prior string, agentResumes bool) string {
	notStarted := prior == issuestatus.Todo || prior == issuestatus.Backlog
	if category, err := issuestatus.CategoryWithError(ctx, q, workspaceID, prior); prior == "" || (agentResumes && notStarted) ||
		err != nil || category == issuestatus.CategoryDone || category == issuestatus.CategoryClosed ||
		!statusDefined(ctx, q, workspaceID, prior) {
		return issuestatus.InProgress
	}
	return prior
}

// reparkForReopenedQuestion runs in the transaction that deletes an answer,
// with the issue locked, after its question is open again. The issue goes back
// to cheese_decision only when the question had parked it and it still has the
// status the release set: any other was set since, and stands.
// ponytail: compares values, so moving away and back to that status reads as
// untouched; needs a status-change timestamp on issue to tell them apart.
func reparkForReopenedQuestion(ctx context.Context, q *db.Queries, question db.Comment) (parkedAgain, string, error) {
	var p agentquestion.Payload
	if json.Unmarshal(question.Question, &p) != nil || p.PriorStatus == "" || p.ReleasedStatus == "" {
		return parkedAgain{}, "", nil
	}
	current, err := q.LockIssueForQuestionStatus(ctx, db.LockIssueForQuestionStatusParams{ID: question.IssueID, WorkspaceID: question.WorkspaceID})
	if err != nil || current.Status != p.ReleasedStatus || !questionParksIssue(ctx, q, current) {
		return parkedAgain{}, "", err
	}
	again, err := checkedQuestionRepark(transitiongate.WithMovingAgent(ctx, question.AuthorID), q, current, question.Question)
	return again, current.Status, err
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

// parkedAgain is what reparkGuard did to the issue.
type parkedAgain struct {
	issue db.Issue
	moved bool
}

// reparkGuard puts the issue back in cheese_decision inside the transaction
// that withdraws a failed answer, which reopens its question. issue is what
// the answer left. The guard runs with the issue and the answer locked and
// before the delete bumps the revision, so a status or revision that differs
// means a person changed the issue since, and that change stands.
func reparkGuard(ctx context.Context, issue db.Issue, out *parkedAgain) commentDeleteGuard {
	return func(qtx *db.Queries, answer db.Comment) error {
		*out = parkedAgain{}
		current, err := qtx.LockIssueForQuestionStatus(ctx, db.LockIssueForQuestionStatusParams{ID: issue.ID, WorkspaceID: issue.WorkspaceID})
		if err != nil || current.Status != issue.Status || current.Revision != issue.Revision {
			return err
		}
		question, err := qtx.GetComment(ctx, answer.ParentID)
		if err != nil {
			return err
		}
		*out, err = checkedQuestionRepark(transitiongate.WithMovingAgent(ctx, question.AuthorID), qtx, current, question.Question)
		return err
	}
}

// A stale record must not trap an existing card closed. Reopen the card but
// leave its issue in the released status when the transition gate refuses.
func checkedQuestionRepark(ctx context.Context, q *db.Queries, current db.Issue, payload []byte) (parkedAgain, error) {
	var card agentquestion.Payload
	if err := json.Unmarshal(payload, &card); err != nil {
		return parkedAgain{}, err
	}
	if card.HoldsStep != "" {
		return parkedAgain{}, nil
	}
	err := transitiongate.Check(ctx, q, current.WorkspaceID, current.ID, current.Status, cheeseDecisionStatus, card.DecisionKind)
	var refused *transitiongate.Rejection
	if errors.As(err, &refused) {
		return parkedAgain{}, nil
	}
	if err != nil {
		return parkedAgain{}, err
	}
	moved, err := moveIssueStatus(ctx, q, current, cheeseDecisionStatus, pgtype.UUID{})
	return parkedAgain{issue: moved, moved: err == nil}, err
}
