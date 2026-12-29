package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const connectorProjectNotFound = "connector project not found"

func (h *Handler) ConnectorProject(w http.ResponseWriter, r *http.Request) {
	if !h.appsReady(w, r) {
		return
	}
	if !middleware.IsLoginSession(r.Context()) {
		writeError(w, http.StatusForbidden, "a signed-in session is required")
		return
	}
	member, workspace, canManage, ok := h.appsMember(w, r)
	if !ok {
		return
	}
	if !canManage {
		writeError(w, http.StatusForbidden, "connector management is required")
		return
	}
	workspaceID := uuidToString(workspace)
	if !h.requireHumanProjectAccessActor(w, r, workspaceID) {
		return
	}
	app, found := h.ConnectedApps.RemoteApp(chi.URLParam(r, "slug"))
	if !found || !app.CanLinkProject() || !app.ServesWorkspace(workspaceID) {
		writeError(w, http.StatusNotFound, connectorProjectNotFound)
		return
	}
	ctx := r.Context()
	params := db.ListConnectorLinksParams{WorkspaceID: workspace, Slug: app.Slug}
	if r.Method == http.MethodGet {
		links, err := h.Queries.ListConnectorLinks(ctx, params)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not read connector link")
			return
		}
		if len(links) > 1 {
			writeError(w, http.StatusConflict, "connector has multiple project links")
			return
		}
		var projectID pgtype.UUID
		if len(links) == 1 {
			projectID = links[0].ProjectID
			if !h.canManageConnectorProject(w, r, member, workspace, projectID) {
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]*string{"project_id": uuidToPtr(projectID)})
		return
	}

	projectID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "projectId"), "project_id")
	if !ok || !h.canManageConnectorProject(w, r, member, workspace, projectID) {
		return
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not update connector link")
		return
	}
	defer tx.Rollback(ctx)
	// Serialize link changes across all candidate projects for this connector.
	_, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))",
		"connector-project:"+workspaceID+":"+app.Slug)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not update connector link")
		return
	}
	q := h.Queries.WithTx(tx)
	links, err := q.ListConnectorLinks(ctx, params)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not update connector link")
		return
	}
	matches := len(links) == 1 && links[0].ProjectID == projectID
	if len(links) > 0 && !matches {
		writeError(w, http.StatusConflict, "connector link does not match this project")
		return
	}
	switch {
	case r.Method == http.MethodDelete && matches:
		err = q.DeleteProjectResource(ctx, links[0].ID)
	case r.Method == http.MethodPut && !matches:
		ref, _ := json.Marshal(map[string]string{"slug": app.Slug})
		_, err = q.CreateProjectResource(ctx, db.CreateProjectResourceParams{
			ProjectID: projectID, WorkspaceID: workspace, ResourceType: "connector",
			ResourceRef: ref, CreatedBy: member.UserID,
		})
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not update connector link")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) canManageConnectorProject(w http.ResponseWriter, r *http.Request, member db.Member, workspace, projectID pgtype.UUID) bool {
	project, err := h.Queries.GetProjectInWorkspace(r.Context(), db.GetProjectInWorkspaceParams{ID: projectID, WorkspaceID: workspace})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusNotFound, connectorProjectNotFound)
		return false
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not read project")
		return false
	}
	if !h.requireProjectVisible(w, r, uuidToString(workspace), projectID, http.StatusNotFound, connectorProjectNotFound) ||
		!h.requireProjectAccessManager(w, r, member, project, "project management is required") {
		return false
	}
	if r.Method == http.MethodPut && project.ArchivedAt.Valid {
		writeError(w, http.StatusConflict, "project is archived")
		return false
	}
	return true
}
