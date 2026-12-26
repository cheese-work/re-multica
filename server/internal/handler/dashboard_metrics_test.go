package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDashboardMetricsKeepsNoDataNullAndWorkspaceScope(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	dbfx.Cleanup(t, `DELETE FROM metric_point WHERE scope_id LIKE 'rc663-%'`)
	insert := `INSERT INTO metric_point (workspace_id, metric, scope_type, scope_id, at, value, source)
		VALUES ($1, 'usd_per_merged_pr', 'maker', $2, $3, $4, 'v2-scorecard')`
	dbfx.Exec(t, insert, testWorkspaceID, "rc663-v2", "2001-01-02", 1.5)
	dbfx.Exec(t, insert, testWorkspaceID, "rc663-orca", "2001-01-02", nil)
	dbfx.Exec(t, insert, testWorkspaceID, "rc663-v2", "2001-01-09", 2.0)
	dbfx.Exec(t, insert, "00000000-0000-0000-0000-000000000663", "rc663-other", "2001-01-02", 9.0)

	w := httptest.NewRecorder()
	testHandler.GetDashboardMetrics(w, newRequest("GET", "/api/dashboard/metrics?since=2001-01-01&until=2001-01-03", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var points []DashboardMetricPoint
	if err := json.Unmarshal(w.Body.Bytes(), &points); err != nil {
		t.Fatal(err)
	}
	if len(points) != 2 || points[0].ScopeID != "rc663-orca" || points[0].Value != nil ||
		points[1].ScopeID != "rc663-v2" || points[1].Value == nil || *points[1].Value != 1.5 || points[1].At != "2001-01-02" {
		t.Fatalf("unexpected points: %s", w.Body.String())
	}

	bad := httptest.NewRecorder()
	testHandler.GetDashboardMetrics(bad, newRequest("GET", "/api/dashboard/metrics?since=yesterday", nil))
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("bad date: status %d", bad.Code)
	}
}

// Connector points (usage and quota of a whole service) are for workspace
// owners and admins; a scope nobody has allowed for members stays with them.
func TestDashboardMetricsKeepsConnectorPointsForOwnersAndAdmins(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	dbfx.Cleanup(t, `DELETE FROM metric_point WHERE scope_id LIKE 'rc660-%'`)
	for _, scope := range []string{"maker", "sub2api_account", "sub2api_key", "next_connector", "agent"} {
		dbfx.Exec(t, `INSERT INTO metric_point (workspace_id, metric, scope_type, scope_id, at, value, source)
			VALUES ($1, 'rc660', $2, 'rc660-' || $2, '2001-02-02', 1, 'test')`, testWorkspaceID, scope)
	}
	member := createPlainMember(t, "rc660-member@multica.test")
	admin := createPlainMember(t, "rc660-admin@multica.test")
	dbfx.Exec(t, `UPDATE member SET role = 'admin' WHERE workspace_id = $1 AND user_id = $2`, testWorkspaceID, admin)

	read := func(req *http.Request) string {
		t.Helper()
		w := httptest.NewRecorder()
		testHandler.GetDashboardMetrics(w, req)
		var points []DashboardMetricPoint
		if err := json.Unmarshal(w.Body.Bytes(), &points); w.Code != http.StatusOK || err != nil {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		var scopes []string
		for _, p := range points {
			scopes = append(scopes, p.ScopeType)
		}
		return strings.Join(scopes, ",")
	}
	const url = "/api/dashboard/metrics?since=2001-02-01&until=2001-02-03"
	const all = "maker,next_connector,sub2api_account,sub2api_key"
	// An agent run carries its owner's account, not the owner's say over apps.
	agent := newRequest("GET", url, nil)
	agent.Header.Set("X-Actor-Source", "task_token")
	agent.Header.Set("X-Agent-ID", "00000000-0000-0000-0000-000000000660")
	for name, tc := range map[string]struct {
		req  *http.Request
		want string
	}{
		"owner":             {newRequest("GET", url, nil), all},
		"admin":             {newRequestAs(admin, "GET", url, nil), all},
		"member":            {newRequestAs(member, "GET", url, nil), "maker"},
		"agent of an owner": {agent, "maker"},
	} {
		if got := read(tc.req); got != tc.want {
			t.Errorf("%s: scopes = %q, want %q", name, got, tc.want)
		}
	}
}
