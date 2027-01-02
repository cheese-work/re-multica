package handler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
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
		TaskID  string   `json:"task_id"`
		RepoURL string   `json:"repo_url"`
		SHA     string   `json:"sha"`
		Sources []string `json:"sources"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid commit receipt")
		return
	}
	owner, repo, valid := parseGitHubOwnerRepo(req.RepoURL)
	if !valid || owner != "tevo-studio" || (!agentReviewSHA.MatchString(req.SHA) || req.SHA == strings.Repeat("0", 40)) {
		writeError(w, http.StatusBadRequest, "invalid commit repository or SHA")
		return
	}
	if len(req.Sources) > 512 || slices.ContainsFunc(req.Sources, func(sha string) bool {
		return sha == req.SHA || !agentReviewSHA.MatchString(sha)
	}) {
		writeError(w, http.StatusBadRequest, "invalid commit ancestry")
		return
	}
	if req.Sources == nil {
		req.Sources = []string{}
	}
	if middleware.DaemonIDFromContext(ctx) == "" && middleware.DaemonAuthPathFromContext(ctx) != middleware.DaemonAuthPathPAT {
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
	_, err = h.DB.Exec(ctx, `INSERT INTO agent_commit_receipt (workspace_id, repo, sha, task_id, source_shas)
        SELECT $1, $2, $3, id, $6::text[] FROM agent_task_queue
        WHERE id = $4 AND status = 'running' AND runtime_id = $5
        ON CONFLICT (workspace_id,repo,sha,task_id) DO UPDATE SET source_shas =
          ARRAY(SELECT DISTINCT unnest(agent_commit_receipt.source_shas || EXCLUDED.source_shas))
        WHERE NOT agent_commit_receipt.source_shas @> EXCLUDED.source_shas`, ws.ID, repo, req.SHA, task.ID, task.RuntimeID, req.Sources)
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

func (h *Handler) tevoCommitAuthors(ctx context.Context, pr db.GithubPullRequest, shas []string) (map[string][]commitAuthorEvidence, error) {
	rows, err := h.DB.Query(ctx, `WITH RECURSIVE ancestry(tip,sha) AS (
        SELECT input.sha,input.sha FROM unnest($3::text[]) AS input(sha)
        UNION
        SELECT ancestry.tip, source.sha FROM ancestry
        JOIN agent_commit_receipt c ON c.workspace_id=$1 AND c.repo=$2 AND c.sha=ancestry.sha
        CROSS JOIN LATERAL unnest(c.source_shas) AS source(sha)
    ), claims AS (
        SELECT ancestry.tip, ancestry.sha, c.task_id,
          count(c.task_id) OVER (PARTITION BY ancestry.tip,ancestry.sha) AS count
        FROM ancestry
        LEFT JOIN agent_commit_receipt c ON c.workspace_id=$1 AND c.repo=$2 AND c.sha=ancestry.sha
    )
    SELECT DISTINCT c.tip, COALESCE(a.name,''), COALESCE(r.provider,''), COALESCE(cr.receipt->>'model','')
    FROM claims c
    LEFT JOIN agent_task_queue t ON c.count=1 AND t.id=c.task_id
    LEFT JOIN agent a ON a.id=t.agent_id AND a.workspace_id=$1
    LEFT JOIN agent_runtime r ON a.id IS NOT NULL AND r.id=t.runtime_id AND r.workspace_id=$1
    LEFT JOIN task_context_receipt cr ON a.id IS NOT NULL AND cr.task_id=t.id AND cr.workspace_id=$1`,
		pr.WorkspaceID, strings.ToLower(pr.RepoName), shas)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	authors := make(map[string][]commitAuthorEvidence)
	for rows.Next() {
		var sha, name, provider, model string
		if err := rows.Scan(&sha, &name, &provider, &model); err != nil {
			return nil, err
		}
		if name != "" {
			name += " (Multica)"
		}
		authors[sha] = append(authors[sha], commitAuthorEvidence{name, agentreview.LabForProvider(provider), model})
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
