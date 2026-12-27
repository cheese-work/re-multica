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

// Legacy blocking mode still requires a gate; the new recommendation audit never blocks.
var ungatedQuestionNotice = "This card names no human decision. For a reversible choice, take the recommended option, note it on the issue, go on. Otherwise name the gate: " + strings.Join(agentquestion.Gates, ", ") + "."

func (h *Handler) askGuardMode(r *http.Request, workspaceID pgtype.UUID) string {
	ws, err := h.Queries.GetWorkspace(r.Context(), workspaceID)
	if err != nil {
		return util.AskGuardOff
	}
	return util.AskGuardMode(ws.Settings)
}

func (h *Handler) refuseUngatedQuestion(w http.ResponseWriter, r *http.Request, workspaceID pgtype.UUID, q *agentquestion.Payload) bool {
	if q == nil || strings.TrimSpace(q.Gate) != "" || h.askGuardMode(r, workspaceID) != util.AskGuardBlock {
		return false
	}
	writeError(w, http.StatusUnprocessableEntity, ungatedQuestionNotice)
	return true
}

// Report legacy guard notices; the new audit is in the normalized stored payload.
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
