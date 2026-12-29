package handler

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const githubReadGrantsKey = "github_read_grants"

var githubReadPermissions = map[string]string{"contents": "read", "metadata": "read"}

type githubReadGrant struct {
	ProjectID  pgtype.UUID `json:"project_id"`
	AgentID    pgtype.UUID `json:"agent_id"`
	Repository string      `json:"repository"`
}

type githubReadPolicy struct {
	Enabled  bool              `json:"enabled"`
	Revision int64             `json:"revision"`
	Grants   []githubReadGrant `json:"grants"`
}

func githubReadGrantPolicy(settings []byte) githubReadPolicy {
	var entries map[string]json.RawMessage
	_ = json.Unmarshal(settings, &entries)
	raw, present := entries[githubReadGrantsKey]
	if !present {
		return githubReadPolicy{}
	}
	var stored struct {
		githubReadPolicy
		Enabled *bool `json:"enabled"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil || stored.Enabled == nil ||
		stored.Revision <= 0 || !validGitHubReadGrants(stored.Grants) {
		return githubReadPolicy{Enabled: true}
	}
	stored.githubReadPolicy.Enabled = *stored.Enabled
	return stored.githubReadPolicy
}

func validGitHubReadGrants(grants []githubReadGrant) bool {
	seen := make(map[[2]pgtype.UUID]struct{}, len(grants))
	for _, grant := range grants {
		owner, repo, ok := strings.Cut(grant.Repository, "/")
		if !ok || !validGitHubName(owner) || !validGitHubName(repo) || !grant.ProjectID.Valid || !grant.AgentID.Valid {
			return false
		}
		key := [2]pgtype.UUID{grant.ProjectID, grant.AgentID}
		if _, duplicate := seen[key]; duplicate {
			return false
		}
		seen[key] = struct{}{}
	}
	return true
}

func (p githubReadPolicy) allows(req daemonGitHubRepoTokenRequest, task db.AgentTaskQueue, current pgtype.UUID, repos []string) bool {
	if !req.ReadGrant || p.Revision <= 0 || !task.IssueID.Valid || !task.IssueProjectCaptured ||
		!current.Valid || task.ClaimedProjectID != current || len(repos) != 1 ||
		(req.RepoURL != "" && len(req.RepoURLs) > 0) {
		return false
	}
	repo := strings.TrimSpace(repos[0])
	if !strings.HasPrefix(repo, "git@github.com:") {
		u, err := url.Parse(repo)
		if err != nil || !strings.EqualFold(u.Host, "github.com") ||
			u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(repo, "#") ||
			!(u.Scheme == "https" && u.User == nil || u.Scheme == "ssh" && u.User.String() == "git") {
			return false
		}
	}
	owner, name, ok := parseGitHubOwnerRepo(repo)
	if !ok {
		return false
	}
	for _, grant := range p.Grants {
		if grant.ProjectID == current && grant.AgentID == task.AgentID {
			return strings.EqualFold(grant.Repository, owner+"/"+name)
		}
	}
	return false
}

func (h *Handler) requireGitHubReadGrantManager(w http.ResponseWriter, r *http.Request) (db.Member, bool) {
	member, ok := h.requireWorkspaceMember(w, r, workspaceIDFromURL(r, "id"), "workspace not found")
	if ok && !capability.Can(member.Role, capability.GitHubReadGrantManage, capability.Resource{Visible: true}) {
		writeError(w, http.StatusForbidden, "insufficient permissions")
		return db.Member{}, false
	}
	return member, ok
}

func (h *Handler) GetWorkspaceGitHubReadGrants(w http.ResponseWriter, r *http.Request) {
	member, ok := h.requireGitHubReadGrantManager(w, r)
	if !ok {
		return
	}
	ws, err := h.Queries.GetWorkspace(r.Context(), member.WorkspaceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load GitHub read grants")
		return
	}
	writeJSON(w, http.StatusOK, githubReadGrantPolicy(ws.Settings))
}

func (h *Handler) UpdateWorkspaceGitHubReadGrants(w http.ResponseWriter, r *http.Request) {
	member, ok := h.requireGitHubReadGrantManager(w, r)
	if !ok {
		return
	}
	var req struct {
		BaseRevision *int64            `json:"base_revision"`
		Enabled      *bool             `json:"enabled"`
		Grants       []githubReadGrant `json:"grants"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || decoder.Decode(&struct{}{}) != io.EOF ||
		req.BaseRevision == nil || *req.BaseRevision < 0 || *req.BaseRevision == math.MaxInt64 ||
		req.Enabled == nil || !validGitHubReadGrants(req.Grants) {
		writeError(w, http.StatusBadRequest, "invalid GitHub read grant policy")
		return
	}
	policy := githubReadPolicy{Enabled: *req.Enabled, Revision: *req.BaseRevision + 1, Grants: req.Grants}
	raw, _ := json.Marshal(policy)
	_, err := h.Queries.UpdateWorkspaceGitHubReadGrants(r.Context(), db.UpdateWorkspaceGitHubReadGrantsParams{
		WorkspaceID: member.WorkspaceID, BaseRevision: *req.BaseRevision, Policy: raw,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusConflict, "GitHub read grants changed; reload before saving")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save GitHub read grants")
		return
	}
	h.notifyWorkspaceSettingsChanged(r.Context(), member.WorkspaceID)
	writeJSON(w, http.StatusOK, policy)
}
