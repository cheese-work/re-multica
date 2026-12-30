package daemon

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAppScopePolicyUsesBearerBoundTask(t *testing.T) {
	const policy = `{"version":1,"repository_allowlist":{"acme":["xy002-prod-one"]}}`
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/api/daemon/workspaces/ws-1/github/app-scope-policy" ||
			r.URL.RawQuery != "task_id=task-1" || r.Header.Get("Authorization") != "Bearer daemon-fixture" {
			t.Errorf("unexpected policy relay request: %s %s", r.Method, r.URL)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, policy)
	}))
	t.Cleanup(server.Close)
	d := New(Config{ServerBaseURL: server.URL}, discardLogger())
	d.client = NewClient(server.URL)
	d.client.token = "daemon-fixture"
	d.registerActiveRepoCheckoutTask("task-fixture", activeRepoCheckoutTask{
		TaskID: "task-1", WorkspaceID: "ws-1",
	})
	request := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/repo/app-scope-policy?task_id=other-task&source=other-repo", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		d.appScopePolicyHandler(w, req)
		return w
	}
	if w := request("unknown"); w.Code != http.StatusUnauthorized || requests.Load() != 0 {
		t.Fatalf("unknown bearer reached the policy relay: %d %s", w.Code, w.Body)
	}
	if w := request("task-fixture"); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != policy || requests.Load() != 1 {
		t.Fatalf("bearer-bound policy request failed: %d %s", w.Code, w.Body)
	}
}
