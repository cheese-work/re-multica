package handler

import (
	"context"
	"encoding/json"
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
// a deployed commit contains it (RC-308). Deployment records store only each
// repository environment's latest successful commit; checkDeployments asks
// this for the pull requests enabled "deployed" waits depend on.
type deploymentAncestry interface {
	MergedInto(ctx context.Context, installationID int64, owner, repo string, number int32, deployedSHA string) (mergeSHA string, included bool, err error)
}

var deployRepoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)

// checkDeployments answers every pull request whose answer does not match its
// repository's latest deployment, in batches, each at most once per sweep. A
// failed check only moves the pull request to the back for the next sweep.
func (h *Handler) checkDeployments(ctx context.Context) error {
	if h.DeployAncestry == nil {
		return nil
	}
	sweep := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	for {
		batch, err := h.Queries.ListStaleDeploymentChecks(ctx, sweep)
		if err != nil || len(batch) == 0 {
			return err
		}
		for _, c := range batch {
			merge, included, err := h.DeployAncestry.MergedInto(ctx, c.InstallationID, c.RepoOwner, c.RepoName, c.PrNumber, c.Sha)
			verdict := db.SetPullRequestDeployVerdictParams{ID: c.ID, Environment: c.Environment, Included: included, MergeSha: merge,
				CheckedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}}
			if err != nil {
				slog.Warn("deployment: ancestry check failed", "err", err, "repo", c.RepoOwner+"/"+c.RepoName, "pr", c.PrNumber)
			} else {
				verdict.Sha = pgtype.Text{String: c.Sha, Valid: true}
			}
			if err = h.Queries.SetPullRequestDeployVerdict(ctx, verdict); err != nil {
				return err
			}
		}
	}
}

// RunDeploymentChecks sweeps deployment checks until ctx ends.
func (h *Handler) RunDeploymentChecks(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if err := h.checkDeployments(ctx); err != nil {
			slog.Warn("deployment: sweep failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (h *Handler) saveDeployment(ctx context.Context, workspaceID pgtype.UUID, owner, repo, environment, sha string, at time.Time) error {
	return h.Queries.UpsertDeploymentState(ctx, db.UpsertDeploymentStateParams{
		WorkspaceID: workspaceID, RepoOwner: owner, RepoName: repo, Environment: environment, Sha: sha,
		DeployedAt: pgtype.Timestamptz{Time: at, Valid: true},
	})
}

type RecordDeploymentRequest struct {
	Repository  string `json:"repository"`
	Environment string `json:"environment"`
	SHA         string `json:"sha"`
}

// RecordDeployment (POST /api/deployments/record) records a successful
// deployment of repository (owner/name) at sha to environment, for CD systems
// that do not create GitHub Deployments. Only a workspace owner or admin can
// attest a deployment; agent task tokens cannot.
func (h *Handler) RecordDeployment(w http.ResponseWriter, r *http.Request) {
	wsID := h.resolveWorkspaceID(r)
	if isTaskTokenRequest(r) {
		writeError(w, http.StatusForbidden, "agents cannot record deployments")
		return
	}
	member, ok := h.requireWorkspaceRole(w, r, wsID, "workspace not found", "owner", "admin")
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
	if err := h.saveDeployment(r.Context(), member.WorkspaceID, owner, repo, req.Environment, sha, time.Now()); err != nil {
		slog.Warn("deployment: record failed", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to record deployment")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"environment": req.Environment, "sha": sha})
}

type ghDeploymentStatusPayload struct {
	DeploymentStatus struct {
		State       string    `json:"state"`
		Environment string    `json:"environment"`
		CreatedAt   time.Time `json:"created_at"`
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
// workspace the installation is connected to. The signed webhook is the
// trusted writer; the sweep does the GitHub calls. A failed write returns an
// error so the delivery fails and can be redelivered.
func (h *Handler) handleDeploymentStatusEvent(ctx context.Context, body []byte) error {
	var p ghDeploymentStatusPayload
	if json.Unmarshal(body, &p) != nil || p.DeploymentStatus.State != "success" || p.Installation.ID == 0 {
		return nil
	}
	env := strings.ToLower(p.DeploymentStatus.Environment)
	owner, repo, sha := p.Repository.Owner.Login, p.Repository.Name, p.Deployment.SHA
	if !service.ValidDeployEnvironment(env) || owner == "" || repo == "" || sha == "" || p.DeploymentStatus.CreatedAt.IsZero() {
		return nil
	}
	installs, err := h.Queries.ListGitHubInstallationsByInstallationID(ctx, p.Installation.ID)
	for _, inst := range installs {
		if err == nil {
			err = h.saveDeployment(ctx, inst.WorkspaceID, owner, repo, env, sha, p.DeploymentStatus.CreatedAt)
		}
	}
	return err
}
