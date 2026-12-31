package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// RepositoryCheckout reports only the two prerequisites the web app can
// verify. Neither proves that a particular agent runtime can clone the repo.
func (h *Handler) RepositoryCheckout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	project, ok := h.loadProjectForResource(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	user, ok := parseUUIDOrBadRequest(w, requestUserID(r), "user id")
	if !ok {
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "resourceId"), "resource id")
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	wsID := project.WorkspaceID
	if !canProposeWorkspaceRepo(ctx, h.Queries, wsID, user) {
		writeError(w, 403, "workspace repositories unavailable")
		return
	}
	row, err := h.Queries.GetProjectResourceInWorkspace(ctx, db.GetProjectResourceInWorkspaceParams{WorkspaceID: wsID, ID: id})
	var ref githubRepoRef
	if err != nil || row.ProjectID != project.ID || row.ResourceType != "github_repo" || json.Unmarshal(row.ResourceRef, &ref) != nil {
		writeError(w, 404, "repository not found")
		return
	}
	owner, repo, valid := parseGitHubOwnerRepo(ref.URL)
	if !valid {
		writeError(w, 400, "GitHub repository required")
		return
	}
	ws, err := h.Queries.GetWorkspace(ctx, wsID)
	if err != nil {
		writeError(w, 500, "workspace unavailable")
		return
	}
	if !managedRepoTokenAllows(parseWorkspaceRepos(ws.Repos), owner, repo) {
		// Only report the viewer’s own current proposal on an issue in this project.
		pending := false
		if generation := configApprovalGeneration(); generation != "" {
			err = h.DB.QueryRow(ctx, `SELECT EXISTS (
    SELECT 1 FROM agent_config_proposal p JOIN agent_task_queue t ON t.id=p.task_id
    JOIN issue i ON i.id=t.issue_id AND i.workspace_id=p.workspace_id
    WHERE p.workspace_id=$1 AND i.project_id=$2 AND t.originator_user_id=$3
    AND p.operation=$4 AND p.approval_generation=$5 AND p.before_hash=$6
    AND p.source_kind='comment' AND p.status='pending' AND p.expires_at>now()
    AND p.changes->0->>'url'=$7)`, wsID, project.ID, user, workspaceRepoAddOperation, generation, sha256Hex(string(ws.Repos)), ref.URL).Scan(&pending)
			if err != nil {
				writeError(w, 500, "could not check repository import")
				return
			}
		}
		if pending {
			writeJSON(w, 200, "pending")
		} else {
			writeJSON(w, 200, "workspace")
		}
		return
	}
	// Read one commit with a disposable, repository-scoped read token. Return
	// neither GitHub data nor installation details, even on errors.
	_, err = h.readRepositoryJSON(ctx, wsID, owner, repo, "repos/"+owner+"/"+repo+"/commits?per_page=1")
	switch {
	case err == nil:
		writeJSON(w, 200, "readable")
	case errors.Is(err, errGitHubRepositoryNotCovered), errors.Is(err, errGitHubAppPermissionsNotGranted), errors.Is(err, errRepositoryReadDenied):
		writeJSON(w, 200, "github")
	default:
		writeError(w, 502, "could not verify GitHub read access")
	}
}
