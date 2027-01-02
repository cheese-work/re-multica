package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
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

var (
	ownerQuestionSHA = regexp.MustCompile(`(?i)\b(?:[0-9a-f]{40}|[0-9a-f]{64})\b`)
	ownerQuestionPR  = regexp.MustCompile(`(?i)\b(?:https?://github\.com/[\w.-]+/[\w.-]+/pull/|[\w.-]+/[\w.-]+#|PR[ \t]+\\?#)[1-9][0-9]*\b`)
)

func ownerQuestionReferences(question agentquestion.Payload) []string {
	text := question.Text
	for _, q := range question.Questions {
		text += "\n" + q.Title
	}
	refs := ownerQuestionSHA.FindAllString(text, -1)
	for _, pr := range ownerQuestionPR.FindAllString(text, -1) {
		pr = strings.ToLower(pr)
		if repo, number, ok := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(pr, "https://"), "http://"), "/pull/"); ok {
			pr = strings.TrimPrefix(repo, "github.com/") + "#" + number
		} else if !strings.Contains(pr, "/") {
			_, number, _ := strings.Cut(pr, "#")
			pr = "pr#" + number
		}
		refs = append(refs, pr)
	}
	for i := range refs {
		refs[i] = strings.ToLower(refs[i])
	}
	slices.Sort(refs)
	return slices.Compact(refs)
}

// Match revision-specific cards by their decision fields and references. Without
// a reference, require the original payload to avoid conflating unrelated asks.
func (h *Handler) refuseOwnerQuestionReplay(w http.ResponseWriter, r *http.Request, issue db.Issue, question *agentquestion.Payload, raw []byte) bool {
	if question == nil || !ownerDecisionGate(*question) || question.UIComparison != nil {
		return false
	}
	refs := ownerQuestionReferences(*question)
	_, identity := ownerDecisionIdentity(*question)
	candidates, err := h.Queries.ListOwnerQuestionReplayCandidates(r.Context(), db.ListOwnerQuestionReplayCandidatesParams{
		WorkspaceID: issue.WorkspaceID, IssueID: issue.ID, QuestionPayload: raw, MatchReferences: len(refs) != 0,
	})
	if err == nil {
		for _, candidate := range candidates {
			if len(refs) != 0 {
				var original agentquestion.Payload
				if json.Unmarshal(candidate.Question, &original) != nil {
					continue
				}
				_, originalIdentity := ownerDecisionIdentity(original)
				if originalIdentity != identity || !slices.Equal(refs, ownerQuestionReferences(original)) {
					continue
				}
			}
			if !candidate.CanBlock {
				return false
			}
			var author db.Member
			author, err = h.Queries.GetMemberByUserAndWorkspace(r.Context(), db.GetMemberByUserAndWorkspaceParams{
				WorkspaceID: issue.WorkspaceID, UserID: candidate.AuthorID,
			})
			if err != nil {
				break
			}
			if !capability.Can(author.Role, capability.OwnerQuestionReplay, capability.Resource{Visible: true}) {
				return false
			}
			writeError(w, http.StatusUnprocessableEntity, "The workspace owner asked you to stop repeating this card. See the recorded answer on this issue at #comment-"+uuidToString(candidate.AnswerID))
			return true
		}
	}
	if err == nil || errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	slog.Warn("owner question replay lookup failed", append(logger.RequestAttrs(r), "error", err)...)
	writeError(w, http.StatusServiceUnavailable, "Unable to check for a prior owner decision. Retry the question.")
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
