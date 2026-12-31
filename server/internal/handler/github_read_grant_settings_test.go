package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
)

func TestGitHubReadGrantGenericSettings(t *testing.T) {
	wsID := dbfx.Workspace(t, "Protected GitHub read grant", "test-protected-github-grant")
	dbfx.Member(t, wsID, testUserID, "owner")
	dbfx.Exec(t, `UPDATE workspace SET settings = '{"provider_limits":{"enabled":true},"github_read_grants":{"revision":1,"enabled":true}}' WHERE id=$1`, wsID)

	patch := func(body map[string]any) int {
		r := withURLParam(newRequest(http.MethodPatch, "/api/workspaces/"+wsID, body), "id", wsID)
		w := httptest.NewRecorder()
		testHandler.UpdateWorkspace(w, r)
		return w.Code
	}
	if status := patch(map[string]any{"settings": map[string]any{"github_read_grants": nil}}); status != http.StatusForbidden {
		t.Errorf("generic policy change: HTTP %d, want 403", status)
	}
	if status := patch(map[string]any{
		"settings": map[string]any{
			"github_pr_sidebar_enabled": false,
			"transition_evidence_gate":  map[string]any{"acceptance_statuses": []string{"done"}},
		},
		"transition_evidence_gate":       map[string]any{"enabled": true, "repository": "example/repo"},
		"runtime_capacity_spill_observe": false,
		"runtime_capacity_spill_enabled": true,
	}); status != http.StatusOK {
		t.Fatalf("unrelated settings: HTTP %d, want 200", status)
	}
	ws, err := testHandler.Queries.GetWorkspace(t.Context(), parseUUID(wsID))
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]json.RawMessage
	var limits, grant struct{ Enabled bool }
	if err := json.Unmarshal(ws.Settings, &settings); err != nil ||
		json.Unmarshal(settings["github_read_grants"], &grant) != nil || !grant.Enabled ||
		json.Unmarshal(settings["provider_limits"], &limits) != nil || !limits.Enabled ||
		string(settings["github_pr_sidebar_enabled"]) != "false" {
		t.Fatal("generic settings update must preserve the grant and provider limits alongside the other edit")
	}
	var gate struct {
		Enabled            bool     `json:"enabled"`
		Repository         string   `json:"repository"`
		AcceptanceStatuses []string `json:"acceptance_statuses"`
	}
	if err := json.Unmarshal(settings["transition_evidence_gate"], &gate); err != nil ||
		!gate.Enabled || gate.Repository != "example/repo" ||
		len(gate.AcceptanceStatuses) != 1 || gate.AcceptanceStatuses[0] != "done" ||
		string(settings["runtime_capacity_spill_enabled"]) != "true" ||
		string(settings["runtime_capacity_spill_observe"]) != "false" {
		t.Fatalf("generic settings update lost a targeted patch: %s", ws.Settings)
	}
}

func TestGitHubReadGrantOwnerCAS(t *testing.T) {
	wsID := dbfx.Workspace(t, "CAS GitHub read grant", "test-cas-github-grant")
	dbfx.Member(t, wsID, testUserID, "owner")
	admin := dbfx.User(t, "Grant admin", "rc1184-admin@example.invalid")
	dbfx.Member(t, wsID, admin, "admin")
	path := "/api/workspaces/" + wsID + "/github/read-grants"
	update := RequireLoginSession(http.HandlerFunc(testHandler.UpdateWorkspaceGitHubReadGrants))
	get := RequireLoginSession(http.HandlerFunc(testHandler.GetWorkspaceGitHubReadGrants))

	call := func(handler http.Handler, method, user string, signedIn bool, body any) *httptest.ResponseRecorder {
		r := withURLParam(newRequest(method, path, body), "id", wsID)
		r.Header.Set("X-User-ID", user)
		if signedIn {
			r = r.WithContext(middleware.WithLoginSession(r.Context()))
		} else {
			r.Header.Set("X-Actor-Source", "task_token")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	first := map[string]any{"base_revision": 0, "enabled": true}
	for _, tc := range []struct {
		user  string
		login bool
		body  any
		want  int
	}{
		{testUserID, false, first, http.StatusForbidden},
		{admin, true, first, http.StatusForbidden},
		{testUserID, true, map[string]any{"enabled": true}, http.StatusBadRequest},
		{testUserID, true, first, http.StatusOK},
		{testUserID, true, first, http.StatusConflict},
		{testUserID, true, map[string]any{"base_revision": 1, "enabled": false}, http.StatusOK},
	} {
		if w := call(update, http.MethodPut, tc.user, tc.login, tc.body); w.Code != tc.want {
			t.Fatalf("policy PUT HTTP %d, want %d", w.Code, tc.want)
		}
	}

	w := call(get, http.MethodGet, testUserID, true, nil)
	var saved githubReadPolicy
	if err := json.Unmarshal(w.Body.Bytes(), &saved); w.Code != http.StatusOK || err != nil || saved.Enabled || saved.Revision != 2 {
		t.Fatalf("saved policy HTTP %d, enabled %v, revision %d", w.Code, saved.Enabled, saved.Revision)
	}
}
