package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestDashboardSavePreservesLastAcceptedSpec(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	dbfx.Cleanup(t, "DELETE FROM dashboard_spec WHERE workspace_id = $1", testWorkspaceID)
	member := createPlainMember(t, "dashboard-reader@multica.test")
	const path = "/api/dashboard/page"
	put := func(user, program string, want int) savedDashboard {
		t.Helper()
		body := map[string]string{"source": program}
		req := newRequest("PUT", path, body)
		if user != "" {
			req = newRequestAs(user, "PUT", path, body)
		}
		w := httptest.NewRecorder()
		testHandler.PutDashboardPage(w, req)
		if w.Code != want {
			t.Fatalf("save returned %d, want %d: %s", w.Code, want, w.Body)
		}
		var page savedDashboard
		if want == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("invalid save response: %s", w.Body)
		}
		return page
	}
	const source = `quota = Number("Private account pace", "sub2api.quota_pace_7d")
root = Column([Line("Delivery", "delivery.merged_prs")])`
	saved := put("", source, http.StatusOK)
	put("", `root = Column([Bar("Unknown", "delivery.unknown")])`, http.StatusBadRequest)
	put(member, `root = Column([quota])`, http.StatusBadRequest)
	put(member, source, http.StatusForbidden)

	for _, user := range []string{"", member} {
		req := newRequest("GET", path, nil)
		if user != "" {
			req = newRequestAs(user, "GET", path, nil)
		}
		response := httptest.NewRecorder()
		testHandler.GetDashboardPage(response, req)
		var got savedDashboard
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &got) != nil ||
			got.ID == "" || got.ID != saved.ID || got.Surface == nil {
			t.Fatalf("read after refused save: %d %s", response.Code, response.Body)
		}
		if user == "" && got.Source != source || user != "" && got.Source != "" {
			t.Fatalf("unexpected source visibility for reader: %s", response.Body)
		}
	}
}

func TestDashboardPageChecksViewerOnSaveAndBothReads(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	dbfx.Cleanup(t, "DELETE FROM dashboard_spec WHERE workspace_id = $1", testWorkspaceID)
	member := createPlainMember(t, "dashboard-scope@multica.test")
	install := installPluginForAction(t, []string{"metrics:read"})
	const page = "/api/dashboard/page"
	const bridge = "/api/plugin-bridge/v1/metrics/dashboard"
	source := map[string]string{"source": `root = Column([Number("Delivery", "delivery.merged_prs"), Status("Private pace", "sub2api.quota_pace_7d")])`}
	delivery := map[string]string{"source": `root = Column([Number("Replacement", "delivery.merged_prs")])`}
	save := func(user string, body map[string]string, status int) {
		t.Helper()
		w := httptest.NewRecorder()
		testHandler.PutDashboardPage(w, newRequestAs(user, http.MethodPut, page, body))
		if w.Code != status {
			t.Fatalf("save = %d, want %d: %s", w.Code, status, w.Body)
		}
	}
	read := func(user string, plugin bool) savedDashboard {
		t.Helper()
		w := httptest.NewRecorder()
		if plugin {
			req := pluginActionRequest(http.MethodGet, bridge, install, nil, nil)
			req.Header.Set("X-User-ID", user)
			testHandler.GetPluginDashboardPage(w, req.WithContext(middleware.WithLoginSession(req.Context())))
		} else {
			testHandler.GetDashboardPage(w, newRequestAs(user, http.MethodGet, page, nil))
		}
		var result savedDashboard
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("read = %d: %s", w.Code, w.Body)
		}
		return result
	}
	assertCards := func(got savedDashboard, titles ...string) {
		t.Helper()
		if got.Surface == nil || len(got.Surface.CreateSurface.Components) != len(titles)+1 {
			t.Fatalf("expected cards %v, got %+v", titles, got.Surface)
		}
		cards := got.Surface.CreateSurface.Components
		if len(cards[0].Children) != len(titles) {
			t.Fatalf("incorrect root references: %+v", cards[0])
		}
		for i, title := range titles {
			if cards[i+1].Title != title || cards[0].Children[i] != cards[i+1].ID {
				t.Fatalf("incorrect cards or references: %+v", cards)
			}
		}
	}
	save(testUserID, source, http.StatusOK)
	for _, plugin := range []bool{false, true} {
		assertCards(read(testUserID, plugin), "Delivery", "Private pace")
		filtered := read(member, plugin)
		assertCards(filtered, "Delivery")
		if filtered.Source != "" {
			t.Fatal("member received the source of a quota card")
		}
	}
	private := dbfx.Project(t, "Hidden from the dashboard viewer", testutil.Cols{"visibility": "private"})
	dbfx.Exec(t, "INSERT INTO project_member (workspace_id, project_id, user_id) VALUES ($1, $2, $3)", testWorkspaceID, private, testUserID)
	save(member, delivery, http.StatusForbidden)
	for _, plugin := range []bool{false, true} {
		if got := read(member, plugin); got.Surface != nil || got.ID != "" || got.Source != "" {
			t.Fatalf("read leaked workspace dashboard to a restricted viewer: %+v", got)
		}
		assertCards(read(testUserID, plugin), "Delivery", "Private pace")
	}
}
