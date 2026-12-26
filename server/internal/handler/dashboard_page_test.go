package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestDashboardPageSaveAndRead(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	clean := func() {
		dbfx.Exec(t, `DELETE FROM dashboard_page WHERE workspace_id = $1`, testWorkspaceID)
		dbfx.Exec(t, `DELETE FROM metric_point WHERE workspace_id = $1 AND scope_id = 'rc661'`, testWorkspaceID)
	}
	clean()
	t.Cleanup(clean)
	dbfx.Exec(t, `INSERT INTO metric_point (workspace_id, metric, scope_type, scope_id, at, value, source)
		VALUES ($1, 'usd_per_merged_pr', 'maker', 'rc661', $2, 4.5, 'v2-scorecard')`, testWorkspaceID, time.Now().Format(time.DateOnly))

	put := func(source string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		testHandler.PutDashboardPage(w, newRequest("PUT", "/api/dashboard/page", map[string]string{"source": source}))
		return w
	}
	read := func() DashboardPageResponse {
		w := httptest.NewRecorder()
		testHandler.GetDashboardPage(w, newRequest("GET", "/api/dashboard/page", nil))
		var page DashboardPageResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("read: %d %s", w.Code, w.Body.String())
		}
		return page
	}
	if page := read(); string(page.Surface) != "null" || page.UpdatedAt != nil {
		t.Fatalf("empty workspace: %+v", page)
	}
	good := `root = Column([Number("Cost", "delivery.usd_per_merged_pr"), Status("Pace", "sub2api.quota_pace_7d")])`
	if w := put(good); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	for name, source := range map[string]string{
		"unknown query":     `root = Column([Number("x", "delivery.nope")])`,
		"unknown component": `root = Column([Html("x", "delivery.merged_prs")])`,
	} {
		if w := put(source); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "unknown") {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	page := read()
	if page.Source != good {
		t.Fatalf("a refused save must keep the page: %q", page.Source)
	}
	found := false
	for _, p := range page.Queries["delivery.usd_per_merged_pr"].Points {
		found = found || p.Series == "rc661" && p.Value != nil && *p.Value == 4.5 && p.UpdatedAt != nil
	}
	if !found {
		t.Fatalf("live number with its age missing: %+v", page.Queries)
	}
	// No Sub2API team account: "not connected", never a number.
	if got := page.Queries["sub2api.quota_pace_7d"]; got.Status != "not_connected" || len(got.Points) != 0 {
		t.Fatalf("quota card = %+v", got)
	}

	// A member who cannot see every project may neither save nor read the data.
	outsider := dbfx.User(t, "rc661-outsider", "rc661-outsider@example.com")
	dbfx.Member(t, testWorkspaceID, outsider, "member")
	dbfx.Project(t, "rc661 private", testutil.Cols{"visibility": "private"})
	w := httptest.NewRecorder()
	testHandler.PutDashboardPage(w, newRequestAs(outsider, "PUT", "/api/dashboard/page", map[string]string{"source": good}))
	if w.Code != http.StatusForbidden {
		t.Fatalf("outsider save: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	testHandler.GetDashboardPage(w, newRequestAs(outsider, "GET", "/api/dashboard/page", nil))
	if !strings.Contains(w.Body.String(), `"no_access"`) || strings.Contains(w.Body.String(), "rc661\",") {
		t.Fatalf("outsider read: %d %s", w.Code, w.Body.String())
	}
}
