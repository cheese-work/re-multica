package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/plugincontract"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

const (
	pluginRepositoryTokenAction = "plugin_repository_token_issued"
	// GitHub accepts at most this many repositories in one token request.
	maxPluginTokenRepositories = 500
)

// pluginRepositoryTokenPermissions is everything a plugin's GitHub token may
// carry. It is deliberately separate from repositoryTokenPermissions, which
// writes, and it never goes through mintWithGrantedPermissions, which adds to it.
var pluginRepositoryTokenPermissions = map[string]string{
	"contents":      "read",
	"pull_requests": "read",
	"metadata":      "read",
}

var githubNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// IssuePluginRepositoryToken — POST /v1/github/repository-token
//
// Only a plugin's own install token is accepted: a session or a callback token
// acts for a person or one invocation, and neither should walk away with a
// GitHub credential.
func (h *Handler) IssuePluginRepositoryToken(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(middleware.BearerToken(r), "mpi_") {
		publicapiv1.WriteProblem(w, r, http.StatusForbidden, "install_token_required", "this endpoint accepts only a Plugin installation token")
		return
	}
	caller, _, ok := h.pluginCaller(w, r, plugincontract.ScopeRepositoriesRead)
	if !ok {
		return
	}
	owner, repos, ok := decodePluginRepositoryTokenRequest(w, r)
	if !ok {
		return
	}

	refuse := func() {
		publicapiv1.WriteProblem(w, r, http.StatusForbidden, "repositories_not_accessible",
			"the GitHub App linked to this workspace cannot read all of the requested repositories for this owner")
	}
	upstreamFailed := func(err error) {
		slog.WarnContext(r.Context(), "plugin repository token failed",
			"plugin_installation_id", uuidToString(caller.Installation.ID), "error", err)
		publicapiv1.WriteProblem(w, r, http.StatusBadGateway, "upstream_unavailable", "failed to issue a GitHub repository token")
	}

	workspace, err := h.Queries.GetWorkspace(r.Context(), caller.WorkspaceID)
	if err != nil {
		upstreamFailed(fmt.Errorf("load workspace: %w", err))
		return
	}
	appJWT, err := signGitHubAppJWT(time.Now())
	if err != nil {
		upstreamFailed(fmt.Errorf("sign GitHub App JWT: %w", err))
		return
	}
	if appJWT == "" || !githubFeaturesEnabled(workspace) {
		refuse()
		return
	}
	installations, err := h.Queries.ListGitHubInstallationsByWorkspace(r.Context(), caller.WorkspaceID)
	if err != nil {
		upstreamFailed(fmt.Errorf("list workspace GitHub installations: %w", err))
		return
	}

	for _, installation := range installations {
		if !strings.EqualFold(installation.AccountLogin, owner) {
			continue
		}
		grant, err := requestRepositoriesInstallationToken(r.Context(), appJWT, installation.InstallationID, owner, repos, pluginRepositoryTokenPermissions)
		if errors.Is(err, errGitHubRepositoryNotCovered) || errors.Is(err, errGitHubAppPermissionsNotGranted) {
			continue
		}
		if err != nil {
			upstreamFailed(err)
			return
		}
		revoke := func() {
			revokeGitHubInstallationToken(&http.Client{Timeout: 5 * time.Second}, grant.Token)
		}
		if !maps.Equal(grant.Permissions, pluginRepositoryTokenPermissions) || grant.ExpiresAt.IsZero() {
			revoke()
			upstreamFailed(fmt.Errorf("github returned permissions %v, expires_at %v", grant.Permissions, grant.ExpiresAt))
			return
		}
		// Fail closed: a token nobody can account for is not handed out.
		details, _ := json.Marshal(map[string]any{
			"plugin_installation_id": uuidToString(caller.Installation.ID),
			"github_installation_id": installation.InstallationID,
			"owner":                  owner,
			"repository_count":       len(repos),
		})
		if _, err := h.Queries.CreateActivity(r.Context(), db.CreateActivityParams{
			ID:          dbid.NewV7(),
			WorkspaceID: caller.WorkspaceID,
			IssueID:     pgtype.UUID{},
			ActorType:   pgtype.Text{String: "system", Valid: true},
			ActorID:     caller.Installation.ID,
			Action:      pluginRepositoryTokenAction,
			Details:     details,
		}); err != nil {
			revoke()
			upstreamFailed(fmt.Errorf("write audit: %w", err))
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, publicapiv1.RepositoryTokenResponse{
			Token:     grant.Token,
			ExpiresAt: grant.ExpiresAt.UTC().Format(time.RFC3339),
		})
		return
	}
	refuse()
}

// decodePluginRepositoryTokenRequest returns the lowercase owner and the
// deduplicated, sorted repository names. An empty list is refused because
// GitHub reads it as "every repository".
func decodePluginRepositoryTokenRequest(w http.ResponseWriter, r *http.Request) (string, []string, bool) {
	invalid := func(message string) (string, []string, bool) {
		publicapiv1.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", message)
		return "", nil, false
	}
	var request publicapiv1.RepositoryTokenRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return invalid("the body must be one JSON object with owner and repositories")
	}
	if !validGitHubName(request.Owner) {
		return invalid("owner must be a GitHub account name")
	}
	repos := make([]string, 0, len(request.Repositories))
	for _, name := range request.Repositories {
		if !validGitHubName(name) {
			return invalid("repositories must be repository names without the owner")
		}
		repos = append(repos, strings.ToLower(name))
	}
	slices.Sort(repos)
	repos = slices.Compact(repos)
	if len(repos) == 0 {
		return invalid("repositories must name at least one repository")
	}
	if len(repos) > maxPluginTokenRepositories {
		publicapiv1.WriteProblem(w, r, http.StatusBadRequest, "too_many_repositories",
			fmt.Sprintf("one token covers at most %d repositories; split the list", maxPluginTokenRepositories))
		return "", nil, false
	}
	return strings.ToLower(request.Owner), repos, true
}

func validGitHubName(name string) bool {
	return githubNamePattern.MatchString(name) && name != "." && name != ".."
}
