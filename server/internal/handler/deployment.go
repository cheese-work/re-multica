package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// deploymentAncestry reports a merged pull request's merge commit and whether
// a deployed commit contains it. The "deployed" wakeup condition reads the
// marks recordDeployment writes from it, so a verifier wakes only once its
// change is live (RC-308).
type deploymentAncestry interface {
	MergedInto(ctx context.Context, installationID int64, owner, repo string, number int32, deployedSHA string) (mergeSHA string, included bool, err error)
}

// runDeploymentRecord runs webhook-triggered recording off the request, so
// GitHub's delivery does not wait on GitHub API calls. Tests run it inline.
var runDeploymentRecord = func(fn func()) { go fn() }

var errDeployAncestryUnavailable = errors.New("deployment ancestry needs the GitHub App client")

var deployRepoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)

// recordDeployment marks the workspace's merged pull requests in owner/repo
// that the deployed commit contains and returns their numbers.
func (h *Handler) recordDeployment(ctx context.Context, workspaceID pgtype.UUID, owner, repo, environment, sha string) ([]int32, error) {
	if h.DeployAncestry == nil {
		return nil, errDeployAncestryUnavailable
	}
	prs, err := h.Queries.ListUndeployedMergedPullRequests(ctx, db.ListUndeployedMergedPullRequestsParams{
		WorkspaceID: workspaceID, RepoOwner: owner, RepoName: repo, Environment: environment,
	})
	if err != nil {
		return nil, err
	}
	recorded := []int32{}
	for _, pr := range prs {
		mergeSHA, included, err := h.DeployAncestry.MergedInto(ctx, pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber, sha)
		if err != nil {
			slog.Warn("deployment: ancestry check failed", "err", err, "repo", owner+"/"+repo, "pr", pr.PrNumber)
			continue
		}
		if !included {
			continue
		}
		n, err := h.Queries.MarkPullRequestDeployed(ctx, db.MarkPullRequestDeployedParams{
			ID: pr.ID, Environment: environment, DeployedSha: sha, MergeSha: mergeSHA,
		})
		if err != nil {
			return recorded, err
		}
		if n > 0 {
			recorded = append(recorded, pr.PrNumber)
		}
	}
	return recorded, nil
}

type RecordDeploymentRequest struct {
	Repository  string `json:"repository"`
	Environment string `json:"environment"`
	SHA         string `json:"sha"`
}

type RecordDeploymentResponse struct {
	Recorded []int32 `json:"recorded"`
}

// RecordDeployment (POST /api/deployments/record) records a successful
// deployment of repository (owner/name) at sha to environment for CD systems
// that do not create GitHub Deployments.
func (h *Handler) RecordDeployment(w http.ResponseWriter, r *http.Request) {
	wsUUID, ok := parseUUIDOrBadRequest(w, h.resolveWorkspaceID(r), "workspace_id")
	if !ok {
		return
	}
	var req RecordDeploymentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Environment == "" {
		req.Environment = "live"
	}
	sha := strings.TrimSpace(req.SHA)
	if !deployRepoRe.MatchString(req.Repository) || sha == "" || len(sha) > 64 || !service.ValidDeployEnvironment(req.Environment) {
		writeError(w, http.StatusBadRequest, "repository (owner/name), sha and a lowercase environment are required")
		return
	}
	owner, repo, _ := strings.Cut(req.Repository, "/")
	recorded, err := h.recordDeployment(r.Context(), wsUUID, owner, repo, req.Environment, sha)
	if errors.Is(err, errDeployAncestryUnavailable) {
		writeError(w, http.StatusServiceUnavailable, "deployment recording needs the GitHub App to be configured on this server")
		return
	}
	if err != nil {
		slog.Warn("deployment: record failed", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to record deployment")
		return
	}
	writeJSON(w, http.StatusOK, RecordDeploymentResponse{Recorded: recorded})
}

type ghDeploymentStatusPayload struct {
	DeploymentStatus struct {
		State       string `json:"state"`
		Environment string `json:"environment"`
	} `json:"deployment_status"`
	Deployment struct {
		SHA string `json:"sha"`
	} `json:"deployment"`
	Repository struct {
		Name  string `json:"name"`
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
}

// handleDeploymentStatusEvent records a successful GitHub deployment in every
// workspace the installation is connected to.
func (h *Handler) handleDeploymentStatusEvent(ctx context.Context, body []byte) {
	var p ghDeploymentStatusPayload
	if json.Unmarshal(body, &p) != nil || p.DeploymentStatus.State != "success" || p.Installation.ID == 0 {
		return
	}
	env := strings.ToLower(p.DeploymentStatus.Environment)
	owner, repo, sha := p.Repository.Owner.Login, p.Repository.Name, p.Deployment.SHA
	if !service.ValidDeployEnvironment(env) || owner == "" || repo == "" || sha == "" {
		return
	}
	installs, err := h.Queries.ListGitHubInstallationsByInstallationID(ctx, p.Installation.ID)
	if err != nil || len(installs) == 0 {
		return
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	runDeploymentRecord(func() {
		defer cancel()
		for _, inst := range installs {
			if _, err := h.recordDeployment(bg, inst.WorkspaceID, owner, repo, env, sha); err != nil {
				slog.Warn("deployment webhook: record failed", "err", err, "repo", owner+"/"+repo)
			}
		}
	})
}
