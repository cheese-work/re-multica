package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestPluginMetricRechecksViewerAndScope(t *testing.T) {
	const delivery = "usd_per_merged_pr"
	const quota = "sub2api_quota_used_percent_5h"
	scopeID := "rc1006-test"
	dbfx.Cleanup(t, "DELETE FROM metric_point WHERE scope_id LIKE 'rc1006-test%'")
	other := dbfx.Workspace(t, "Metric other", "rc1006-other")
	today := time.Now().UTC().Add(7 * time.Hour).Format(time.DateOnly)
	for _, row := range []struct {
		workspace, metric, scope, id, source string
		value                                any
	}{
		{testWorkspaceID, delivery, "maker", scopeID, "v2-scorecard", 12.5},
		{testWorkspaceID, delivery, "maker", scopeID + "-null", "v2-scorecard", nil},
		{testWorkspaceID, delivery, "private_project", scopeID, "v2-scorecard", 99},
		{other, delivery, "maker", scopeID, "v2-scorecard", 99},
		{testWorkspaceID, quota, "sub2api_account", scopeID, "sub2api.get_account_quota", 25},
		{testWorkspaceID, quota, "sub2api_account", scopeID + "-wrong-source", "other", 99},
	} {
		dbfx.Exec(t, `INSERT INTO metric_point (workspace_id, metric, scope_type, scope_id, at, value, source)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, row.workspace, row.metric, row.scope, row.id, today, row.value, row.source)
	}

	member := createPlainMember(t, "rc1006-metrics-viewer@multica.test")
	installation := installPluginForAction(t, []string{"metrics:read"})
	read := func(userID, name string, status int, source ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := pluginActionRequest(http.MethodGet, "/api/plugin-bridge/v1/metrics/"+name, installation, nil, map[string]string{"name": name})
		req.Header.Set("X-User-ID", userID)
		req.Header.Set("X-Workspace-ID", other) // The installation decides workspace.
		if len(source) == 0 {
			req = req.WithContext(middleware.WithLoginSession(req.Context()))
		} else {
			req.Header.Set("X-Actor-Source", source[0])
		}
		w := httptest.NewRecorder()
		testHandler.GetPluginMetric(w, req)
		if w.Code != status {
			t.Fatalf("%s: got %d, want %d: %s", name, w.Code, status, w.Body.String())
		}
		return w
	}
	decode := func(w *httptest.ResponseRecorder) []DashboardMetricPoint {
		t.Helper()
		var points []DashboardMetricPoint
		if err := json.Unmarshal(w.Body.Bytes(), &points); err != nil {
			t.Fatal(err)
		}
		return points
	}
	points := decode(read(member, delivery, http.StatusOK))
	if len(points) != 2 || points[0].Value == nil || *points[0].Value != 12.5 || points[1].Value != nil {
		t.Fatalf("unexpected delivery points: %+v", points)
	}
	points = decode(read(testUserID, quota, http.StatusOK))
	if len(points) != 1 || points[0].Value == nil || *points[0].Value != 25 {
		t.Fatalf("unexpected quota points: %+v", points)
	}
	read(member, "unknown_query", http.StatusNotFound)
	read(member, quota, http.StatusForbidden)
	read(testUserID, quota, http.StatusForbidden, "task_token")
	token, err := testHandler.PluginService.IssueInstallToken(t.Context(), parseUUID(installation))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	testHandler.GetPluginMetric(w, pluginInstallTokenRequest(http.MethodGet, "/metrics/"+delivery, token, nil, map[string]string{"name": delivery}))
	if w.Code != http.StatusForbidden || pluginProblemCode(t, w) != "member_required" {
		t.Fatalf("expected viewer-only metrics: %d %s", w.Code, w.Body.String())
	}
	dbfx.Project(t, "Private after the first call", testutil.Cols{"visibility": "private"})
	read(member, delivery, http.StatusForbidden)

	installation = installPluginForAction(t, []string{"issues:read"})
	refusal := read(testUserID, delivery, http.StatusForbidden)
	if got := pluginProblemCode(t, refusal); got != "forbidden" {
		t.Fatalf("scope refusal code = %q: %s", got, refusal.Body.String())
	}
}
