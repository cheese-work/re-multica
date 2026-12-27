package handler

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// issuePackageRunToken is a separate, default-off purpose. It never falls back
// to the managed write token or accepts caller-selected permissions.
func (h *Handler) issuePackageRunToken(w http.ResponseWriter, r *http.Request, workspaceID string, req daemonGitHubRepoTokenRequest) {
	secret := os.Getenv("GITHUB_PACKAGE_RUN_SECRET")
	if secret == "" {
		writeError(w, 503, "package-run token issuance is disabled: signing secret not configured")
		return
	}
	if req.TaskID == "" || req.RepoURL == "" || len(req.RepoURLs) != 0 {
		writeError(w, 400, "package-run requires task_id and exactly one repo_url")
		return
	}
	task, scope, ok := h.requireDaemonTaskAccessWithScope(w, r, req.TaskID)
	if !ok {
		return
	}
	if scope.WorkspaceID != workspaceID || task.Status != "running" {
		writeError(w, 403, "an active run in this workspace is required")
		return
	}
	// Resolve the same project repository override as the claim path. Unsupported
	// task kinds fail closed rather than accidentally inheriting workspace repos.
	if !task.IssueID.Valid {
		writeError(w, 403, "package-run requires an issue run")
		return
	}
	issue, err := h.Queries.GetIssue(r.Context(), task.IssueID)
	if err != nil {
		writeError(w, 500, "failed to load run repository scope")
		return
	}
	project, err := h.resolveClaimProjectContext(r.Context(), issue.ProjectID, issue.WorkspaceID)
	if err != nil {
		writeError(w, 500, "failed to load run repository scope")
		return
	}
	owner, repo, valid := parseGitHubOwnerRepo(req.RepoURL)
	allowed := false
	for _, candidate := range project.Repos {
		o, name, ok := parseGitHubOwnerRepo(candidate.URL)
		if ok && valid && o == owner && name == repo {
			allowed = true
		}
	}
	if !allowed {
		writeError(w, 403, "repository is not allowed for this run")
		return
	}
	ws, err := h.Queries.GetWorkspace(r.Context(), issue.WorkspaceID)
	if err != nil || !githubFeaturesEnabled(ws) {
		writeError(w, 403, "GitHub is not enabled")
		return
	}
	appJWT, err := signGitHubAppJWT(time.Now())
	if err != nil || appJWT == "" {
		writeError(w, 503, "GitHub App is not configured")
		return
	}
	installations, err := h.Queries.ListGitHubInstallationsByWorkspace(r.Context(), issue.WorkspaceID)
	if err != nil {
		writeError(w, 500, "failed to load GitHub installation")
		return
	}
	for _, installation := range installations {
		if !strings.EqualFold(installation.AccountLogin, owner) {
			continue
		}
		permissions := map[string]string{"metadata": "read"}
		grant, err := requestRepositoriesInstallationToken(r.Context(), appJWT, installation.InstallationID, owner, []string{repo}, permissions)
		if err != nil {
			slog.WarnContext(r.Context(), "package-run metadata mint failed", "error", err)
			writeError(w, 502, "failed to mint metadata token")
			return
		}
		revoke := func() { revokeGitHubInstallationToken(&http.Client{Timeout: 5 * time.Second}, grant.Token) }
		now := time.Now()
		if !maps.Equal(grant.Permissions, permissions) || !grant.ExpiresAt.After(now) || grant.OwnerID <= 0 || grant.OwnerType != "Organization" {
			revoke()
			writeError(w, 502, "GitHub returned an invalid metadata grant")
			return
		}
		// Recheck after the network call: cancellation/completion can race minting.
		current, err := h.Queries.GetAgentTask(r.Context(), task.ID)
		if err != nil || current.Status != "running" || current.RuntimeID != task.RuntimeID {
			revoke()
			writeError(w, 403, "run is no longer active")
			return
		}
		attestation := signPackageRun(secret, os.Getenv("GITHUB_APP_ID"), grant, now)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, map[string]any{"managed": true, "token": grant.Token, "attestation": attestation, "expires_at": grant.ExpiresAt.UTC().Format(time.RFC3339)})
		return
	}
	writeError(w, 403, "repository is not covered by this workspace installation")
}

// signPackageRun mirrors the gate's purpose-separated HMAC envelope. Both
// expiries are bounded by 60 seconds and the GitHub token's actual expiry.
func signPackageRun(secret, app string, grant repositoriesInstallationToken, now time.Time) string {
	expiry := now.Add(60 * time.Second)
	if grant.ExpiresAt.Before(expiry) {
		expiry = grant.ExpiresAt
	}
	digest := sha256.Sum256([]byte(grant.Token))
	payload, _ := json.Marshal(map[string]any{"app": app, "org_id": strconv.FormatInt(grant.OwnerID, 10), "repo": grant.Repository, "hash": hex.EncodeToString(digest[:]), "permissions": "metadata:read", "exp": expiry.UnixMilli()})
	body := base64.RawURLEncoding.EncodeToString(payload) + "." + strconv.FormatInt(expiry.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprint(mac, "package-run:"+body)
	return body + "." + hex.EncodeToString(mac.Sum(nil))
}
