package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/agentquestion"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/transitiongate"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func ownerDecisionGate(p agentquestion.Payload) bool {
	return (p.Gate == "product" || p.Gate == "unclear_request") &&
		(p.DecisionKind == "" || p.DecisionKind == transitiongate.DecisionRisk)
}

func (h *Handler) ownerDecisionPilot(ctx context.Context, workspaceID pgtype.UUID) pgtype.UUID {
	ws, err := h.Queries.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return pgtype.UUID{}
	}
	var settings struct {
		Pilot struct {
			Enabled bool   `json:"enabled"`
			OwnerID string `json:"owner_user_id"`
		} `json:"owner_decision"`
	}
	if json.Unmarshal(ws.Settings, &settings) != nil || !settings.Pilot.Enabled {
		return pgtype.UUID{}
	}
	ownerID, _ := util.ParseUUID(settings.Pilot.OwnerID)
	return ownerID
}

func ownerDecisionIdentity(p agentquestion.Payload) (scope []byte, identity string) {
	// These values consist only of JSON-compatible strings. Identity excludes
	// generated question and option IDs and presentation details.
	scope, _ = json.Marshal(p.Scope)
	fields := make([][]string, 0, len(p.Questions))
	for _, q := range p.Questions {
		row := []string{q.Title}
		for _, option := range q.Options {
			row = append(row, option.Label)
		}
		sort.Strings(row[1:])
		fields = append(fields, row)
	}
	encoded, _ := json.Marshal(fields)
	sum := sha256.Sum256(encoded)
	return scope, hex.EncodeToString(sum[:])
}

func (h *Handler) ownerDecisionForAnswer(r *http.Request, issue db.Issue, question agentquestion.Payload, actorID string, actorSource pgtype.Text, answer *agentquestion.AnswerPayload) *db.CreateOwnerDecisionParams {
	if !issue.ProjectID.Valid || !ownerDecisionGate(question) || actorSource.String != commentSourceSession || len(answer.Answers) == 0 {
		return nil
	}
	owner := h.ownerDecisionPilot(r.Context(), issue.WorkspaceID)
	if !owner.Valid || uuidToString(owner) != actorID {
		return nil
	}
	scope, identity := ownerDecisionIdentity(question)
	expires := time.Now().UTC().AddDate(0, 0, 30)
	answer.DecisionExpiresAt = &expires
	return &db.CreateOwnerDecisionParams{
		WorkspaceID: issue.WorkspaceID, IssueID: issue.ID, ProjectID: issue.ProjectID, OwnerID: owner,
		Gate: question.Gate, Scope: scope, QuestionIdentity: identity,
		ExpiresAt: pgtype.Timestamptz{Time: expires, Valid: true},
	}
}

func (h *Handler) ownerDecisionCandidates(r *http.Request, issue db.Issue, rawQuestion []byte) []db.ListOwnerDecisionCandidatesRow {
	var question agentquestion.Payload
	if !issue.ProjectID.Valid || len(rawQuestion) == 0 ||
		json.Unmarshal(rawQuestion, &question) != nil || !ownerDecisionGate(question) {
		return nil
	}
	owner := h.ownerDecisionPilot(r.Context(), issue.WorkspaceID)
	if !owner.Valid {
		return nil
	}
	workspaceID := uuidToString(issue.WorkspaceID)
	hidden, err := h.hiddenProjects(r, workspaceID)
	if err != nil || !hidden.CanSeeProject(issue.ProjectID) {
		return nil
	}
	scope, identity := ownerDecisionIdentity(question)
	rows, err := h.Queries.ListOwnerDecisionCandidates(r.Context(), db.ListOwnerDecisionCandidatesParams{
		WorkspaceID: issue.WorkspaceID, ProjectID: issue.ProjectID, OwnerID: owner,
		Gate: question.Gate, Scope: scope, QuestionIdentity: identity,
	})
	if err != nil {
		slog.Warn("owner decision candidate lookup failed", append(logger.RequestAttrs(r), "error", err)...)
		return nil
	}
	return rows
}

// Refuse only a replay of the complete card. The pilot's candidate list can
// include other unscoped decisions, so candidates alone cannot block a card.
func (h *Handler) refuseOwnerQuestionReplay(w http.ResponseWriter, r *http.Request, issue db.Issue, question *agentquestion.Payload, raw []byte) bool {
	if question == nil || !ownerDecisionGate(*question) || question.UIComparison != nil {
		return false
	}
	answer, err := h.Queries.FindOwnerQuestionReplay(r.Context(), db.FindOwnerQuestionReplayParams{
		WorkspaceID: issue.WorkspaceID, IssueID: issue.ID, QuestionPayload: raw,
	})
	var author db.Member
	if err == nil {
		author, err = h.Queries.GetMemberByUserAndWorkspace(r.Context(), db.GetMemberByUserAndWorkspaceParams{
			WorkspaceID: issue.WorkspaceID, UserID: answer.AuthorID,
		})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		slog.Warn("owner question replay lookup failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusServiceUnavailable, "Unable to check for a prior owner decision. Retry the question.")
		return true
	}
	if !capability.Can(author.Role, capability.OwnerQuestionReplay, capability.Resource{Visible: true}) {
		return false
	}
	writeError(w, http.StatusUnprocessableEntity, "The workspace owner asked you to stop repeating this card. See the recorded answer on this issue at #comment-"+uuidToString(answer.ID))
	return true
}

func logOwnerDecisionCandidates(questionID pgtype.UUID, rows []db.ListOwnerDecisionCandidatesRow) {
	if rows == nil {
		return
	}
	ids := make([]string, 0, len(rows))
	var count int64
	for _, row := range rows {
		ids = append(ids, uuidToString(row.AnswerID))
		count = row.CandidateCount
	}
	slog.Info("owner decision candidates", "question_id", uuidToString(questionID),
		"candidate_count", count, "candidate_answer_ids", ids)
}
