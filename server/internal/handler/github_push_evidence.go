package handler

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func (h *Handler) RecordGitHubPushes(w http.ResponseWriter, r *http.Request) {
	task, workspaceID, ok := h.requireDaemonTaskAccessWithWorkspace(w, r, chi.URLParam(r, "taskId"))
	if !ok {
		return
	}
	if !task.IssueID.Valid || task.Status != "running" {
		writeError(w, http.StatusBadRequest, "push evidence requires an issue run")
		return
	}
	var updates []protocol.GitHubPush
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 100<<10)).Decode(&updates); err != nil || len(updates) == 0 || len(updates) > 100 {
		writeError(w, http.StatusBadRequest, "invalid Git push evidence")
		return
	}
	ctx := r.Context()
	runtime, runtimeErr := h.Queries.GetAgentRuntime(ctx, task.RuntimeID)
	agent, agentErr := h.Queries.GetAgent(ctx, task.AgentID)
	if runtimeErr != nil || agentErr != nil {
		writeError(w, http.StatusServiceUnavailable, "could not resolve push author")
		return
	}
	lab := agentreview.LabForProvider(runtime.Provider)
	botLogin, _ := githubBotIdentityCached()
	botLogin = strings.TrimSuffix(strings.ToLower(botLogin), "[bot]")
	if lab == "" || botLogin == "" || agent.Name == "" {
		writeError(w, http.StatusUnprocessableEntity, "push author is unknown")
		return
	}

	for _, update := range updates {
		if !update.ValidUpdate() || update.Repo != updates[0].Repo {
			writeError(w, http.StatusBadRequest, "invalid Git ref update")
			return
		}
	}
	// Reuse the same workspace, runtime and repository scope as token issuance;
	// an issue run from another project cannot contribute a receipt here.
	workspace, err := h.Queries.GetWorkspace(ctx, parseUUID(workspaceID))
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not read workspace repository scope")
		return
	}
	owner, repo, _ := strings.Cut(updates[0].Repo, "/")
	scope, scoped := h.managedRepoTokenScope(ctx, workspace, task)
	if !scoped || !githubFeaturesEnabled(workspace) ||
		workspaceAgentGitIdentityMode(workspace.Settings) != AgentGitIdentityModeBot ||
		!managedRepoTokenAllowsAll(scope.repos, owner, []string{repo}) ||
		!managedRepoTokenAllowsAll(parseWorkspaceRepos(workspace.Repos), owner, []string{repo}) {
		writeError(w, http.StatusForbidden, "cannot record Git push outside the managed repository scope")
		return
	}
	payload, _ := json.Marshal(updates)
	_, err = h.DB.Exec(ctx, `INSERT INTO github_push_evidence (workspace_id, issue_id, task_id, repo, ref, before_sha, head_sha, author_name, author_lab, bot_login)
		SELECT $1, producer.issue_id, producer.id, repo, ref, before, head, $3, $4, $5
		FROM (SELECT id, issue_id FROM agent_task_queue WHERE id = $2 AND status = 'running' FOR KEY SHARE) producer
		CROSS JOIN jsonb_to_recordset($6::jsonb) AS updates(repo text, ref text, before text, head text)
		ON CONFLICT DO NOTHING`, workspace.ID, task.ID, agent.Name, lab, botLogin, payload)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not store Git push evidence")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) ReadGitHubPushEvidence(w http.ResponseWriter, r *http.Request) {
	task, workspaceID, ok := h.requireDaemonTaskAccessWithWorkspace(w, r, chi.URLParam(r, "taskId"))
	if !ok {
		return
	}
	q := r.URL.Query()
	head := protocol.GitHubPush{Repo: q.Get("repo"), Ref: q.Get("ref"), Head: q.Get("head")}
	author, lab, bot, base := q.Get("author"), q.Get("lab"), q.Get("bot"), q.Get("base")
	baseHead := head
	baseHead.Head = base
	if !head.ValidHead() || !baseHead.ValidHead() || author == "" || lab == "" || bot == "" || !task.IssueID.Valid {
		writeError(w, http.StatusBadRequest, "invalid Git push evidence query")
		return
	}

	// Match the reviewed lab at the head. Earlier pushes may come from another
	// provider, but every receipt must belong to the same agent and issue.
	// UNION deduplicates nodes even after a ref has moved back and forth.
	var recorded bool
	err := h.DB.QueryRow(r.Context(), `WITH RECURSIVE receipts AS (
		SELECT e.before_sha, e.head_sha, e.author_lab, producer.agent_id FROM github_push_evidence e
		JOIN agent_task_queue producer ON producer.id = e.task_id
		WHERE e.issue_id = $1 AND e.workspace_id = $10 AND producer.issue_id = e.issue_id AND e.repo = $2 AND e.ref = $3
		  AND (e.author_name = $4 OR right(e.author_name, length($4::text)+3) = ' (' || $4 || ')')
		  AND e.bot_login = $6
	), heads(sha, agent_id) AS (
		SELECT before_sha, agent_id FROM receipts WHERE head_sha = $7 AND author_lab = $5
		UNION
		SELECT e.before_sha, e.agent_id FROM receipts e JOIN heads ON e.head_sha = heads.sha AND e.agent_id = heads.agent_id
	)
	SELECT EXISTS (SELECT 1 FROM heads WHERE sha IN ($8, $9))`,
		task.IssueID, head.Repo, head.Ref, author, lab, bot, head.Head, protocol.GitZeroOID, base, parseUUID(workspaceID)).Scan(&recorded)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not read Git push evidence")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"recorded": recorded})
}
