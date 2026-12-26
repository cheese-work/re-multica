package handler

import (
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/logger"
)

var roleVariantName = regexp.MustCompile(`^(.*\S)\s+\((.*)\)$`)

// copySuffixes are the default names of `agent copy` and of web Duplicate
// (create_dialog.duplicate_copy_suffix), which must keep working.
var copySuffixes = []string{"copy", "コピー", "cópia", "copia", "copie", "사본", "копия"}

// rejectRoleVariant writes a 409 and returns true when name is
// "<base> (<suffix>)" and an active agent other than selfID is named <base>.
// One agent per role (RC-599): another model belongs in that agent's runtime
// order or a run preset. allow is the human-ordered exception.
func (h *Handler) rejectRoleVariant(w http.ResponseWriter, r *http.Request, workspaceID pgtype.UUID, name string, selfID pgtype.UUID, allow bool) bool {
	match := roleVariantName.FindStringSubmatch(strings.TrimSpace(name))
	if allow || match == nil {
		return false
	}
	for _, suffix := range copySuffixes {
		if strings.EqualFold(match[2], suffix) {
			return false
		}
	}
	agents, err := h.Queries.ListAgents(r.Context(), workspaceID)
	if err != nil {
		slog.Warn("role variant check failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to check agent names")
		return true
	}
	for _, agent := range agents {
		if agent.ID != selfID && strings.EqualFold(strings.TrimSpace(agent.Name), match[1]) {
			writeError(w, http.StatusConflict, fmt.Sprintf(
				"%q looks like a second agent for the role of the active agent %q. Keep one agent per role: add the other model to that agent's runtime order or use a run preset. If a person ordered a separate agent, retry with --allow-role-variant (API field allow_role_variant).",
				name, agent.Name))
			return true
		}
	}
	return false
}
