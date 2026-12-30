package handler

import (
	"github.com/multica-ai/multica/server/internal/testutil"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkspaceDocPolicy(t *testing.T) {
	t.Setenv("MULTICA_DOC_POLICY_WORKSPACE", "w")
	for _, c := range []struct {
		ws, actor, scope, title string
		folder, allow           bool
	}{
		{"w", "agent", "workspace", "1. Test", true, false},
		{"w", "agent", "workspace", "[test]", true, false},
		{"w", "agent", "workspace", "RC-123", true, false},
		{"w", "agent", "workspace", strings.Repeat("ế", 61), true, false},
		{"w", "agent", "workspace", strings.Repeat("ế", 60), true, true},
		{"w", "agent", "workspace", "Standing Approvals" + strings.Repeat("x", 61), true, true},
		{"w", "agent", "workspace", "Prod-1 · Test", false, false},
		{"w", "agent", "workspace", "Prod-1 · Test", true, true},
		{"w", "user", "workspace", "RC-1", false, true},
		{"w", "agent", "project", "RC-1", false, true},
		{"w", "agent", "private", "RC-1", false, true},
		{"other", "agent", "workspace", "RC-1", false, true},
	} {
		w := httptest.NewRecorder()
		if validWorkspaceDoc(w, c.ws, c.actor, c.scope, c.title, c.folder) != c.allow || !c.allow && (w.Code != 400 || !strings.Contains(w.Body.String(), "Prod-1")) {
			t.Errorf("%+v: %v", c, w)
		}
	}
	t.Setenv("MULTICA_DOC_POLICY_WORKSPACE", "")
	if !validWorkspaceDoc(httptest.NewRecorder(), "w", "agent", "workspace", "RC-1", false) {
		t.Fatal("default must be off")
	}
}

func TestWorkspaceDocPolicyHTTP(t *testing.T) {
	t.Setenv("MULTICA_DOC_POLICY_WORKSPACE", testWorkspaceID)
	doc := createDocForTest(t) // A member can still create a root doc.
	id := createHandlerTestAgent(t, "Policy tester", nil)
	agent := func(r *http.Request) *http.Request {
		r.Header.Set("X-Actor-Source", "task_token")
		r.Header.Set("X-Agent-ID", id)
		return r
	}
	testutil.Call(t, testHandler.CreateDoc, agent(newRequest("POST", "/api/docs", map[string]any{"title": "Root"}))).Want(http.StatusBadRequest)
	patch := func(title string, rev int) *http.Request {
		return withURLParam(newRequest("PATCH", "/api/docs/"+doc.ID, map[string]any{"base_revision": rev, "title": title, "content": "Edited"}), "id", doc.ID)
	}
	testutil.Call(t, testHandler.UpdateDoc, agent(patch("RC-1", 1))).Want(http.StatusBadRequest)
	testutil.Call(t, testHandler.UpdateDoc, agent(patch(doc.Title, 1))).Want(http.StatusOK)
	testutil.Call(t, testHandler.UpdateDoc, patch("[Legacy]", 2)).Want(http.StatusOK)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("blocked rename reached collaboration service") }))
	defer srv.Close()
	useCollab(t, srv.URL)
	req := withURLParam(newRequest("PATCH", "/api/docs/"+doc.ID, map[string]any{"title": "RC-2"}), "id", doc.ID)
	testutil.Call(t, testHandler.UpdateDoc, agent(req)).Want(http.StatusBadRequest)
}
