package handler

import (
	"encoding/base64"
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/plugincontract"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

type pluginIssueCursor struct {
	Version int32 `json:"version"`
	Number  int32 `json:"number"`
}

func encodePluginIssueCursor(number int32) string {
	raw, _ := json.Marshal(pluginIssueCursor{Version: 1, Number: number})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodePluginIssueCursor(w http.ResponseWriter, r *http.Request, value string) (int32, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		publicapiv1.WriteProblem(w, r, http.StatusBadRequest, "invalid_cursor", "cursor is malformed")
		return 0, false
	}
	var cursor pluginIssueCursor
	if err := json.Unmarshal(raw, &cursor); err != nil || cursor.Version != 1 || cursor.Number < 1 {
		publicapiv1.WriteProblem(w, r, http.StatusBadRequest, "invalid_cursor", "cursor is malformed")
		return 0, false
	}
	return cursor.Number, true
}

// ListPluginIssues — GET /v1/issues
func (h *Handler) ListPluginIssues(w http.ResponseWriter, r *http.Request) {
	caller, actor, ok := h.pluginCaller(w, r, plugincontract.ScopeIssuesRead)
	if !ok {
		return
	}

	query := r.URL.Query()
	params := db.ListPluginActionIssuesParams{
		WorkspaceID: caller.WorkspaceID,
		IssueScope:  caller.IssueScope,
	}
	if value := strings.TrimSpace(query.Get("status")); value != "" {
		params.Status = pgtype.Text{String: value, Valid: true}
	}
	if value := strings.TrimSpace(query.Get("status_category")); value != "" {
		category, valid := issuestatus.ParseCategory(value)
		if !valid {
			publicapiv1.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "status_category is invalid")
			return
		}
		// Expand to concrete status keys rather than filtering through the
		// catalog join: built-in statuses are valid in workspaces whose
		// catalog seed has not landed, and the key-set predicate keeps the
		// (workspace_id, status) index usable. Same pattern as the issue
		// list endpoints. (MUL-6243)
		keys, err := issuestatus.ExpandCategories(r.Context(), h.Queries, caller.WorkspaceID, []string{category})
		if err != nil {
			publicapiv1.WriteProblem(w, r, http.StatusInternalServerError, "internal_error", "failed to resolve status categories")
			return
		}
		params.StatusKeys = keys
	}
	for _, filter := range []struct {
		name   string
		target *pgtype.UUID
	}{
		{"project_id", &params.ProjectID},
		{"assignee_id", &params.AssigneeID},
	} {
		value := strings.TrimSpace(query.Get(filter.name))
		if value == "" {
			continue
		}
		parsed, err := util.ParseUUID(value)
		if err != nil {
			publicapiv1.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", filter.name+" must be a valid UUID")
			return
		}
		*filter.target = parsed
	}
	if value := strings.TrimSpace(query.Get("has_active_tasks")); value != "" {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			publicapiv1.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "has_active_tasks must be a boolean")
			return
		}
		params.HasActiveTasks = pgtype.Bool{Bool: parsed, Valid: true}
	}
	limit := int32(publicapiv1.DefaultPageSize)
	if value := strings.TrimSpace(query.Get("limit")); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 32)
		if err != nil || parsed < 1 || parsed > publicapiv1.MaxPageSize {
			publicapiv1.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 200")
			return
		}
		limit = int32(parsed)
	}
	if value := strings.TrimSpace(query.Get("cursor")); value != "" {
		number, ok := decodePluginIssueCursor(w, r, value)
		if !ok {
			return
		}
		params.CursorNumber = pgtype.Int4{Int32: number, Valid: true}
	}
	hidden, err := h.pluginHiddenProjects(r, caller, actor)
	if err != nil {
		publicapiv1.WriteProblem(w, r, 500, "internal_error", "failed to resolve visibility")
		return
	}
	params.HiddenProjectIds = hidden
	params.Limit = limit + 1

	rows, err := h.Queries.ListPluginActionIssues(r.Context(), params)
	if err != nil {
		publicapiv1.WriteProblem(w, r, http.StatusInternalServerError, "internal_error", "failed to list issues")
		return
	}
	hasMore := int32(len(rows)) > limit
	if hasMore {
		rows = rows[:int(limit)]
	}
	payload := make([]publicapiv1.Issue, 0, len(rows))
	for _, row := range rows {
		item := h.pluginIssuePayload(r, caller, row.Issue)
		item.ActiveTaskCount = row.ActiveTaskCount
		item.StatusCategory = issuestatus.WireCategory(row.Issue.Status, row.StatusCategory.String)
		payload = append(payload, item)
	}
	var total int64
	if len(rows) > 0 {
		total = rows[0].Total
	} else {
		params.CursorNumber = pgtype.Int4{}
		params.Limit = 1
		first, err := h.Queries.ListPluginActionIssues(r.Context(), params)
		if err != nil {
			publicapiv1.WriteProblem(w, r, 500, "internal_error", "failed to count issues")
			return
		}
		if len(first) > 0 {
			total = first[0].Total
		}
	}

	response := publicapiv1.IssueListResponse{Issues: payload, Total: total}
	if hasMore && len(rows) > 0 {
		response.NextCursor = encodePluginIssueCursor(rows[len(rows)-1].Issue.Number)
	}
	writeJSON(w, http.StatusOK, response)
}

