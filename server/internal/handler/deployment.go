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
	"github.com/multica-ai/multica/server/internal/transitiongate"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// deploymentAncestry reports a merged pull request's merge commit and whether
// a deployed commit contains it, and what its files need before the work is
// done (RC-308).
type deploymentAncestry interface {
	DeliveryClass(ctx context.Context, installationID int64, owner, repo string, number int32) (string, error)
	MergedInto(ctx context.Context, installationID int64, owner, repo string, number int32, deployedSHA string) (mergeSHA string, included bool, err error)
}

// checkDeployments answers every pull request whose answer does not match its
// repository's latest deployment, in batches, each at most once per sweep. A
// failed check only moves the pull request to the back for the next sweep. The
// merges held for a deployment are then released.
func (h *Handler) checkDeployments(ctx context.Context) error {
	if h.DeployAncestry == nil {
		return nil
	}
	// First, so a newly classified merge is checked in the same sweep. A failure
	// here must not hold back the checks and releases below.
	if err := h.classifyMergedPullRequests(ctx); err != nil {
		slog.Warn("delivery: unclassified merges not listed", "err", err)
	}
	sweep := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	for {
		batch, err := h.listDeploymentChecks(ctx, sweep)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return h.releaseDeliveries(ctx)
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

// listDeploymentChecks is the next batch of stale answers: those a wait or a
// held merge needs, then those the transition evidence gate reads (RC-342).
func (h *Handler) listDeploymentChecks(ctx context.Context, sweep pgtype.Timestamptz) ([]db.ListStaleDeploymentChecksRow, error) {
	batch, err := h.Queries.ListStaleDeploymentChecks(ctx, sweep)
	if err != nil || len(batch) > 0 {
		return batch, err
	}
	gated, err := h.Queries.ListStaleAcceptanceDeploymentChecks(ctx, sweep)
	for _, row := range gated {
		batch = append(batch, db.ListStaleDeploymentChecksRow(row))
	}
	return batch, err
}

// recordDeliveryClass stores what a just-merged pull request still needs before
// acceptance (RC-342), whatever delivery_gate and PR auto-completion say. It
// calls GitHub only with the transition evidence gate on; on failure the class
// stays unknown, which the gate refuses.
func (h *Handler) recordDeliveryClass(ctx context.Context, pr db.GithubPullRequest) {
	if h.DeployAncestry == nil || pr.InstallationID == 0 {
		return
	}
	ws, err := h.Queries.GetWorkspace(ctx, pr.WorkspaceID)
	if err != nil || !transitiongate.ParseSettings(ws.Settings).Enabled {
		return
	}
	// The merge is acted on once, so GitHub hanging up on the webhook must not
	// cancel its first classification.
	h.classifyDelivery(context.WithoutCancel(ctx), pr)
}

// classifyMergedPullRequests retries the merges that have no class: made with the
// gate off, or whose classification failed. One batch per sweep, each pull
// request at most hourly.
func (h *Handler) classifyMergedPullRequests(ctx context.Context) error {
	due, err := h.Queries.ClaimUnclassifiedPullRequests(ctx)
	for _, pr := range due {
		h.classifyDelivery(ctx, pr)
	}
	return err
}

// classifyDelivery asks GitHub for a merged pull request's class and stores the
// answer; a failure stores only the attempt.
func (h *Handler) classifyDelivery(ctx context.Context, pr db.GithubPullRequest) {
	classifyCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	class, err := h.DeployAncestry.DeliveryClass(classifyCtx, pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber)
	if err != nil {
		slog.Warn("delivery: merged pull request not classified", "err", err, "pr_id", uuidToString(pr.ID))
	}
	if err := h.Queries.SetPullRequestDeliveryClass(ctx, db.SetPullRequestDeliveryClassParams{
		ID: pr.ID, DeliveryClass: pgtype.Text{String: class, Valid: err == nil},
	}); err != nil {
		slog.Warn("delivery: classification not stored", "err", err, "pr_id", uuidToString(pr.ID))
	}
}

// RunDeploymentChecks sweeps deployment checks until ctx ends.
func (h *Handler) RunDeploymentChecks(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if err := h.recordServerDeployment(ctx); err != nil {
			slog.Warn("deployment: server observation failed", "err", err)
		}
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

// serverDeploymentGrace exceeds the CD verify job's 15-minute timeout. A
// process replaced during this window must not release deployment waits.
const serverDeploymentGrace = 20 * time.Minute

// recordServerDeployment trusts only the linked build commit, never request input.
// The process start time is fixed: retries cannot supersede a later deployment.
func (h *Handler) recordServerDeployment(ctx context.Context) error {
	if !deploySHARe.MatchString(h.ServerCommit) || h.ServerStartedAt.IsZero() || time.Since(h.ServerStartedAt) < serverDeploymentGrace {
		return nil
	}
	workspaces, err := h.Queries.ListServerDeploymentWorkspaces(ctx)
	if err != nil {
		return err
	}
	for _, ws := range workspaces {
		if err := h.saveDeployment(ctx, ws, "cheese-work", "re-multica", "live", h.ServerCommit, h.ServerStartedAt, -1); err != nil {
			return err
		}
	}
	return nil
}

// ListDeployments is a workspace-authenticated, read-only view.
func (h *Handler) ListDeployments(w http.ResponseWriter, r *http.Request) {
	ws := h.resolveWorkspaceID(r)
	if _, ok := h.requireWorkspaceMember(w, r, ws, "workspace not found"); !ok {
		return
	}
	rows, err := h.Queries.ListLiveDeployments(r.Context(), parseUUID(ws))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list deployments")
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

func (h *Handler) saveDeployment(ctx context.Context, workspaceID pgtype.UUID, owner, repo, environment, sha string, at time.Time, statusID int64) error {
	_, err := h.Queries.UpsertDeploymentState(ctx, db.UpsertDeploymentStateParams{
		WorkspaceID: workspaceID, RepoOwner: owner, RepoName: repo, Environment: environment, Sha: sha,
		DeployedAt: pgtype.Timestamptz{Time: at, Valid: true}, StatusID: statusID,
	})
	return err
}

var (
	deployRepoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
	// A full commit id: a branch or short sha could mean another commit later.
	deploySHARe = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// RecordDeployment (POST /api/deployments/record) is how a workspace owner or
// admin attests that sha is now deployed to an environment, for CD systems that
// do not create GitHub Deployments. Recording an older commit is a rollback.
// Agent runs cannot attest the deployment their own work is waiting for.
func (h *Handler) RecordDeployment(w http.ResponseWriter, r *http.Request) {
	if isMachineCredentialActor(r) {
		writeError(w, http.StatusForbidden, humanActorOnlyMessage)
		return
	}
	member, ok := h.requireWorkspaceRole(w, r, h.resolveWorkspaceID(r), "workspace not found", "owner", "admin")
	if !ok {
		return
	}
	var req struct {
		Repository  string `json:"repository"`
		Environment string `json:"environment"`
		SHA         string `json:"sha"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Environment == "" {
		req.Environment = "live"
	}
	sha := strings.ToLower(req.SHA)
	if !deployRepoRe.MatchString(req.Repository) || !deploySHARe.MatchString(sha) || !service.ValidDeployEnvironment(req.Environment) {
		writeError(w, http.StatusBadRequest, "repository (owner/name), a full commit sha and a lowercase environment are required")
		return
	}
	owner, repo, _ := strings.Cut(req.Repository, "/")
	// Status id 0 marks a record that has no GitHub deployment status.
	stored, err := h.Queries.UpsertDeploymentState(r.Context(), db.UpsertDeploymentStateParams{
		WorkspaceID: member.WorkspaceID, RepoOwner: owner, RepoName: repo, Environment: req.Environment, Sha: sha,
		DeployedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		slog.Warn("deployment: record failed", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to record deployment")
		return
	}
	if stored == 0 {
		writeError(w, http.StatusConflict, "a later deployment of this environment is already recorded")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"repository": req.Repository, "environment": req.Environment, "sha": sha})
}

type ghDeploymentStatusPayload struct {
	DeploymentStatus struct {
		ID          int64     `json:"id"`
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
// workspace the installation is connected to. A failed write returns an error
// so the delivery fails and can be redelivered.
func (h *Handler) handleDeploymentStatusEvent(ctx context.Context, body []byte) error {
	var p ghDeploymentStatusPayload
	if json.Unmarshal(body, &p) != nil || p.DeploymentStatus.State != "success" || p.Installation.ID == 0 {
		return nil
	}
	env := strings.ToLower(p.DeploymentStatus.Environment)
	owner, repo, sha := p.Repository.Owner.Login, p.Repository.Name, p.Deployment.SHA
	if !service.ValidDeployEnvironment(env) || owner == "" || repo == "" || !deploySHARe.MatchString(sha) || p.DeploymentStatus.CreatedAt.IsZero() || p.DeploymentStatus.ID <= 0 {
		return nil
	}
	installs, err := h.Queries.ListGitHubInstallationsByInstallationID(ctx, p.Installation.ID)
	for _, inst := range installs {
		if err == nil {
			err = h.saveDeployment(ctx, inst.WorkspaceID, owner, repo, env, sha, p.DeploymentStatus.CreatedAt, p.DeploymentStatus.ID)
		}
	}
	return err
}
