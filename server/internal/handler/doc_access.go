package handler

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	docVisibilityWorkspace = "workspace"
	docVisibilityPrivate   = "private"

	docScopeAll       = "all"
	docScopeWorkspace = "workspace"
	docScopePrivate   = "private"
)

func validDocVisibility(v string) bool {
	return v == docVisibilityWorkspace || v == docVisibilityPrivate || v == "project"
}

// parseDocScope reads the optional ?scope= parameter for list and search.
// Human callers default to "all" (workspace + own private docs). Agent task
// runs default to "workspace" so an agent working on a public issue does not
// accidentally pull private drafts into a shared thread; they opt in with
// --scope private or --scope all when acting for the user.
func parseDocScope(r *http.Request) (string, bool) {
	scope := r.URL.Query().Get("scope")
	if r.URL.Query().Get("project_id") != "" {
		return "project", true
	}
	if scope == "" {
		if isTaskTokenRequest(r) {
			return docScopeWorkspace, true
		}
		return docScopeAll, true
	}
	switch scope {
	case docScopeAll, docScopeWorkspace, docScopePrivate, "project":
		return scope, true
	default:
		return "", false
	}
}

// docViewerID returns the user whose private docs the request may access.
// Doc routes run under PreferTrigger, so a human caller or a run triggered by
// that person with their own (or unowned) agent resolves to that person; any
// other agent run gets an invalid UUID and sees workspace docs only.
func (h *Handler) docViewerID(r *http.Request) pgtype.UUID {
	viewer := h.privateViewerID(r)
	if viewer == "" {
		return pgtype.UUID{}
	}
	return parseUUIDOrInvalid(viewer)
}

// defaultCreateDocVisibility returns the default (visibility, ownerID, projectID) when a
// create request specifies neither a destination folder nor an explicit
// visibility. Human callers and team-scoped runs default to "workspace"; agent
// runs originating from a private context (a 1-on-1 chat session or a private
// doc discussion owned by viewer) default to "private" so casual doc creation
// from private conversations cannot accidentally publish to the whole team.
func (h *Handler) defaultCreateDocVisibility(ctx context.Context, q *db.Queries, r *http.Request, wsUUID, viewer pgtype.UUID) (string, pgtype.UUID, pgtype.UUID) {
	if !isTaskTokenRequest(r) {
		return docVisibilityWorkspace, pgtype.UUID{}, pgtype.UUID{}
	}
	taskID, err := util.ParseUUID(r.Header.Get("X-Task-ID"))
	if err != nil {
		return docVisibilityWorkspace, pgtype.UUID{}, pgtype.UUID{}
	}
	task, err := q.GetAgentTask(ctx, taskID)
	if err != nil {
		return docVisibilityWorkspace, pgtype.UUID{}, pgtype.UUID{}
	}
	if task.ChatSessionID.Valid && viewer.Valid {
		return docVisibilityPrivate, viewer, pgtype.UUID{}
	}
	if task.DocID.Valid {
		doc, err := q.GetDoc(ctx, db.GetDocParams{ID: task.DocID, WorkspaceID: wsUUID})
		if err == nil && doc.Visibility == "project" {
			return "project", pgtype.UUID{}, doc.ProjectID
		}
		if err == nil && doc.Visibility == docVisibilityPrivate && doc.OwnerID.Valid && doc.OwnerID == viewer {
			return docVisibilityPrivate, viewer, pgtype.UUID{}
		}
	}
	return docVisibilityWorkspace, pgtype.UUID{}, pgtype.UUID{}
}

func canAccessDoc(visibility string, ownerID, viewerID pgtype.UUID) bool {
	return visibility == docVisibilityWorkspace || (visibility == docVisibilityPrivate && viewerID.Valid && ownerID.Valid && ownerID == viewerID)
}

