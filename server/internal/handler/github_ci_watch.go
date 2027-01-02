package handler

import (
	"log/slog"
	"maps"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/middleware"
)

func (h *Handler) issueCIWatchToken(w http.ResponseWriter, r *http.Request, workspaceID string, req daemonGitHubRepoTokenRequest, audit *managedRepoTokenAudit) {
	w.Header().Set("Cache-Control", "no-store")
	pat, ok := middleware.PersonalAccessTokenFromContext(r.Context())
	userID := strings.TrimSpace(os.Getenv("GITHUB_CI_WATCH_USER_ID"))
	owner := strings.ToLower(strings.TrimSpace(os.Getenv("GITHUB_CI_WATCH_OWNER")))
	wsID, err := parseStrictUUID(workspaceID)
	if userID == "" || owner == "" || !validGitHubName(owner) || err != nil ||
		!ok || middleware.DaemonAuthPathFromContext(r.Context()) != middleware.DaemonAuthPathPAT ||
		isTaskTokenRequest(r) || pat.UserID != userID || requestUserID(r) != userID ||
		(pat.WorkspaceID != "" && pat.WorkspaceID != workspaceID) {
		writeError(w, http.StatusForbidden, "CI watcher credentials are unavailable")
		return
	}
	if req.TaskID != "" || req.RepoURL != "" || req.RepoURLs != nil || req.ReadGrant {
		writeError(w, http.StatusBadRequest, "CI watcher requests accept only purpose")
		return
	}
	if _, ok := h.requireWorkspaceMember(w, r, workspaceID, "not found"); !ok {
		return
	}
	ctx := r.Context()
	workspace, err := h.Queries.GetWorkspace(ctx, wsID)
	if err != nil || !githubFeaturesEnabled(workspace) {
		writeError(w, http.StatusForbidden, "CI watcher credentials are unavailable")
		return
	}
	installations, err := h.Queries.ListGitHubInstallationsByWorkspace(ctx, wsID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "GitHub installations are unavailable")
		return
	}
	var installationID int64
	for _, installation := range installations {
		if strings.EqualFold(installation.AccountLogin, owner) {
			if installationID != 0 {
				writeError(w, http.StatusConflict, "CI watcher installation is ambiguous")
				return
			}
			installationID = installation.InstallationID
		}
	}
	jwt, err := signGitHubAppJWT(time.Now())
	if installationID == 0 || err != nil || jwt == "" {
		writeError(w, http.StatusForbidden, "CI watcher installation is unavailable")
		return
	}
	permissions := map[string]string{
		"actions": "read", "checks": "read", "pull_requests": "read", "metadata": "read",
	}
	h.githubQuotaClient().CountRepoGrant(installationID)
	grant, err := requestGitHubInstallationToken(ctx, jwt, installationID, owner, nil, permissions, true)
	if err != nil {
		audit.result = "mint_failed"
		writeError(w, http.StatusBadGateway, "failed to mint GitHub CI watcher token")
		return
	}
	now := time.Now()
	if !maps.Equal(grant.Permissions, permissions) || !grant.ExpiresAt.After(now) || grant.ExpiresAt.After(now.Add(time.Hour+2*time.Minute)) {
		audit.result = "grant_mismatch"
		if err := revokeGitHubInstallationToken(&http.Client{}, grant.Token); err != nil {
			audit.result = "revocation_failed"
			slog.ErrorContext(ctx, "GitHub CI watcher token revocation failed", "installation_id", installationID)
		}
		writeError(w, http.StatusBadGateway, "GitHub CI watcher grant did not match requested scope")
		return
	}
	audit.result, audit.permissions = "issued", permissions
	writeJSON(w, http.StatusOK, daemonGitHubRepoTokenResponse{Managed: true, ReadGrant: true, Token: grant.Token, Owner: owner, RepositorySelection: grant.RepositorySelection})
}
