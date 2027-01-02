package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/draftcapacity"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func (h *Handler) managedDraftInventory(ctx context.Context, ws db.Workspace, scope draftcapacity.Scope,
	ref draftcapacity.Ref, pending []draftcapacity.Pending,
) (draftcapacity.Inventory, error) {
	rows, err := h.DB.Query(ctx, `
		SELECT COALESCE(resource_ref->>'url', '') FROM project_resource
		WHERE workspace_id=$1 AND project_id=$2 AND resource_type='github_repo'
		UNION
		SELECT 'https://github.com/' || lower(pr.repo_owner || '/' || pr.repo_name)
		FROM issue i
		JOIN issue_pull_request link ON link.issue_id = i.id
		JOIN github_pull_request pr ON pr.id = link.pull_request_id AND pr.workspace_id = i.workspace_id
		WHERE i.workspace_id=$1 AND i.project_id=$2
		UNION
		SELECT 'https://github.com/' || repo FROM draft_pr_reservation WHERE workspace_id=$1 AND project_id=$2`, scope.Workspace, scope.Project)
	if err != nil {
		return draftcapacity.Inventory{}, err
	}
	urls, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return draftcapacity.Inventory{}, err
	}
	installs, err := h.Queries.ListGitHubInstallationsByWorkspace(ctx, ws.ID)
	if err != nil {
		return draftcapacity.Inventory{}, err
	}
	installationByOwner := make(map[string]int64)
	for _, install := range installs {
		owner := strings.ToLower(install.AccountLogin)
		if previous, ok := installationByOwner[owner]; ok && previous != install.InstallationID {
			installationByOwner[owner] = 0
		} else {
			installationByOwner[owner] = install.InstallationID
		}
	}
	sources := make([]draftcapacity.Repository, 0, len(urls)+1)
	seen := make(map[string]bool)
	for _, url := range append(urls, "https://github.com/"+ref.Repo) {
		owner, name, ok := parseGitHubOwnerRepo(url)
		if !ok || !validGitHubName(owner) || !validGitHubName(name) || installationByOwner[owner] <= 0 {
			return draftcapacity.Inventory{}, fmt.Errorf("%w: repository or installation is unavailable", draftcapacity.ErrInventory)
		}
		if key := owner + "/" + name; !seen[key] {
			seen[key] = true
			sources = append(sources, draftcapacity.Repository{Owner: owner, Name: name, Installation: installationByOwner[owner]})
		}
	}
	return draftcapacity.ReadInventory(ctx, h.githubQuotaClient(), scope.Project, sources, pending,
		func(ctx context.Context, repo draftcapacity.Repository, ids []int32) (map[int32][]uuid.UUID, error) {
			return h.draftProjectLinks(ctx, scope, repo, ids)
		})
}

func (h *Handler) draftProjectLinks(ctx context.Context, scope draftcapacity.Scope, repo draftcapacity.Repository, ids []int32) (map[int32][]uuid.UUID, error) {
	rows, err := h.DB.Query(ctx, `
		SELECT DISTINCT pr.pr_number, coalesce(i.project_id, '00000000-0000-0000-0000-000000000000'::uuid)
		FROM github_pull_request pr
		JOIN issue_pull_request link ON link.pull_request_id = pr.id
		JOIN issue i ON i.id = link.issue_id AND i.workspace_id = pr.workspace_id
		WHERE pr.workspace_id = $1 AND lower(pr.repo_owner) = $2 AND lower(pr.repo_name) = $3
		  AND pr.pr_number = ANY($4::int[])
		UNION
		SELECT pr_number, project_id FROM draft_pr_reservation
		WHERE workspace_id = $1 AND repo = $2 || '/' || $3 AND pr_number = ANY($4::int[])`,
		scope.Workspace, repo.Owner, repo.Name, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int32][]uuid.UUID)
	for rows.Next() {
		var number int32
		var project uuid.UUID
		if err := rows.Scan(&number, &project); err != nil {
			return nil, err
		}
		out[number] = append(out[number], project)
	}
	return out, rows.Err()
}

func (h *Handler) reserveManagedDraft(w http.ResponseWriter, r *http.Request, ws db.Workspace, task db.AgentTaskQueue,
	project pgtype.UUID, repo string, req protocol.DraftReservationRequest,
) {
	result := protocol.DraftReservationResult{Checked: true}
	if !project.Valid {
		writeJSON(w, http.StatusOK, result)
		return
	}
	database, ok := h.DB.(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	})
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "draft reservation database unavailable")
		return
	}
	store := draftcapacity.Store{DB: database}
	scope := draftcapacity.Scope{Workspace: uuid.UUID(ws.ID.Bytes), Project: uuid.UUID(project.Bytes), Task: uuid.UUID(task.ID.Bytes)}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	if req.Release != "" {
		id, err := uuid.Parse(req.Release)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid draft reservation ID")
			return
		}
		if err := store.ReleaseRejected(ctx, scope, id); err != nil {
			writeError(w, http.StatusServiceUnavailable, "draft reservation release unavailable")
			return
		}
		writeJSON(w, http.StatusOK, result)
		return
	}
	owner, head, hasOwner := strings.Cut(req.Head, ":")
	if !hasOwner || !validGitHubName(owner) || head == "" || req.Base == "" ||
		strings.ContainsAny(head+req.Base, "\x00\r\n:") {
		writeError(w, http.StatusBadRequest, "draft reservation requires head and base refs")
		return
	}
	ref := draftcapacity.Ref{Repo: repo, Head: strings.ToLower(owner) + ":" + head, Base: req.Base}
	reservation, err := store.Reserve(ctx, scope, ref, func(ctx context.Context, pending []draftcapacity.Pending) (draftcapacity.Inventory, error) {
		return h.managedDraftInventory(ctx, ws, scope, ref, pending)
	})
	if err != nil {
		switch {
		case errors.Is(err, draftcapacity.ErrFull), errors.Is(err, draftcapacity.ErrPending):
			writeError(w, http.StatusConflict, err.Error())
		default:
			slog.WarnContext(ctx, "draft inventory unavailable", "workspace_id", ws.ID, "project_id", project, "error", err)
			writeError(w, http.StatusServiceUnavailable, "project draft inventory needs reconciliation")
		}
		return
	}
	current, allowed := h.managedRepoTokenTask(r, uuidToString(ws.ID), uuidToString(task.ID))
	currentWS, err := h.Queries.GetWorkspace(ctx, ws.ID)
	now, scoped := h.managedRepoTokenScope(ctx, currentWS, current)
	owner, name, _ := strings.Cut(repo, "/")
	if !allowed || err != nil || !scoped || now.project != project || githubReadGrantPolicy(currentWS.Settings).Enabled ||
		!githubFeaturesEnabled(currentWS) || workspaceAgentGitIdentityMode(currentWS.Settings) != AgentGitIdentityModeBot ||
		!managedRepoTokenAllows(now.repos, owner, name) || !managedRepoTokenAllows(parseWorkspaceRepos(currentWS.Repos), owner, name) {
		if reservation.Reservation != uuid.Nil {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = store.ReleaseRejected(releaseCtx, scope, reservation.Reservation)
		}
		writeError(w, http.StatusForbidden, "run scope changed during draft reservation")
		return
	}
	result.ExistingPR = reservation.ExistingPR
	if reservation.Reservation != uuid.Nil {
		result.ID = reservation.Reservation.String()
	}
	writeJSON(w, http.StatusOK, result)
}
