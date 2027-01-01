package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestDashboardPageSaveAndRead(t *testing.T) {
	t.Cleanup(func() {
		dbfx.Exec(t, "DELETE FROM dashboard_spec WHERE workspace_id = $1", testWorkspaceID)
	})
	other := dbfx.Workspace(t, "Other dashboard", "rc661-other")
	keep := "INSERT INTO dashboard_spec (workspace_id, page, source, surface, updated_by) VALUES ($1, $2, 'keep', '{}', $3)"
	dbfx.Exec(t, keep, testWorkspaceID, nil, testUserID)
	dbfx.Exec(t, keep, other, "workspace", testUserID)
	t.Cleanup(func() {
		dbfx.Exec(t, "DELETE FROM dashboard_spec WHERE workspace_id = $1", other)
	})

	dashboard := chi.NewRouter()
	dashboard.Route("/api/dashboard", func(r chi.Router) {
		testHandler.MountDashboardRoutes(r)
		r.Put("/page", testHandler.PutDashboardPage)
	})
	pagePath := "/api/dashboard/page"
	good := `root = Column([Number("Cost", "delivery.usd_per_merged_pr"), Bar("Merged PRs", "delivery.merged_prs"), Status("Pace", "sub2api.quota_pace_7d")])`
	put := func(r *http.Request, code int) dashboardPage {
		t.Helper()
		w := httptest.NewRecorder()
		dashboard.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("save: got %d, want %d: %s", w.Code, code, w.Body)
		}
		var page dashboardPage
		if code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("bad save response: %s", w.Body)
		}
		return page
	}
	save := func(user, source string) *http.Request {
		return newRequestAs(user, http.MethodPut, pagePath, map[string]string{"source": source})
	}
	first := put(save(testUserID, good), http.StatusOK)
	second := put(save(testUserID, good), http.StatusOK)
	if first.ID == "" || first.ID != second.ID || second.UpdatedAt == nil {
		t.Fatalf("save must update the same spec: first=%+v second=%+v", first, second)
	}
	put(save(testUserID, `root = Column([Number("x", "delivery.unknown")])`), http.StatusBadRequest)
	put(save(testUserID, `root = Column([Html("x", "delivery.usd_per_merged_pr")])`), http.StatusBadRequest)

	member := createPlainMember(t, "rc661-viewer@multica.test")
	put(save(member, good), http.StatusForbidden)
	task := save(testUserID, good)
	task.Header.Set("X-Actor-Source", "task_token")
	task.Header.Set("X-Agent-ID", "00000000-0000-0000-0000-000000000661")
	put(task, http.StatusForbidden)

	w := httptest.NewRecorder()
	dashboard.ServeHTTP(w, newRequest(http.MethodGet, pagePath, nil))
	var stored dashboardPage
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &stored) != nil || stored.Source != good {
		t.Fatalf("refused saves changed the page: %d %s", w.Code, w.Body)
	}
	var kept int
	if err := testPool.QueryRow(t.Context(), "SELECT count(*) FROM dashboard_spec WHERE source = 'keep' AND workspace_id IN ($1, $2)", testWorkspaceID, other).Scan(&kept); err != nil || kept != 2 {
		t.Fatalf("saving the page changed another spec: kept=%d err=%v", kept, err)
	}

	installation := installPluginForAction(t, []string{"metrics:read"})
	read := func(user string, session bool, code int) string {
		t.Helper()
		r := pluginActionRequest(http.MethodGet, "/api/plugin-bridge/v1/metrics/dashboard", installation, nil, nil)
		r.Header.Set("X-User-ID", user)
		r.Header.Set("X-Workspace-ID", other)
		if session {
			r = r.WithContext(middleware.WithLoginSession(r.Context()))
		}
		w := httptest.NewRecorder()
		testHandler.GetPluginDashboardPage(w, r)
		if w.Code != code {
			t.Fatalf("plugin read: got %d, want %d: %s", w.Code, code, w.Body)
		}
		return w.Body.String()
	}
	read(testUserID, false, http.StatusForbidden)
	ownerView := read(testUserID, true, http.StatusOK)
	memberView := read(member, true, http.StatusOK)
	if !strings.Contains(ownerView, "quota_pace_7d") || strings.Contains(ownerView, `"source"`) ||
		!strings.Contains(memberView, "usd_per_merged_pr") || strings.Contains(memberView, "quota_pace_7d") {
		t.Fatalf("unexpected plugin views: owner=%s member=%s", ownerView, memberView)
	}
	today := time.Now().In(time.FixedZone("ICT", 7*60*60)).Format(time.DateOnly)
	dbfx.Cleanup(t, "DELETE FROM metric_point WHERE workspace_id = $1 AND scope_id = 'rc661-merged'", testWorkspaceID)
	dbfx.Exec(t, `INSERT INTO metric_point (workspace_id, metric, scope_type, scope_id, at, value, source)
        VALUES ($1, 'merged_prs', 'maker', 'rc661-merged', $2, 4, 'v2-scorecard')`, testWorkspaceID, today)
	metric := pluginActionRequest(http.MethodGet, "/api/plugin-bridge/v1/metrics/merged_prs", installation, nil, map[string]string{"name": "merged_prs"})
	metric.Header.Set("X-User-ID", member)
	metric = metric.WithContext(middleware.WithLoginSession(metric.Context()))
	response := httptest.NewRecorder()
	testHandler.GetPluginMetric(response, metric)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), today) ||
		!strings.Contains(response.Body.String(), `"value":4,"source":"v2-scorecard"`) {
		t.Fatalf("dated merged PR series: %d %s", response.Code, response.Body)
	}
	dbfx.Project(t, "Private dashboard project", testutil.Cols{"visibility": "private"})
	put(save(member, `root = Column([Number("Cost", "delivery.usd_per_merged_pr")])`), http.StatusForbidden)
	if got := read(member, true, http.StatusOK); !strings.Contains(got, `"surface":null`) {
		t.Fatalf("restricted viewer received a dashboard: %s", got)
	}
	installation = installPluginForAction(t, []string{"issues:read"})
	read(testUserID, true, http.StatusForbidden)
}
