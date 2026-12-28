package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

func managedRepoTokenUser(r *http.Request) string {
	if middleware.DaemonWorkspaceIDFromContext(r.Context()) != "" {
		return middleware.DaemonTokenOwnerIDFromContext(r.Context())
	}
	return requestUserID(r)
}

type managedRepoTokenAudit struct {
	purpose      string
	result       string
	taskID       pgtype.UUID
	runtimeID    pgtype.UUID
	repositories []string
	permissions  map[string]string
}

func (a *managedRepoTokenAudit) log(r *http.Request, workspaceID string) {
	slog.InfoContext(r.Context(), "managed GitHub repository credential",
		"purpose", a.purpose, "result", a.result, "workspace_id", workspaceID, "user_id", managedRepoTokenUser(r),
		"task_id", uuidToString(a.taskID), "runtime_id", uuidToString(a.runtimeID),
		"repositories", a.repositories, "permissions", a.permissions)
}

func (h *Handler) managedRepoTokenTask(r *http.Request, workspaceID, taskID string) (db.AgentTaskQueue, bool) {
	ctx := r.Context()
	id, err := parseStrictUUID(taskID)
	if err != nil || patBoundToOtherWorkspace(r, workspaceID) {
		return db.AgentTaskQueue{}, false
	}
	caller, err := h.getWorkspaceMember(ctx, managedRepoTokenUser(r), workspaceID)
	if err != nil || !capability.Can(caller.Role, capability.RepositoryRead, capability.Resource{Visible: true, Listed: true}) {
		return db.AgentTaskQueue{}, false
	}
	task, err := h.Queries.GetAgentTask(ctx, id)
	if err != nil || task.Status != "running" || !task.RuntimeID.Valid {
		return task, false
	}
	scope, err := h.TaskService.ResolveTaskScopeChecked(ctx, task)
	if err != nil || scope.WorkspaceID != workspaceID {
		return task, false
	}
	runtime, err := h.getAgentRuntime(ctx, obsmetrics.RuntimeLookupSourceDaemonAPI, task.RuntimeID)
	return task, err == nil && uuidToString(runtime.WorkspaceID) == workspaceID &&
		h.verifyDaemonRuntimeAuthorized(r, runtime)
}

type managedRepoScope struct {
	repos   []RepoData
	project pgtype.UUID
	people  []pgtype.UUID
	members []pgtype.UUID
}

func (h *Handler) managedRepoTokenScope(ctx context.Context, ws db.Workspace, task db.AgentTaskQueue) (managedRepoScope, bool) {
	agent, err := h.Queries.GetAgent(ctx, task.AgentID)
	if err != nil || agent.WorkspaceID != ws.ID || agent.ArchivedAt.Valid {
		return managedRepoScope{}, false
	}
	runtime, err := h.Queries.GetAgentRuntime(ctx, task.RuntimeID)
	if err != nil {
		return managedRepoScope{}, false
	}

	people := projectaccess.RunPrincipals(task, agent.OwnerID)
	if !people[0].Valid {
		people[0] = agent.OwnerID
	}
	for _, person := range people {
		member, err := h.getWorkspaceMember(ctx, uuidToString(person), uuidToString(ws.ID))
		if err != nil || !capability.Can(member.Role, capability.RepositoryRead, capability.Resource{Visible: true, Listed: true}) || !service.RuntimeAllowsUser(runtime, person) {
			return managedRepoScope{}, false
		}
	}
	originator := uuidToString(people[0])
	if !h.invokeAgentDecision(ctx, agent, string(publicapiv1.ActorMember), originator, originator, uuidToString(ws.ID)) {
		return managedRepoScope{}, false
	}

	members := people
	projectID, ok := h.managedRepoTokenProject(ctx, ws.ID, task, &people)
	if !ok {
		return managedRepoScope{}, false
	}
	if projectID.Valid {
		hidden, err := projectaccess.ForPrincipals(ctx, h.Queries, ws.ID, people...)
		if err != nil || !hidden.CanSeeProject(projectID) {
			return managedRepoScope{}, false
		}
	}
	scope, err := h.resolveClaimProjectContext(ctx, projectID, ws.ID)
	return managedRepoScope{repos: scope.Repos, project: projectID, people: people, members: members}, err == nil
}

func (h *Handler) managedRepoTokenProject(ctx context.Context, wsID pgtype.UUID, task db.AgentTaskQueue, people *[]pgtype.UUID) (pgtype.UUID, bool) {
	switch {
	case task.IssueID.Valid:
		if !task.ClaimedProjectID.Valid {
			return pgtype.UUID{}, false
		}
		issue, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: task.IssueID, WorkspaceID: wsID})
		return task.ClaimedProjectID, err == nil && issue.ProjectID == task.ClaimedProjectID
	case task.ChatSessionID.Valid:
		chat, err := h.Queries.GetChatSession(ctx, task.ChatSessionID)
		*people = append(*people, chat.CreatorID)
		return chat.ProjectID, err == nil && chat.WorkspaceID == wsID
	case task.AutopilotRunID.Valid:
		run, err := h.Queries.GetAutopilotRun(ctx, task.AutopilotRunID)
		if err != nil {
			return pgtype.UUID{}, false
		}
		autopilot, err := h.Queries.GetAutopilot(ctx, run.AutopilotID)
		return autopilot.ProjectID, err == nil && autopilot.WorkspaceID == wsID
	case !task.DocID.Valid:
		// Quick-create uses workspace repositories and carries project ownership metadata.
		var quickCreate service.QuickCreateContext
		err := json.Unmarshal(task.Context, &quickCreate)
		return pgtype.UUID{}, err == nil && quickCreate.Type == service.QuickCreateContextType &&
			quickCreate.WorkspaceID == uuidToString(wsID)
	default:
		return pgtype.UUID{}, false
	}
}

func managedRepoTokenAllows(repos []RepoData, owner, name string) bool {
	for _, candidate := range repos {
		o, n, ok := parseGitHubOwnerRepo(candidate.URL)
		if ok && o == owner && n == name {
			return true
		}
	}
	return false
}

func managedRepoTokenAllowsAll(scope []RepoData, owner string, repos []string) bool {
	for _, repo := range repos {
		if !managedRepoTokenAllows(scope, owner, repo) {
			return false
		}
	}
	return true
}
