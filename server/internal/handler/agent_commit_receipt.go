package handler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const neutralTevoAuthor = "Tevo Studio"

// ReportAgentCommitReceipt only accepts attribution from the daemon owning
// the active run, with the same repository scope as managed GitHub access.
func (h *Handler) ReportAgentCommitReceipt(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	workspaceID := chi.URLParam(r, "workspaceId")
	var req struct {
		TaskID  string `json:"task_id"`
		RepoURL string `json:"repo_url"`
		SHA     string `json:"sha"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid commit receipt")
		return
	}
	owner, repo, valid := parseGitHubOwnerRepo(req.RepoURL)
	if !valid || owner != "tevo-studio" || !agentReviewSHA.MatchString(req.SHA) {
		writeError(w, http.StatusBadRequest, "invalid commit repository or SHA")
		return
	}
	if middleware.DaemonIDFromContext(ctx) == "" {
		writeError(w, http.StatusForbidden, "commit receipts require a daemon credential")
		return
	}
	task, allowed := h.managedRepoTokenTask(r, workspaceID, req.TaskID)
	if !allowed {
		writeError(w, http.StatusForbidden, "commit receipts require an authorized running task")
		return
	}
	ws, err := h.Queries.GetWorkspace(ctx, parseUUID(workspaceID))
	if err != nil || !githubFeaturesEnabled(ws) || workspaceAgentGitIdentityMode(ws.Settings) != AgentGitIdentityModeBot ||
		githubReadGrantPolicy(ws.Settings).Enabled || !managedRepoTokenAllows(parseWorkspaceRepos(ws.Repos), owner, repo) {
		writeError(w, http.StatusForbidden, "repository is outside managed commit scope")
		return
	}
	scope, allowed := h.managedRepoTokenScope(ctx, ws, task)
	if !allowed || !managedRepoTokenAllows(scope.repos, owner, repo) {
		writeError(w, http.StatusForbidden, "repository is outside the authorized run scope")
		return
	}
	_, err = h.DB.Exec(ctx, `INSERT INTO agent_commit_receipt (workspace_id, repo, sha, task_id)
        SELECT $1, $2, $3, id FROM agent_task_queue
        WHERE id = $4 AND status = 'running' AND runtime_id = $5
        ON CONFLICT DO NOTHING`, ws.ID, repo, req.SHA, task.ID, task.RuntimeID)
	if err != nil {
		slog.ErrorContext(ctx, "store agent commit receipt", "task_id", task.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to store commit receipt")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type commitAuthorEvidence struct {
	name, lab, model string
}

func (h *Handler) tevoCommitAuthors(ctx context.Context, pr db.GithubPullRequest, shas []string) (map[string]commitAuthorEvidence, error) {
	rows, err := h.DB.Query(ctx, `WITH receipts AS (
        SELECT sha, task_id, count(*) OVER (PARTITION BY sha) AS claims
        FROM agent_commit_receipt
        WHERE workspace_id = $1 AND repo = $2 AND sha = ANY($3::text[])
    )
    SELECT c.sha, a.name, COALESCE(r.provider, ''), COALESCE(cr.receipt->>'model', '')
    FROM receipts c
    JOIN agent_task_queue t ON t.id = c.task_id
    JOIN agent a ON a.id = t.agent_id AND a.workspace_id = $1
    LEFT JOIN agent_runtime r ON r.id = t.runtime_id AND r.workspace_id = $1
    LEFT JOIN task_context_receipt cr ON cr.task_id = t.id AND cr.workspace_id = $1
    WHERE c.claims = 1`, pr.WorkspaceID, strings.ToLower(pr.RepoName), shas)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	authors := make(map[string]commitAuthorEvidence)
	for rows.Next() {
		var sha, name, provider, model string
		if err := rows.Scan(&sha, &name, &provider, &model); err != nil {
			return nil, err
		}
		authors[sha] = commitAuthorEvidence{name + " (Multica)", agentreview.LabForProvider(provider), model}
	}
	return authors, rows.Err()
}

type agentCommitReceiptView struct {
	Repository string `json:"repository"`
	SHA        string `json:"sha"`
}

func (h *Handler) listAgentCommitReceipts(ctx context.Context, workspaceID, taskID pgtype.UUID) ([]agentCommitReceiptView, error) {
	rows, err := h.DB.Query(ctx, `SELECT repo, sha FROM agent_commit_receipt
        WHERE workspace_id = $1 AND task_id = $2 ORDER BY repo, sha`, workspaceID, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var receipts []agentCommitReceiptView
	for rows.Next() {
		var receipt agentCommitReceiptView
		if err := rows.Scan(&receipt.Repository, &receipt.SHA); err != nil {
			return nil, err
		}
		receipt.Repository = "tevo-studio/" + receipt.Repository
		receipts = append(receipts, receipt)
	}
	return receipts, rows.Err()
}
