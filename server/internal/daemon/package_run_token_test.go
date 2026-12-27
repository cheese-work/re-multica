package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPackageRunTokenBindsLocalRun(t *testing.T) {
	var seen map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/daemon/workspaces/ws-package/github/repo-token" {
			t.Errorf("wrong endpoint")
		}
		json.NewDecoder(r.Body).Decode(&seen)
		json.NewEncoder(w).Encode(GitHubRepoTokenResponse{Managed: true, Token: "synthetic", Attestation: "proof", ExpiresAt: "2030-01-02T03:04:05Z"})
	}))
	defer server.Close()
	d := newTestDaemonForHealth(t, server.URL)
	d.registerActiveRepoCheckoutTask("run-token", activeRepoCheckoutTask{WorkspaceID: "ws-package", TaskID: "task-package", RuntimeMode: "local", RuntimeOwnerID: "u1", InitiatorID: "u1"})
	call := func(token, body string, want int) {
		r := httptest.NewRequest("POST", "/repo/package-token", bytes.NewBufferString(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		d.packageRunTokenHandler()(w, r)
		if w.Code != want {
			t.Fatalf("status %d want %d: %s", w.Code, want, w.Body.String())
		}
		if want == 200 && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cacheable credential")
		}
	}
	body := `{"repo_url":"https://github.com/tevo-studio/allowed"}`
	call("run-token", body, 200)
	if seen["purpose"] != "package-run" || seen["task_id"] != "task-package" || len(seen) != 3 {
		t.Fatalf("request not bound to run: %v", seen)
	}
	call("run-token", `{"repo_url":"url","task_id":"other"}`, 400)
	call("run-token", `{"repo_url":"url","permissions":{"contents":"write"}}`, 400)
	d.clearActiveRepoCheckoutTask("run-token")
	call("run-token", body, 401)
}

// A rolling upgrade or rollback can ignore purpose and return a write token.
func TestPackageRunTokenRefusesUnattestedServer(t *testing.T) {
	for _, response := range []GitHubRepoTokenResponse{
		{Managed: true, Token: "synthetic-write-token"},
		{Managed: true, Token: "synthetic-write-token", ExpiresAt: "2030-01-02T03:04:05Z"},
		{Managed: true, Token: "synthetic-write-token", Attestation: "proof"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(response) }))
		d := newTestDaemonForHealth(t, server.URL)
		d.registerActiveRepoCheckoutTask("run-token", activeRepoCheckoutTask{WorkspaceID: "ws-package", TaskID: "task-package", RuntimeMode: "local", RuntimeOwnerID: "u1", InitiatorID: "u1"})
		r := httptest.NewRequest("POST", "/repo/package-token", strings.NewReader(`{"repo_url":"https://github.com/tevo-studio/allowed"}`))
		r.Header.Set("Authorization", "Bearer run-token")
		w := httptest.NewRecorder()
		d.packageRunTokenHandler()(w, r)
		server.Close()
		if w.Code != 502 || strings.Contains(w.Body.String(), "synthetic-write-token") {
			t.Fatalf("unattested server response leaked or accepted (status %d)", w.Code)
		}
	}
}
