package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
)

func TestUnclassifiedConfigWriteIsRefused(t *testing.T) {
	mux := chi.NewRouter()
	router := configWriteRouter{Router: mux, gate: configWritesEnforce}
	writes := 0
	write := func(w http.ResponseWriter, _ *http.Request) {
		writes++
		w.WriteHeader(http.StatusNoContent)
	}
	router.Route("/fixture", func(r chi.Router) {
		r.With(func(h http.Handler) http.Handler { return h }).Put("/unknown", write)
		nonConfigWrite(r).Post("/content", write)
	})
	for _, check := range []struct {
		method, path string
		status       int
	}{
		{http.MethodPut, "/fixture/unknown", http.StatusForbidden},
		{http.MethodPost, "/fixture/content", http.StatusNoContent},
	} {
		dbfx.Call(t, router.ServeHTTP, httptest.NewRequest(check.method, check.path, nil)).Want(check.status)
	}
	if writes != 1 {
		t.Fatalf("observed %d writes, want one content write", writes)
	}
}

func TestConfigWriteGateOnRESTRouter(t *testing.T) {
	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	runtimeID := f.Runtime(t, "Config test runtime")
	agentID := f.Agent(t, "Config writer fixture", runtimeID)
	issueID := f.Issue(t, "Config gate content control")
	pat, err := auth.GeneratePATToken()
	if err != nil {
		t.Fatal(err)
	}
	f.Insert(t, "personal_access_token", dbfx.Cols{
		"user_id": testUserID, "name": "Config gate fixture",
		"token_hash": auth.HashToken(pat), "token_prefix": pat[:12],
	})
	taskToken := mintAgentTaskToken(t, agentID, f.Task(t, agentID, dbfx.Cols{"runtime_id": runtimeID}), testUserID)

	makeRouter := func(mode string) http.Handler {
		t.Setenv("MULTICA_CONFIG_WRITE_MODE", mode)
		return NewRouter(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil)
	}
	call := func(t *testing.T, router http.Handler, bearer, method, path string, body any) *dbfx.Response {
		t.Helper()
		req := dbfx.JSONRequest(method, path, body)
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("X-Workspace-ID", testWorkspaceID)
		return dbfx.Call(t, router.ServeHTTP, req)
	}

	router := makeRouter("enforce")
	const pagePath = "/api/dashboard/page"
	f.Cleanup(t, "DELETE FROM dashboard_spec WHERE workspace_id = $1 AND page = 'workspace'", testWorkspaceID)
	delivery := map[string]string{"source": `root = Column([Number("Cost", "delivery.usd_per_merged_pr")])`}
	for name, bearer := range map[string]string{"owner PAT": pat, "agent task": taskToken} {
		t.Run("dashboard delivery "+name, func(t *testing.T) {
			call(t, router, bearer, http.MethodPut, pagePath, delivery).Want(http.StatusOK)
		})
	}
	t.Run("dashboard quota agent task", func(t *testing.T) {
		quota := map[string]string{"source": `root = Column([Status("Pace", "sub2api.quota_pace_7d")])`}
		resp := call(t, router, taskToken, http.MethodPut, pagePath, quota).Want(http.StatusForbidden)
		if !strings.Contains(resp.Body.String(), "you may not read this metric") {
			t.Fatalf("expected dashboard metric refusal, got %s", resp.Body.String())
		}
	})

	agentPath := "/api/agents/" + agentID
	update := map[string]any{"max_concurrent_tasks": 3}
	for name, bearer := range map[string]string{"owner PAT": pat, "agent task": taskToken} {
		t.Run(name, func(t *testing.T) {
			resp := call(t, router, bearer, http.MethodPut, agentPath, update).Want(http.StatusForbidden)
			if !strings.Contains(resp.Body.String(), "unsupported_confirmation_operation") {
				t.Fatalf("expected the configuration refusal, got %s", resp.Body.String())
			}
		})
	}
	if got := f.Count(t, "SELECT max_concurrent_tasks FROM agent WHERE id = $1", agentID); got != 1 {
		t.Fatalf("refused request changed concurrency to %d", got)
	}
	autoArchivePrompt := call(t, router, pat, http.MethodPost,
		"/api/notification-preferences/auto-archive-prompt", map[string]any{"auto_archive_on_agent_trigger": true})
	autoArchivePrompt.Want(http.StatusForbidden)
	if !strings.Contains(autoArchivePrompt.Body.String(), "unsupported_confirmation_operation") {
		t.Fatal("the auto-archive preference writer did not use the config gate")
	}
	issuePath := "/api/issues/" + issueID
	call(t, router, pat, http.MethodPut, issuePath, map[string]any{"title": "Edited by PAT"}).Want(http.StatusOK)
	call(t, router, pat, http.MethodPost, issuePath+"/comments", map[string]any{"content": "Content still works"}).Want(http.StatusCreated)
	call(t, router, testToken, http.MethodPut, agentPath, update).Want(http.StatusOK)

	var handoff struct{ Token string }
	body := call(t, router, testToken, http.MethodPost, "/api/cli-token", nil).Want(http.StatusOK).Body
	if err := json.Unmarshal(body.Bytes(), &handoff); err != nil || handoff.Token == "" {
		t.Fatal("primary session did not issue a CLI handoff")
	}
	call(t, router, handoff.Token, http.MethodPost, "/api/tokens", map[string]any{"name": "enforce must refuse"}).Want(http.StatusForbidden)
	f.Cleanup(t, "DELETE FROM personal_access_token WHERE user_id = $1 AND name IN ('config gate CLI log', 'config gate CLI off')", testUserID)

	for _, check := range []struct {
		mode string
		want int
	}{{"log", 4}, {"off", 5}} {
		t.Run(check.mode, func(t *testing.T) {
			router := makeRouter(check.mode)
			call(t, router, handoff.Token, http.MethodPost, "/api/tokens", map[string]any{"name": "config gate CLI " + check.mode}).Want(http.StatusCreated)
			call(t, router, pat, http.MethodPut, agentPath, map[string]any{"max_concurrent_tasks": check.want}).Want(http.StatusOK)
			if got := f.Count(t, "SELECT max_concurrent_tasks FROM agent WHERE id = $1", agentID); got != check.want {
				t.Fatalf("allowed request stored concurrency %d, want %d", got, check.want)
			}
		})
	}
}