// publishDocEvent publishes a doc or folder event, routing private items
// strictly to their owner's workspace-member scope so private metadata never
// enters workspace fanout.
func (h *Handler) publishDocEvent(eventType, workspaceID, actorType, actorID, visibility string, ownerID, projectID pgtype.UUID, payload any) {
	if visibility == "project" {
		ws := parseUUIDOrInvalid(workspaceID)
		readers, err := projectaccess.DocReaders(context.Background(), h.Queries, db.Doc{WorkspaceID: ws, Visibility: visibility, ProjectID: projectID})
		if err != nil {
			return
		}
		for _, id := range readers {
			h.Bus.Publish(events.Event{Type: eventType, WorkspaceID: workspaceID, ActorType: actorType, ActorID: actorID, Payload: payload, MemberPrivateUserID: id})
		}
		return
	}
	if visibility != "workspace" && visibility != "private" {
		return
	}
	e := events.Event{
		Type:        eventType,
		WorkspaceID: workspaceID,
		ActorType:   actorType,
		ActorID:     actorID,
		Payload:     payload,
	}
	if visibility == docVisibilityPrivate {
		if !ownerID.Valid {
			slog.Warn("doc event: dropping private event without owner", "event_type", eventType, "workspace_id", workspaceID)
			return
		}
		e.MemberPrivateUserID = uuidToString(ownerID)
	}
	h.Bus.Publish(e)
}

// canReclaimDocItem reports whether actorID (with workspace member record) may
// reclaim a workspace doc or folder into their private space. Mirrors deletion
// authority: workspace owners/admins, the member who created it, or the current
// owner of the agent that created it.
func (h *Handler) canReclaimDocItem(r *http.Request, q *db.Queries, workspaceID pgtype.UUID, actorID string, member db.Member, creatorType string, creatorID pgtype.UUID) bool {
	return capability.Can(member.Role, capability.DocAccessManage, capability.Resource{Visible: true, Listed: true}) ||
		h.isDocItemCreatorOrAgentOwner(r, q, workspaceID, actorID, creatorType, creatorID)
}

func (h *Handler) isDocItemCreatorOrAgentOwner(r *http.Request, q *db.Queries, workspaceID pgtype.UUID, actorID, creatorType string, creatorID pgtype.UUID) bool {
	switch creatorType {
	case "member":
		return uuidToString(creatorID) == actorID
	case "agent":
		agent, err := q.GetAgent(r.Context(), creatorID)
		return err == nil && agent.WorkspaceID == workspaceID && uuidToString(agent.OwnerID) == actorID
	default:
		return false
	}
}

// Visibility changes require a human. Narrowing also requires creator/admin
// authority over every item; transaction queries avoid a second pool acquisition.
func (h *Handler) requireDocVisibilityChange(
	q *db.Queries,
	w http.ResponseWriter,
	r *http.Request,
	workspaceID string,
	toVis string,
	projectID pgtype.UUID,
	noun string,
	checkReclaim func(actorID string, member db.Member) bool,
) (pgtype.UUID, bool) {
	actorType, actorID := h.resolveActor(r, requestUserID(r), workspaceID)
	if isMachineCredentialActor(r) || actorType != "member" || r.Header.Get("X-Agent-ID") != "" {
		writeError(w, http.StatusForbidden, "only humans can change "+noun+" visibility")
		return pgtype.UUID{}, false
	}
	if toVis == "project" {
		project, err := q.GetProjectInWorkspace(r.Context(), db.GetProjectInWorkspaceParams{WorkspaceID: parseUUID(workspaceID), ID: projectID})
		if err == nil && project.Visibility == docVisibilityWorkspace {
			return pgtype.UUID{}, true
		}
	}
	if toVis == docVisibilityWorkspace {
		return pgtype.UUID{}, true
	}
	member, err := q.GetMemberByUserAndWorkspace(r.Context(), db.GetMemberByUserAndWorkspaceParams{WorkspaceID: parseUUID(workspaceID), UserID: parseUUID(actorID)})
	if err != nil {
		writeError(w, http.StatusForbidden, "workspace member required")
		return pgtype.UUID{}, false
	}
	if !checkReclaim(actorID, member) {
		writeError(w, http.StatusForbidden, "narrowing "+noun+" visibility is restricted to its creator, the creating agent's owner, and workspace owners or admins")
		return pgtype.UUID{}, false
	}
	if toVis == "project" {
		return pgtype.UUID{}, true
	}
	return parseUUID(actorID), true
}

