package handler

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/plugincontract"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

// DashboardMetricPoint is one daily delivery metric (RC-663). A null Value
// means "no data"; it is never a stand-in for zero.
type DashboardMetricPoint struct {
	Metric    string   `json:"metric"`
	ScopeType string   `json:"scope_type"`
	ScopeID   string   `json:"scope_id"`
	At        string   `json:"at"`
	Value     *float64 `json:"value"`
	Source    string   `json:"source"`
	UpdatedAt *string  `json:"updated_at,omitempty"`
}

// GetDashboardMetrics lists the stored points between ?since and ?until
// (YYYY-MM-DD, ICT days, inclusive; default: the last 30 days). The points are
// workspace totals that include private projects, so a member who cannot see
// every project gets none. Scopes other than delivery totals (connector usage
// and quota) go to human owners and admins only.
func (h *Handler) GetDashboardMetrics(w http.ResponseWriter, r *http.Request) {
	workspaceID := h.resolveWorkspaceID(r)
	member, ok := h.workspaceMember(w, r, workspaceID)
	if !ok {
		return
	}
	hidden, ok := h.requestHiddenProjects(w, r, workspaceID)
	if !ok {
		return
	}
	now := time.Now().UTC()
	bounds := map[string]time.Time{"since": now.AddDate(0, 0, -30), "until": now.AddDate(0, 0, 1)}
	for name := range bounds {
		if raw := r.URL.Query().Get(name); raw != "" {
			day, err := time.Parse(time.DateOnly, raw)
			if err != nil {
				writeError(w, http.StatusBadRequest, name+" must be YYYY-MM-DD")
				return
			}
			bounds[name] = day
		}
	}
	resp := []DashboardMetricPoint{}
	if !hidden.Empty() {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	// An agent run acts as its owner; app data reaches it through Apps grants only.
	actor, _ := h.resolveActor(r, requestUserID(r), workspaceID)
	params := db.ListMetricPointsParams{WorkspaceID: parseUUID(workspaceID),
		AllScopes: actor == "member" && roleAllowed(member.Role, "owner", "admin")}
	params.Since.Time, params.Since.Valid = bounds["since"], true
	params.Until.Time, params.Until.Valid = bounds["until"], true
	rows, err := h.Queries.ListMetricPoints(r.Context(), params)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list metrics")
		return
	}
	for _, row := range rows {
		resp = append(resp, dashboardMetricPoint(row))
	}
	writeJSON(w, http.StatusOK, resp)
}

func dashboardMetricPoint(row db.ListMetricPointsRow) DashboardMetricPoint {
	point := DashboardMetricPoint{Metric: row.Metric, ScopeType: row.ScopeType, ScopeID: row.ScopeID,
		At: row.At.Time.Format(time.DateOnly), Source: row.Source, UpdatedAt: timestampToPtr(row.UpdatedAt)}
	if row.Value.Valid {
		point.Value = &row.Value.Float64
	}
	return point
}

func canReadDashboardQuota(r *http.Request, role string) bool {
	return !isMachineCredentialActor(r) && capability.Can(role, capability.AppConnectionManage, capability.Resource{Visible: true})
}

func (h *Handler) dashboardPluginViewer(w http.ResponseWriter, r *http.Request) (service.PluginActionCaller, pluginActor, bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !middleware.IsLoginSession(r.Context()) {
		publicapiv1.WriteProblem(w, r, http.StatusForbidden, "member_required", "metrics require a signed-in viewer")
		return service.PluginActionCaller{}, pluginActor{}, false
	}
	return h.pluginCaller(w, r, plugincontract.ScopeMetricsRead)
}

// GetPluginMetric serves a closed list of stored queries through the browser bridge.
func (h *Handler) GetPluginMetric(w http.ResponseWriter, r *http.Request) {
	caller, actor, ok := h.dashboardPluginViewer(w, r)
	if !ok {
		return
	}

	name := chi.URLParam(r, "name")
	scope, source := "maker", ""
	switch name {
	case "usd_per_merged_pr", "runs_per_merged_pr", "hours_start_to_merge", "wasted_usd_pct", "reverted_or_reopened_pct":
	case "sub2api_quota_used_percent_5h", "sub2api_quota_used_percent_7d", "sub2api_quota_pace_5h", "sub2api_quota_pace_7d":
		scope, source = "sub2api_account", "sub2api.get_account_quota"
	default:
		publicapiv1.WriteProblem(w, r, http.StatusNotFound, "", "unknown metric query")
		return
	}

	hidden, err := projectaccess.ForMember(r.Context(), h.Queries, actor.Member)
	if err != nil {
		publicapiv1.WriteProblem(w, r, http.StatusInternalServerError, "", "failed to verify project access")
		return
	}
	connector := source != ""
	if !hidden.Empty() || (connector && !canReadDashboardQuota(r, actor.Member.Role)) {
		publicapiv1.WriteProblem(w, r, http.StatusForbidden, "", "metric query is unavailable to this viewer")
		return
	}
	if (name == "sub2api_quota_pace_5h" || name == "sub2api_quota_pace_7d") &&
		(h.ConnectedApps == nil || !h.ConnectedApps.TeamConnected(r.Context(), caller.WorkspaceID, "sub2api")) {
		publicapiv1.WriteProblem(w, r, http.StatusConflict, "not_connected", "Sub2API is not connected")
		return
	}

	today := time.Now().UTC().Add(7 * time.Hour)
	rows, err := h.Queries.ListMetricPoints(r.Context(), db.ListMetricPointsParams{
		WorkspaceID: caller.WorkspaceID, AllScopes: connector,
		Since: pgtype.Date{Time: today.AddDate(0, 0, -29), Valid: true}, Until: pgtype.Date{Time: today, Valid: true},
	})
	if err != nil {
		publicapiv1.WriteProblem(w, r, http.StatusInternalServerError, "", "failed to list metrics")
		return
	}
	points := []DashboardMetricPoint{}
	for _, row := range rows {
		if row.Metric == name && row.ScopeType == scope && (source == "" || row.Source == source) {
			points = append(points, dashboardMetricPoint(row))
		}
	}
	writeJSON(w, http.StatusOK, points)
}