func (h *Handler) pluginHiddenProjects(r *http.Request, caller service.PluginActionCaller, actor pluginActor) ([]pgtype.UUID, error) {
	if actor.isMember() {
		hidden, err := projectaccess.ForMember(r.Context(), h.Queries, actor.Member)
		return hidden.Param(), err
	}
	ids, err := h.Queries.ListPrivateProjectIDs(r.Context(), caller.WorkspaceID)
	hidden := make([]pgtype.UUID, 0, len(ids))
	for _, id := range ids {
		if r.Method != http.MethodGet || !slices.Contains(caller.Scopes, "projects:read:"+uuidToString(id)) {
			hidden = append(hidden, id)
		}
	}
	return hidden, err
}

// Docs callbacks are refused: an issue grant never implies workspace Docs access.
func (h *Handler) GetPluginDoc(w http.ResponseWriter, r *http.Request) { h.ListPluginDocs(w, r) }
func (h *Handler) ListPluginDocs(w http.ResponseWriter, r *http.Request) {
	caller, actor, ok := h.pluginCaller(w, r, plugincontract.ScopeDocsRead)
	if !ok {
		return
	}
	if actor.Callback {
		publicapiv1.WriteProblem(w, r, 403, "scope_denied", "issue callbacks cannot read Docs")
		return
	}
	params := db.ListPluginActionDocsParams{WorkspaceID: caller.WorkspaceID, GrantedDocIds: []pgtype.UUID{}, Limit: publicapiv1.DefaultPageSize + 1}
	params.ProjectIds = []pgtype.UUID{}
	if actor.isMember() {
		projects, err := h.Queries.ListProjects(r.Context(), db.ListProjectsParams{WorkspaceID: caller.WorkspaceID, IncludeArchived: true})
		if err != nil {
			publicapiv1.WriteProblem(w, r, 500, "internal_error", "failed to resolve doc projects")
			return
		}
		for _, p := range projects {
			allowed, err := projectaccess.DocMayRead(r.Context(), h.Queries, db.Doc{WorkspaceID: caller.WorkspaceID, Visibility: "project", ProjectID: p.ID}, actor.Member.UserID, actor.Member.UserID)
			if err != nil {
				publicapiv1.WriteProblem(w, r, 500, "internal_error", "failed to resolve doc access")
				return
			}
			if allowed {
				params.ProjectIds = append(params.ProjectIds, p.ID)
			}
		}
	}
	if actor.isMember() {
		params.OwnerID = actor.Member.UserID
	}
	if !actor.isMember() {
		for _, scope := range caller.Scopes {
			if raw, ok := strings.CutPrefix(scope, "docs:read:"); ok {
				if id, err := util.ParseUUID(raw); err == nil {
					params.GrantedDocIds = append(params.GrantedDocIds, id)
				}
			}
		}
	}
	for _, filter := range []struct {
		name, value string
		target      *pgtype.UUID
	}{
		{"cursor", r.URL.Query().Get("cursor"), &params.CursorID}, {"doc_id", chi.URLParam(r, "doc_id"), &params.DocID},
	} {
		if filter.value != "" {
			id, err := util.ParseUUID(filter.value)
			if err != nil {
				publicapiv1.WriteProblem(w, r, 400, "invalid_request", filter.name+" must be a UUID")
				return
			}
			*filter.target = id
		}
	}
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || limit < 1 || limit > publicapiv1.MaxPageSize {
			publicapiv1.WriteProblem(w, r, 400, "invalid_request", "limit must be between 1 and 200")
			return
		}
		params.Limit = int32(limit) + 1
	}
	rows, err := h.Queries.ListPluginActionDocs(r.Context(), params)
	if err != nil {
		publicapiv1.WriteProblem(w, r, 500, "internal_error", "failed to list Docs")
		return
	}
	if params.DocID.Valid {
		if len(rows) == 0 {
			publicapiv1.WriteProblem(w, r, 404, "not_found", "Doc not found")
			return
		}
		writeJSON(w, 200, DocResponse{DocSummaryResponse: docToSummary(rows[0].Doc), Content: rows[0].Doc.Content})
		return
	}
	total := int64(0)
	if len(rows) > 0 {
		total = rows[0].Total
	} else {
		params.CursorID = pgtype.UUID{}
		params.Limit = 1
		first, err := h.Queries.ListPluginActionDocs(r.Context(), params)
		if err != nil {
			publicapiv1.WriteProblem(w, r, 500, "internal_error", "failed to count Docs")
			return
		}
		if len(first) > 0 {
			total = first[0].Total
		}
	}
	next := ""
	limit := int(params.Limit) - 1
	// params is reset only on an empty page.
	if len(rows) > limit && len(rows) > 0 {
		rows = rows[:limit]
		next = uuidToString(rows[len(rows)-1].Doc.ID)
	}
	docs := make([]DocSummaryResponse, 0, len(rows))
	for _, row := range rows {
		docs = append(docs, docToSummary(row.Doc))
	}
	writeJSON(w, 200, map[string]any{"docs": docs, "total": total, "next_cursor": next})
}
