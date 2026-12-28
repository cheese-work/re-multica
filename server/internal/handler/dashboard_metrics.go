package handler

import (
	"net/http"
	"time"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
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
		point := DashboardMetricPoint{Metric: row.Metric, ScopeType: row.ScopeType, ScopeID: row.ScopeID,
			At: row.At.Time.Format(time.DateOnly), Source: row.Source}
		if row.Value.Valid {
			point.Value = &row.Value.Float64
		}
		resp = append(resp, point)
	}
	writeJSON(w, http.StatusOK, resp)
}
