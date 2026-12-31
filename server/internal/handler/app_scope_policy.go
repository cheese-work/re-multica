package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/ciguard"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const appScopeSourceEnv = "MULTICA_APP_SCOPE_SOURCE"

var appScopeSource = regexp.MustCompile(`^repos/([a-zA-Z0-9_.-]+)/([a-zA-Z0-9_.-]+)/contents/([a-zA-Z0-9_./-]+)[?]ref=[a-zA-Z0-9_./-]+$`)

// GetDaemonAppScopePolicy reads the single server-configured policy through
// the workspace's GitHub App installation. Its source is workspace-approved
// and intentionally independent of the repository grants given to the run.
func (h *Handler) GetDaemonAppScopePolicy(w http.ResponseWriter, r *http.Request) {
	workspaceID := chi.URLParam(r, "workspaceId")
	taskID := r.URL.Query().Get("task_id")
	task, allowed := h.managedRepoTokenTask(r, workspaceID, taskID)
	if !allowed {
		writeError(w, http.StatusForbidden, "app scope policy requires an authorized running task")
		return
	}
	ctx := r.Context()
	ws, err := h.Queries.GetWorkspace(ctx, parseUUID(workspaceID))
	if err != nil || !githubFeaturesEnabled(ws) {
		writeError(w, http.StatusForbidden, "app scope policy unavailable")
		return
	}
	if _, allowed := h.managedRepoTokenScope(ctx, ws, task); !allowed {
		writeError(w, http.StatusForbidden, "app scope policy requires current run access")
		return
	}

	raw, status, reason := h.workspaceAppScopePolicy(ctx, ws)
	if status != 0 {
		writeError(w, status, reason)
		return
	}
	if current, allowed := h.managedRepoTokenTask(r, workspaceID, taskID); !allowed || current.RuntimeID != task.RuntimeID {
		writeError(w, http.StatusForbidden, "run access changed while reading the app scope policy")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, json.RawMessage(raw))
}

// workspaceAppScopePolicy keeps policy reads scoped to the configured source
// and a repository approved by the workspace that is making the decision.
func (h *Handler) workspaceAppScopePolicy(ctx context.Context, ws db.Workspace) ([]byte, int, string) {
	source := strings.TrimSpace(os.Getenv(appScopeSourceEnv))
	parts := appScopeSource.FindStringSubmatch(source)
	if parts == nil || !validGitHubName(parts[1]) || !validGitHubName(parts[2]) ||
		path.Clean("/"+parts[3]) != "/"+parts[3] {
		return nil, http.StatusServiceUnavailable, "app scope policy source unavailable"
	}
	owner, repo := strings.ToLower(parts[1]), strings.ToLower(parts[2])
	if !managedRepoTokenAllows(parseWorkspaceRepos(ws.Repos), owner, repo) {
		return nil, http.StatusForbidden, "app scope policy source is outside the workspace repository list"
	}
	raw, err := h.readRepositoryJSON(ctx, ws.ID, owner, repo, source)
	if err != nil {
		return nil, http.StatusBadGateway, "app scope policy unreadable"
	}
	return raw, 0, ""
}

func (h *Handler) readRepositoryJSON(ctx context.Context, workspaceID pgtype.UUID, owner, repo, source string) ([]byte, error) {
	jwt, err := signGitHubAppJWT(time.Now())
	if err != nil || jwt == "" {
		return nil, errors.New("GitHub App unavailable")
	}
	installations, err := h.Queries.ListGitHubInstallationsByWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	for _, installation := range installations {
		if !strings.EqualFold(installation.AccountLogin, owner) {
			continue
		}
		token, err := requestRepositoriesInstallationToken(ctx, jwt, installation.InstallationID, owner, []string{repo}, map[string]string{
			"contents": "read",
			"metadata": "read",
		})
		if errors.Is(err, errGitHubRepositoryNotCovered) {
			continue
		}
		if err != nil {
			return nil, err
		}
		defer func() {
			_ = revokeGitHubInstallationToken(&http.Client{Timeout: time.Second}, token.Token)
		}()
		if len(token.Permissions) != 2 || token.Permissions["contents"] != "read" || token.Permissions["metadata"] != "read" {
			return nil, errors.New("unexpected repository token permissions")
		}
		return fetchRepositoryJSON(ctx, source, token.Token)
	}
	return nil, errGitHubRepositoryNotCovered
}

var errRepositoryReadDenied = errors.New("GitHub refused the repository read")

func fetchRepositoryJSON(ctx context.Context, source, token string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(githubAPIBase, "/")+"/"+source, nil)
	if err != nil {
		return nil, err
	}
	setGitHubAPIHeaders(req, token)
	req.Header.Set("Accept", "application/vnd.github.raw+json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusForbidden && res.Header.Get("X-RateLimit-Remaining") != "0" {
		return nil, errRepositoryReadDenied
	}
	if res.StatusCode != http.StatusOK {
		return nil, errors.New("GitHub repository read failed")
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, ciguard.AppScopePolicyLimit+1))
	if err != nil || len(raw) > ciguard.AppScopePolicyLimit || !json.Valid(raw) {
		return nil, errors.New("invalid repository response")
	}
	return raw, nil
}
