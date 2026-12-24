package handler

import (
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/agentquestion"
	"github.com/multica-ai/multica/server/internal/util"
)

const (
	mutedMentionNotice = "Nobody was notified by the mention of a person: in this workspace an agent reaches people only with a question card. " +
		"If you need a decision, access or an irreversible action from them, ask with `multica issue question ask`. " +
		"Otherwise do nothing more: followers already see your comment."
	warnedMentionNotice = "You mentioned a person outside a question card. Ask with `multica issue question ask` if you need something from them; " +
		"otherwise do not mention them."
)

// ungatedQuestionNotice is what an agent is told about a card with no gate.
var ungatedQuestionNotice = "This question card names no decision that is the person's to make. " +
	"Decide it yourself: a merge after a passing review and green checks, a status change, a next step, a retry, or a reversible choice " +
	"where you can mark one option recommended. Take it, record it in one line on the issue and go on. " +
	"If it really is theirs, add \"gate\" to the question file, one of: " + strings.Join(agentquestion.Gates, ", ") + "."

func (h *Handler) askGuardMode(r *http.Request, workspaceID pgtype.UUID) string {
	ws, err := h.Queries.GetWorkspace(r.Context(), workspaceID)
	if err != nil {
		return util.AskGuardOff
	}
	return util.AskGuardMode(ws.Settings)
}

// refuseUngatedQuestion writes a 422 when a blocking ask guard refuses an
// agent's question card, before anything is stored.
func (h *Handler) refuseUngatedQuestion(w http.ResponseWriter, r *http.Request, workspaceID pgtype.UUID, q *agentquestion.Payload) bool {
	if q == nil || strings.TrimSpace(q.Gate) != "" || h.askGuardMode(r, workspaceID) != util.AskGuardBlock {
		return false
	}
	writeError(w, http.StatusUnprocessableEntity, ungatedQuestionNotice)
	return true
}

// askGuardNotice tells an agent at once what the ask guard makes of the comment
// it just posted, so that it asks the right way if it needs an answer.
func (h *Handler) askGuardNotice(r *http.Request, workspaceID pgtype.UUID, authorType string, q *agentquestion.Payload, content string) string {
	if authorType != "agent" || (q == nil && !util.MentionsPerson(content)) || (q != nil && strings.TrimSpace(q.Gate) != "") {
		return ""
	}
	switch mode := h.askGuardMode(r, workspaceID); {
	case mode == util.AskGuardWarn && q != nil:
		return ungatedQuestionNotice
	case mode == util.AskGuardWarn:
		return warnedMentionNotice
	case mode == util.AskGuardBlock && q == nil:
		return mutedMentionNotice
	}
	return ""
}
