package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
