package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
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
