package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/a2uiexpress"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// The dashboard page (RC-661): cards an agent writes in A2UI Express. A card
// binds to one of the named queries below, never to SQL or markup.

type dashboardQuery struct {
	metric, scopeType string
	// connector is the app the workspace must have connected, "" for none.
	connector string
}

var dashboardQueries = func() map[string]dashboardQuery {
	out := map[string]dashboardQuery{}
	for _, m := range []string{
		"usd_per_merged_pr", "usd_per_merged_pr_lower_bound", "runs_per_merged_pr", "hours_start_to_merge",
		"wasted_usd_pct", "reverted_or_reopened_pct", "merged_prs",
	} {
		out["delivery."+m] = dashboardQuery{metric: m, scopeType: "maker"}
	}
	for _, m := range []string{"used_5h", "used_7d", "pace_5h", "pace_7d"} {
		kind, window, _ := strings.Cut(m, "_")
		metric := "sub2api_quota_" + kind + "_" + window
		if kind == "used" {
			metric = "sub2api_quota_used_percent_" + window
		}
		out["sub2api.quota_"+m] = dashboardQuery{metric: metric, scopeType: "sub2api_account", connector: "sub2api"}
	}
	return out
}()

const dashboardPageDays = 14

type DashboardPageResponse struct {
	Source    string                        `json:"source"`
	Surface   json.RawMessage               `json:"surface"`
	UpdatedAt *string                       `json:"updated_at"`
	Queries   map[string]DashboardQueryData `json:"queries"`
}

// DashboardQueryData is one query's result. Status is "ok", "not_connected",
// "no_access" or "unknown_query"; only "ok" carries points.
type DashboardQueryData struct {
	Status string                 `json:"status"`
	Points []DashboardSeriesPoint `json:"points"`
}

// DashboardSeriesPoint is one daily value. A null Value means "no data".
type DashboardSeriesPoint struct {
	Series    string   `json:"series"`
	At        string   `json:"at"`
	Value     *float64 `json:"value"`
	UpdatedAt *string  `json:"updated_at"`
}

// PutDashboardPage compiles and stores the workspace page. It is refused whole
// when any card names an unknown component or query, or data the caller may not
// read.
func (h *Handler) PutDashboardPage(w http.ResponseWriter, r *http.Request) {
	workspaceID := h.resolveWorkspaceID(r)
	member, ok := h.workspaceMember(w, r, workspaceID)
	if !ok {
		return
	}
	hidden, ok := h.requestHiddenProjects(w, r, workspaceID)
	if !ok {
		return
	}
	var req struct {
		Source string `json:"source"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	forbidden := errors.New("you may not read the data of this query")
	surface, err := a2uiexpress.Compile(req.Source, func(name string) error {
		if _, ok := dashboardQueries[name]; !ok {
			return fmt.Errorf("unknown query %q: use one of %s", name, strings.Join(slices.Sorted(maps.Keys(dashboardQueries)), ", "))
		}
		// Every query is a workspace total that includes private projects.
		// Connector data is for owners and admins (RC-660); an agent saves
		// with the role of the member it acts for, and gets no data back.
		if !hidden.Empty() || dashboardQueries[name].connector != "" && !roleAllowed(member.Role, "owner", "admin") {
			return fmt.Errorf("%w: %s", forbidden, name)
		}
		return nil
	})
	if errors.Is(err, forbidden) {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	raw, err := json.Marshal(surface)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to encode the page")
		return
	}
	page, err := h.Queries.UpsertDashboardPage(r.Context(), db.UpsertDashboardPageParams{
		WorkspaceID: parseUUID(workspaceID), Source: req.Source, Surface: raw, UpdatedBy: member.UserID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save the page")
		return
	}
	updated := timestampToString(page.UpdatedAt)
	writeJSON(w, http.StatusOK, DashboardPageResponse{Source: page.Source, Surface: page.Surface, UpdatedAt: &updated, Queries: map[string]DashboardQueryData{}})
}

// GetDashboardPage returns the stored page and the current data of its queries,
// checked against the reader's own access. surface is null before a first save.
func (h *Handler) GetDashboardPage(w http.ResponseWriter, r *http.Request) {
	workspaceID := h.resolveWorkspaceID(r)
	member, ok := h.workspaceMember(w, r, workspaceID)
	if !ok {
		return
	}
	hidden, ok := h.requestHiddenProjects(w, r, workspaceID)
	if !ok {
		return
	}
	// As on the metrics endpoint: connector data goes to human owners and admins.
	actor, _ := h.resolveActor(r, requestUserID(r), workspaceID)
	connectorData := actor == "member" && roleAllowed(member.Role, "owner", "admin")
	resp := DashboardPageResponse{Queries: map[string]DashboardQueryData{}}
	wsUUID := parseUUID(workspaceID)
	page, err := h.Queries.GetDashboardPage(r.Context(), wsUUID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	var surface a2uiexpress.Surface
	if err != nil || json.Unmarshal(page.Surface, &surface) != nil {
		writeError(w, http.StatusInternalServerError, "failed to read the page")
		return
	}
	now := time.Now()
	rows, err := h.Queries.ListMetricPoints(r.Context(), db.ListMetricPointsParams{
		WorkspaceID: wsUUID,
		Since:       pgtype.Date{Time: now.AddDate(0, 0, -dashboardPageDays), Valid: true},
		Until:       pgtype.Date{Time: now.AddDate(0, 0, 1), Valid: true},
		AllScopes:   connectorData,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list metrics")
		return
	}
	updated := timestampToString(page.UpdatedAt)
	resp.Source, resp.Surface, resp.UpdatedAt = page.Source, page.Surface, &updated
	for _, card := range surface.CreateSurface.Components {
		if card.Query == "" {
			continue
		}
		data := DashboardQueryData{Status: "ok", Points: []DashboardSeriesPoint{}}
		q, known := dashboardQueries[card.Query]
		switch {
		case !known:
			data.Status = "unknown_query"
		case !hidden.Empty(), q.connector != "" && !connectorData:
			data.Status = "no_access"
		case q.connector != "" && (h.ConnectedApps == nil || !h.ConnectedApps.TeamConnected(r.Context(), wsUUID, q.connector)):
			data.Status = "not_connected"
		default:
			for _, row := range rows {
				if row.Metric != q.metric || row.ScopeType != q.scopeType {
					continue
				}
				point := DashboardSeriesPoint{Series: row.ScopeID, At: row.At.Time.Format(time.DateOnly), UpdatedAt: timestampToPtr(row.UpdatedAt)}
				if row.Value.Valid {
					point.Value = &row.Value.Float64
				}
				data.Points = append(data.Points, point)
			}
		}
		resp.Queries[card.Query] = data
	}
	writeJSON(w, http.StatusOK, resp)
}
