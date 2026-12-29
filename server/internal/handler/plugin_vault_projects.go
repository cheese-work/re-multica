package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/plugincontract"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

func (h *Handler) ListPluginVaultProjects(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !strings.HasPrefix(middleware.BearerToken(r), "mpi_") {
		publicapiv1.WriteProblem(w, r, http.StatusForbidden, "install_token_required", "this endpoint accepts only a Plugin installation token")
		return
	}
	caller, _, ok := h.pluginCaller(w, r, plugincontract.ScopeMembersRead)
	if !ok {
		return
	}
	userID, err := util.ParseUUID(chi.URLParam(r, "user_id"))
	if err != nil {
		publicapiv1.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "user_id must be a valid UUID")
		return
	}
	row, err := h.Queries.GetVaultProjectMembership(r.Context(), db.GetVaultProjectMembershipParams{WorkspaceID: caller.WorkspaceID, UserID: userID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		publicapiv1.WriteProblem(w, r, http.StatusInternalServerError, "internal_error", "failed to resolve vault membership")
		return
	}
	if errors.Is(err, pgx.ErrNoRows) ||
		!capability.Can(row.Member.Role, capability.VaultConnect, capability.Resource{Visible: true}) ||
		auth.IsTemporarilyDisabledUser(uuidToString(userID), row.Email) ||
		!auth.IsEmailAccessAllowed(row.Email) {
		publicapiv1.WriteProblem(w, r, http.StatusNotFound, "not_found", "member not found")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		ProjectIDs []pgtype.UUID `json:"project_ids"`
	}{ProjectIDs: row.ProjectIds})
}