// redactHiddenDocTasks replaces every run tied to a private doc the viewer
// does not own (or a deleted doc the viewer did not originate) with
// restrictedTaskResponse, keeping agent workload counts accurate without
// exposing doc_id, result, or error to other workspace members.
func (h *Handler) redactHiddenDocTasks(ctx context.Context, workspaceID pgtype.UUID, viewerID string, tasks []db.AgentTaskQueue, resp []AgentTaskResponse) error {
	seen := make(map[pgtype.UUID]bool)
	var docIDs []pgtype.UUID
	for _, t := range tasks {
		if t.DocID.Valid && !seen[t.DocID] {
			seen[t.DocID] = true
			docIDs = append(docIDs, t.DocID)
		}
	}
	if len(docIDs) == 0 {
		return nil
	}
	rows, err := h.Queries.ListDocVisibilityByIDs(ctx, db.ListDocVisibilityByIDsParams{
		WorkspaceID: workspaceID,
		Ids:         docIDs,
	})
	if err != nil {
		return err
	}
	byID := make(map[pgtype.UUID]db.ListDocVisibilityByIDsRow, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	for i, t := range tasks {
		if !t.DocID.Valid {
			continue
		}
		row, ok := byID[t.DocID]
		if !ok {
			if viewerID != "" && t.OriginatorUserID.Valid && uuidToString(t.OriginatorUserID) == viewerID {
				continue
			}
			resp[i] = restrictedTaskResponse(resp[i])
			continue
		}
		viewer := parseUUIDOrInvalid(viewerID)
		allowed, err := projectaccess.DocMayRead(ctx, h.Queries, db.Doc{WorkspaceID: workspaceID, Visibility: row.Visibility, OwnerID: row.OwnerID, ProjectID: row.ProjectID}, viewer, viewer)
		if err != nil || !allowed {
			resp[i] = restrictedTaskResponse(resp[i])
		}
	}
	return nil
}

// docPrincipals never substitutes a runtime owner for the agent owner.
func docPrincipals(r *http.Request, q *db.Queries, ws pgtype.UUID) []pgtype.UUID {
	if !isTaskTokenRequest(r) {
		return []pgtype.UUID{parseUUIDOrInvalid(requestUserID(r))}
	}
	task, err := q.GetAgentTask(r.Context(), parseUUIDOrInvalid(r.Header.Get("X-Task-ID")))
	if err != nil {
		return nil
	}
	agent, err := q.GetAgent(r.Context(), task.AgentID)
	if err != nil || agent.WorkspaceID != ws {
		return nil
	}
	return projectaccess.RunPrincipals(task, agent.OwnerID)
}

func (h *Handler) canReadScopedDoc(r *http.Request, ws pgtype.UUID, visibility string, owner, project pgtype.UUID) bool {
	return canReadScopedDocOn(r, h.Queries, ws, visibility, owner, project, h.docViewerID(r))
}

// Transaction callers pass their queries and previously resolved private viewer.
// Never acquire another pool connection while holding a document's write lock.
func canReadScopedDocOn(r *http.Request, q *db.Queries, ws pgtype.UUID, visibility string, owner, project, viewer pgtype.UUID) bool {
	if visibility != "project" {
		return canAccessDoc(visibility, owner, viewer)
	}
	allowed, err := projectaccess.DocMayRead(r.Context(), q, db.Doc{WorkspaceID: ws, Visibility: visibility, OwnerID: owner, ProjectID: project}, pgtype.UUID{}, docPrincipals(r, q, ws)...)
	return err == nil && allowed
}

// resolveDocScope validates identity, destination access and the project write fence.
func (h *Handler) resolveDocScope(w http.ResponseWriter, r *http.Request, q *db.Queries, ws, viewer pgtype.UUID, visibility string, project pgtype.UUID, projectID *string, parent *db.DocFolder) (string, pgtype.UUID, pgtype.UUID, bool) {
	var owner pgtype.UUID
	if parent != nil {
		if visibility != "" && visibility != parent.Visibility {
			writeError(w, 400, "visibility does not match destination folder")
			return "", owner, project, false
		}
		visibility, owner, project = parent.Visibility, parent.OwnerID, parent.ProjectID
	}
	if projectID != nil {
		id, ok := parseUUIDOrBadRequest(w, *projectID, "project_id")
		if !ok {
			return "", owner, project, false
		}
		if parent != nil && id != project {
			writeError(w, 400, "project does not match destination folder")
			return "", owner, project, false
		}
		project = id
	}
	if parent == nil && visibility == "" {
		visibility, owner, project = h.defaultCreateDocVisibility(r.Context(), q, r, ws, viewer)
	}
	if visibility == "project" {
		if h.Storage != nil && (h.resolveAttachmentDownloadMode(h.Storage.ObjectURL("doc-scope")) != attachmentDownloadModeProxy || h.storageURLIsPubliclyReadable(h.Storage.ObjectURL("doc-scope"))) {
			writeError(w, 409, "project docs require private proxy storage")
			return "", owner, project, false
		}
		if !h.FeatureFlags.IsEnabled(r.Context(), featureflags.DocsProjectScope, false) {
			writeError(w, 403, "project docs are not enabled")
			return "", owner, project, false
		}
		if !project.Valid || !canReadScopedDocOn(r, q, ws, visibility, owner, project, viewer) {
			writeError(w, 404, "project not found")
			return "", owner, project, false
		}
		if _, err := q.LockProjectForChatSessionCreate(r.Context(), db.LockProjectForChatSessionCreateParams{ID: project, WorkspaceID: ws}); err != nil {
			writeError(w, 404, "project not found")
			return "", owner, project, false
		}
		return visibility, pgtype.UUID{}, project, true
	}
	if projectID != nil {
		writeError(w, 400, "project_id requires project visibility")
		return "", owner, project, false
	}
	project = pgtype.UUID{}
	if visibility == "private" && parent == nil {
		if !viewer.Valid {
			writeError(w, 403, "private docs can only be created by a member or their own agent")
			return "", owner, project, false
		}
		owner = viewer
	}
	return visibility, owner, project, true
}

func (h *Handler) visibleDocProjects(w http.ResponseWriter, r *http.Request, ws pgtype.UUID) ([]pgtype.UUID, bool) {
	rows, err := projectaccess.DocProjects(r.Context(), h.Queries, ws, docPrincipals(r, h.Queries, ws)...)
	if err != nil {
		writeError(w, 500, "failed to resolve doc projects")
		return nil, false
	}
	ids := []pgtype.UUID{}
	filter := r.URL.Query().Get("project_id")
	for _, p := range rows {
		if filter != "" && filter != uuidToString(p) {
			continue
		}
		ids = append(ids, p)
	}
	return ids, true
}

// Project task access must be checked even when the workspace has no private projects.
func (h *Handler) canReadDocTask(r *http.Request, ws pgtype.UUID, task db.AgentTaskQueue) bool {
	if !task.DocID.Valid {
		return true
	}
	doc, err := h.Queries.GetDoc(r.Context(), db.GetDocParams{ID: task.DocID, WorkspaceID: ws})
	if err != nil {
		return errors.Is(err, pgx.ErrNoRows) && task.OriginatorUserID.Valid && uuidToString(task.OriginatorUserID) == requestUserID(r)
	}
	return h.canReadScopedDoc(r, ws, doc.Visibility, doc.OwnerID, doc.ProjectID)
}
