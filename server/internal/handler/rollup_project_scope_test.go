package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestRollupProjectScope(t *testing.T) {
	f := newPrivateProjectFixture(t)
	runtimeID := dbfx.Runtime(t, "rollup-scope", testutil.Cols{"visibility": "public"})
	agentID := dbfx.Agent(t, "rollup-scope", runtimeID,
		testutil.Cols{"visibility": "workspace", "permission_mode": "public_to"})
	dbfx.InsertNoID(t, "agent_invocation_target", testutil.Cols{
		"agent_id": agentID, "target_type": "workspace", "target_id": testWorkspaceID,
	}, "agent_id = $1", agentID)
	apps := newAppsFixture(t)
	const slug = "rollup-scope"
	dbfx.Cleanup(t, "DELETE FROM task_usage_hourly WHERE model = $1", slug)
	dbfx.Cleanup(t, "DELETE FROM task_usage_hourly_dirty WHERE model = $1", slug)

	seed := func(t *testing.T, issueID string, tokens int, prNumber int) {
		t.Helper()
		taskID := dbfx.Task(t, agentID, testutil.Cols{
			"issue_id": issueID, "runtime_id": runtimeID, "status": "completed",
			"started_at":   testutil.Raw("now() - interval '20 minutes'"),
			"completed_at": testutil.Raw("now() - interval '10 minutes'"),
		})
		dbfx.Exec(t, `INSERT INTO task_usage (task_id, provider, model, input_tokens, output_tokens, created_at)
			VALUES ($1, 'claude', $2, $3, 0, now())`, taskID, slug, tokens)
		prID := dbfx.Insert(t, "github_pull_request", testutil.Cols{
			"workspace_id": testWorkspaceID, "installation_id": 1, "repo_owner": "example",
			"repo_name": slug, "pr_number": prNumber, "title": "Example", "state": "merged",
			"html_url": "https://example.test/pr", "pr_created_at": testutil.Raw("now()"),
			"pr_updated_at": testutil.Raw("now()"), "merged_at": testutil.Raw("now()"),
		})
		dbfx.InsertNoID(t, "issue_pull_request", testutil.Cols{
			"issue_id": issueID, "pull_request_id": prID,
		}, "issue_id = $1 AND pull_request_id = $2", issueID, prID)
		dbfx.Insert(t, "app_tool_call", testutil.Cols{
			"workspace_id": testWorkspaceID, "agent_id": agentID, "issue_id": issueID,
			"task_id": taskID, "account_scope": "team", "toolkit_slug": slug,
			"tool_slug": "example_read", "action_class": "read", "outcome": "ok",
		})
		dbfx.Exec(t, "SELECT rollup_task_usage_hourly_window(now() - interval '2 hours', now() + interval '1 hour')")
	}
	seed(t, f.publicIssue, 23, 1)

	rt := "/api/runtimes/" + runtimeID
	type rollupRoute struct {
		path string
		get  http.HandlerFunc
	}
	routes := []rollupRoute{
		{rt + "/usage", testHandler.GetRuntimeUsage},
		{rt + "/usage/by-agent", testHandler.GetRuntimeUsageByAgent},
		{rt + "/usage/by-hour", testHandler.GetRuntimeUsageByHour},
		{rt + "/activity", testHandler.GetRuntimeTaskActivity},
		{"/api/agent-run-counts", testHandler.GetWorkspaceAgentRunCounts},
		{"/api/agent-activity-30d", testHandler.GetWorkspaceAgentActivity30d},
		{"/api/apps/activity", func(w http.ResponseWriter, r *http.Request) {
			apps.h.ListAppActivity(w, appsReqAs(t, requestUserID(r), r.Method, r.URL.String(), nil))
		}},
	}
	dashboard := chi.NewRouter()
	dashboard.Route("/api/dashboard", testHandler.MountDashboardRoutes)
	if err := chi.Walk(dashboard, func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		// Saved specs and named metrics are not rollups seeded by this fixture.
		if method == http.MethodGet && path != "/api/dashboard/metrics" && path != "/api/dashboard/page" {
			routes = append(routes, rollupRoute{path, dashboard.ServeHTTP})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, route := range routes {
		t.Run(route.path, func(t *testing.T) {
			read := func(userID string, want int) string {
				t.Helper()
				req := newRequestAs(userID, http.MethodGet, route.path+"?days=7&tz=UTC&scope=team&toolkit_slug="+slug+"&limit=1", nil)
				req = withURLParam(req, "runtimeId", runtimeID)
				w := httptest.NewRecorder()
				route.get(w, req)
				if w.Code != want {
					t.Fatalf("status = %d, want %d: %s", w.Code, want, w.Body)
				}
				return w.Body.String()
			}
			team := route.path == "/api/apps/activity"
			memberStatus := http.StatusOK
			member := f.insider
			if team {
				memberStatus = http.StatusForbidden
				member = testUserID
			}
			outside := read(f.outsider, memberStatus)
			admin := read(f.outsideAdmin, http.StatusOK)
			inside := read(member, http.StatusOK)

			dbfx.Cleanup(t, "DELETE FROM task_usage_hourly WHERE project_id = $1 AND model = $2", f.projectID, slug)
			seed(t, f.secretIssue, 547, 2)
			if got := read(f.outsider, memberStatus); got != outside {
				t.Error("member's rollup changed outside their project scope")
			}
			if got := read(f.outsideAdmin, http.StatusOK); got != admin {
				t.Error("admin's rollup changed outside their project scope")
			}
			authorized := read(member, http.StatusOK)
			if authorized == inside {
				t.Error("project member's rollup did not include the added data")
			}
			dbfx.Exec(t, "UPDATE project SET visibility = 'workspace' WHERE id = $1", f.projectID)
			defer dbfx.Exec(t, "UPDATE project SET visibility = 'private' WHERE id = $1", f.projectID)
			if got := read(member, http.StatusOK); got != authorized {
				t.Error("full-scope rollup changed with project visibility")
			}
		})
	}
}

// Exercise an issue-less run and a project move before the hourly refresh.
func TestRollupUsageUsesCurrentTaskProjects(t *testing.T) {
	f := newPrivateProjectFixture(t)
	runtimeID := dbfx.Runtime(t, "rollup-sources", testutil.Cols{"visibility": "public"})
	agentID := dbfx.Agent(t, "rollup-sources", runtimeID)
	const model = "rollup-sources"
	dbfx.Cleanup(t, "DELETE FROM task_usage_hourly WHERE model = $1", model)
	dbfx.Cleanup(t, "DELETE FROM task_usage_hourly_dirty WHERE model = $1", model)

	seed := func(issueID any, runContext any, tokens int) {
		t.Helper()
		taskID := dbfx.Task(t, agentID, testutil.Cols{
			"issue_id": issueID, "runtime_id": runtimeID, "context": runContext,
		})
		dbfx.Exec(t, `INSERT INTO task_usage (task_id, provider, model, input_tokens, output_tokens, created_at)
			VALUES ($1, 'claude', $2, $3, 0, now())`, taskID, model, tokens)
	}
	seed(nil, map[string]any{"type": "quick_create", "project_id": f.projectID}, 17)
	seed(nil, map[string]any{"type": "quick_create", "parent_issue_id": f.secretIssue}, 19)
	seed(f.publicIssue, nil, 23)
	seed(nil, nil, 29)
	dbfx.Exec(t, "SELECT rollup_task_usage_hourly_window(now() - interval '2 hours', now() + interval '1 hour')")
	dbfx.Exec(t, "UPDATE issue SET project_id = $1 WHERE id = $2", f.projectID, f.publicIssue)

	for _, viewer := range []struct {
		id   string
		want int64
	}{{f.outsider, 29}, {f.outsideAdmin, 29}, {f.insider, 88}} {
		path := "/api/runtimes/" + runtimeID + "/usage?tz=UTC"
		req := withURLParam(newRequestAs(viewer.id, http.MethodGet, path, nil), "runtimeId", runtimeID)
		var rows []RuntimeUsageResponse
		testutil.Call(t, testHandler.GetRuntimeUsage, req).Want(http.StatusOK).JSON(&rows)
		var tokens int64
		for _, row := range rows {
			if row.Model == model {
				tokens += row.InputTokens
			}
		}
		if tokens != viewer.want {
			t.Errorf("input tokens = %d, want %d", tokens, viewer.want)
		}
	}

	guest := createPlainMember(t, f.marker+"-guest@multica.test")
	dbfx.Exec(t, "UPDATE member SET role = 'guest' WHERE workspace_id = $1 AND user_id = $2", testWorkspaceID, guest)
	addProjectMemberRow(t, f.projectID, guest)
	req := newRequestAs(guest, http.MethodGet, "/", nil)
	hidden, err := testHandler.hiddenProjects(req, testWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	var guestTokens int64
	err = testPool.QueryRow(t.Context(), `
		SELECT COALESCE(SUM(input_tokens), 0)::bigint
		FROM rollup_usage_hourly(NULL, $1, now() - interval '1 day', $2)
		WHERE model = $3
	`, runtimeID, hidden.Param(), model).Scan(&guestTokens)
	if err != nil {
		t.Fatal(err)
	}
	if guestTokens != 59 {
		t.Errorf("guest input tokens = %d, want 59", guestTokens)
	}
}
