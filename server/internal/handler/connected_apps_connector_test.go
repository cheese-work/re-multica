package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/connectedapps"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TestConnectorApp_ConnectReadAndStore runs the Sub2API connector the way a
// workspace uses it: connect in Apps, call it from a run, read the stored
// metrics.
func TestConnectorApp_ConnectReadAndStore(t *testing.T) {
	linked := dbfx.Project(t, "connector project")
	otherProject := dbfx.Project(t, "other project")
	var down atomic.Bool
	var rejected atomic.Bool
	var reads atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if rejected.Load() {
			http.Error(w, "fixture rejection body test-read-key", http.StatusUnauthorized)
			return
		}
		if down.Load() || r.Method != http.MethodGet {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		ict := time.Now().In(time.FixedZone("ICT", 7*60*60)).Format(time.DateOnly)
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			now := time.Now().UTC()
			fmt.Fprintf(w, `{"data":{"total":1,"items":[{"id":4,"name":"pool","platform":"openai","type":"oauth","extra":{"codex_7d_used_percent":55,"codex_usage_updated_at":%q,"codex_7d_reset_at":%q}}]}}`,
				now.Format(time.RFC3339), now.Add(24*time.Hour).Format(time.RFC3339))
		case "/api/v1/admin/dashboard/api-keys-trend":
			if r.URL.Query().Get("start_date") != ict {
				w.Write([]byte(`{"data":{"trend":[]}}`))
				return
			}
			fmt.Fprintf(w, `{"data":{"trend":[{"date":%q,"api_key_id":9,"key_name":"fixture-row","requests":36789,"tokens":1200}]}}`, ict)
		}
	}))
	defer service.Close()
	f := newRemoteAppsFixture(t, func(cfg *connectedapps.Config) {
		env := map[string]string{"MULTICA_SUB2API_URL": service.URL, "MULTICA_SUB2API_READ_KEY": "test-read-key", "MULTICA_SUB2API_WORKSPACE_ID": testWorkspaceID}
		cfg.Connectors = connectedapps.ConnectorsFromEnv(func(k string) string { return env[k] })
		cfg.Connectors = append(cfg.Connectors, connectedapps.Connector{
			Slug: "fixture-analytics", Name: "Restricted fixture", WorkspaceID: testWorkspaceID,
		})
	})
	ctx := context.Background()
	t.Cleanup(func() {
		testPool.Exec(ctx, `DELETE FROM metric_point WHERE workspace_id = $1 AND source LIKE 'sub2api.%'`, testWorkspaceID)
	})
	stored := func() string {
		var out string
		if err := testPool.QueryRow(ctx, `
			SELECT COALESCE(string_agg(metric || ':' || scope_id || '=' || COALESCE(CASE WHEN metric LIKE 'sub2api_quota_pace_%' THEN round(value::numeric, 3)::text ELSE value::text END, 'null'), ',' ORDER BY metric), '')
			FROM metric_point WHERE workspace_id = $1 AND source LIKE 'sub2api.%'
		`, testWorkspaceID).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	if _, _, ok, _ := f.h.ConnectedApps.AccountQuota(ctx); ok {
		t.Fatal("no quota is read before an admin connects")
	}
	f.h.ConnectedApps.CollectConnectorMetrics(ctx)
	if got := stored(); got != "" {
		t.Fatalf("nothing is collected before an admin connects: %s", got)
	}

	other := parseUUID(f.agentID)
	if _, err := f.h.ConnectedApps.BeginRemoteConnect(ctx, "sub2api", connectedapps.ScopeTeam, other, other, parseUUID(testUserID), "", false); err == nil {
		t.Fatal("another workspace must not connect the connector")
	}
	workspace := parseUUID(testWorkspaceID)
	if _, err := f.h.ConnectedApps.BeginRemoteConnect(ctx, "sub2api", connectedapps.ScopePersonal, workspace, parseUUID(testUserID), parseUUID(testUserID), "", false); err == nil {
		t.Fatal("a connector has no personal account")
	}

	connect := func(previous string) string {
		t.Helper()
		w := httptest.NewRecorder()
		f.h.ConnectTeamApp(w, appsReqAs(t, testUserID, http.MethodPost, "/api/apps/team/connect", map[string]string{
			"toolkit_slug": "sub2api", "return_to": "/fixture/apps/sub2api" + previous,
		}))
		var init ComposioConnectInitResponse
		json.Unmarshal(w.Body.Bytes(), &init)
		redirect, err := url.Parse(init.RedirectURL)
		if w.Code != http.StatusOK || err != nil || redirect.Path != connectedapps.RemoteCallbackPath {
			t.Fatalf("connect: %d %s", w.Code, w.Body.String())
		}
		return f.callback(t, redirect.RawQuery)
	}
	activeAccount := func() (db.RemoteAppConnection, error) {
		return f.h.Queries.GetActiveRemoteAppConnection(ctx, db.GetActiveRemoteAppConnectionParams{
			AppSlug: "sub2api", Scope: connectedapps.ScopeTeam, OwnerID: workspace, WorkspaceID: workspace,
		})
	}
	rejected.Store(true)
	if loc := connect("?app_connected=sub2api"); !strings.Contains(loc, "app_connect_error_reason=connector_key_rejected") ||
		strings.Contains(loc, "app_connected=") ||
		strings.Contains(loc, "test-read-key") || strings.Contains(loc, "fixture+rejection") {
		t.Fatalf("rejected callback redirect = %q", loc)
	}
	if _, err := activeAccount(); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("rejected connect persisted an active account: %v", err)
	}
	rejected.Store(false)
	if loc := connect("?app_connect_error=sub2api&app_connect_error_reason=connector_key_rejected"); !strings.Contains(loc, "app_connected=sub2api") || strings.Contains(loc, "app_connect_error") {
		t.Fatalf("callback redirect = %q", loc)
	}
	row, err := activeAccount()
	if err != nil || !row.LastReadAt.Valid {
		t.Fatalf("successful connect did not persist the read timestamp: %v", err)
	}

	if w := f.putAgentApps(t, testUserID, []map[string]string{
		{"toolkit_slug": "sub2api", "account_scope": "team", "level": "read"},
		{"toolkit_slug": "fixture-analytics", "account_scope": "team", "level": "read"},
	}); w.Code != http.StatusOK {
		t.Fatalf("UpdateAgentApps: %d %s", w.Code, w.Body.String())
	}
	token := f.token(t)
	call := func(slug, method string, params any) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, connectedapps.GatewayPath+"/"+slug, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		f.h.AppsRemoteGateway(w, withURLParam(req, "app", slug))
		return w
	}
	otherIssue := createTestIssue(t, "other connector run", "todo", "medium")
	t.Cleanup(func() { deleteTestIssue(t, otherIssue) })
	otherRun := *f.appsFixture
	otherRun.taskID = createHandlerTestTaskForAgentOnIssue(t, f.agentID, otherIssue)
	dbfx.Exec(t, "UPDATE agent_task_queue SET originator_user_id = $1, accountable_user_id = $1 WHERE id = $2", testUserID, otherRun.taskID)
	dbfx.Exec(t, "UPDATE issue SET project_id = $1 WHERE id = $2", otherProject, otherIssue)
	dbfx.Exec(t, "UPDATE issue SET project_id = $1 WHERE id = $2", linked, f.issueID)
	callArgs := map[string]any{"name": "list_key_usage", "arguments": map[string]any{}}
	link := func(project, slug string) db.ProjectResource {
		t.Helper()
		ref, err := json.Marshal(map[string]string{"slug": slug})
		if err != nil {
			t.Fatal(err)
		}
		resource, err := f.h.Queries.CreateProjectResource(ctx, db.CreateProjectResourceParams{
			ProjectID: parseUUID(project), WorkspaceID: workspace, ResourceType: "connector", ResourceRef: ref,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.h.Queries.DeleteProjectResource(ctx, resource.ID) })
		return resource
	}
	link(linked, "fixture-analytics")

	assertUnavailable := func(slug string) {
		t.Helper()
		before := reads.Load()
		for _, method := range []string{"initialize", "tools/list", "tools/call"} {
			w := call(slug, method, callArgs)
			if w.Code != http.StatusNotFound || w.Body.String() != "404 page not found\n" {
				t.Errorf("%s: got %d, want generic 404", method, w.Code)
			}
		}
		for _, tool := range []string{"apps_list", "apps_search_tools", "apps_get_tool", "apps_run_tool", "apps_request_connection"} {
			status, result, failed := f.gateway(t, token, tool, map[string]any{"app": slug, "tool": strings.ToUpper(slug) + "_LIST_KEY_USAGE"})
			if status != http.StatusOK || failed != (tool != "apps_list") || strings.Contains(result, "Restricted fixture") ||
				(slug == "sub2api" && (strings.Contains(result, "Sub2API") || strings.Contains(result, "list_key_usage") ||
					strings.Contains(result, "fixture-row") || strings.Contains(result, "36789"))) {
				t.Errorf("%s returned unexpected connector metadata or data", tool)
			}
		}
		if reads.Load() != before {
			t.Error("unavailable connector reached the upstream")
		}
	}
	assertUnavailable("sub2api")
	testutil.Call(t, f.h.ConnectorProject, connectorProjectRequest(t, testUserID, http.MethodPut, "sub2api", linked, true)).Want(http.StatusNoContent)
	token = otherRun.token(t)
	assertUnavailable("sub2api")
	token = f.token(t)
	w := call("sub2api", "tools/call", callArgs)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"key_name":"fixture-row","requests":36789`) {
		t.Fatalf("call from linked project: %d %s", w.Code, w.Body.String())
	}
	quotaArgs := map[string]any{"name": "get_account_quota", "arguments": map[string]any{}}
	w = call("sub2api", "tools/call", quotaArgs)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"account_id":4`) {
		t.Fatalf("quota from linked project: %d %s", w.Code, w.Body.String())
	}
	assertUnavailable("fixture-analytics")
	duplicate := link(otherProject, "sub2api")
	assertUnavailable("sub2api")
	if err := f.h.Queries.DeleteProjectResource(ctx, duplicate.ID); err != nil {
		t.Fatal(err)
	}
	testutil.Call(t, f.h.ConnectorProject, connectorProjectRequest(t, testUserID, http.MethodDelete, "sub2api", linked, true)).Want(http.StatusNoContent)
	assertUnavailable("sub2api")

	// The burn governor (RC-659) reads the same quota for the connected team.
	got, rows, ok, err := f.h.ConnectedApps.AccountQuota(ctx)
	if err != nil || !ok || uuidToString(got) != testWorkspaceID || len(rows) != 1 || rows[0]["used_percent"] != 55.0 {
		t.Fatalf("AccountQuota = %v %v %v %v", got, rows, ok, err)
	}

	f.h.ConnectedApps.CollectConnectorMetrics(ctx)
	want := "sub2api_key_requests:9=36789,sub2api_key_tokens:9=1200,sub2api_quota_pace_7d:4=0.642,sub2api_quota_used_percent_7d:4=55"
	if got := stored(); got != want {
		t.Fatalf("stored = %s, want %s", got, want)
	}
	// A failed read is "no data", not yesterday's number and not zero.
	beforeFailure, err := activeAccount()
	if err != nil || !beforeFailure.LastReadAt.Time.After(row.LastReadAt.Time) {
		t.Fatalf("later reads did not advance the timestamp: %v", err)
	}
	down.Store(true)
	if loc := connect(""); !strings.Contains(loc, "app_connect_error_reason=connector_read_failed") {
		t.Fatalf("failed callback redirect = %q", loc)
	}
	f.h.ConnectedApps.CollectConnectorMetrics(ctx)
	afterFailure, err := activeAccount()
	if err != nil || !afterFailure.LastReadAt.Time.Equal(beforeFailure.LastReadAt.Time) ||
		!afterFailure.ConnectedAt.Time.Equal(beforeFailure.ConnectedAt.Time) {
		t.Fatalf("failed read changed the existing account: %v", err)
	}
	want = "sub2api_key_requests:9=null,sub2api_key_tokens:9=null,sub2api_quota_pace_7d:4=null,sub2api_quota_used_percent_7d:4=null"
	if got := stored(); got != want {
		t.Fatalf("after failure stored = %s, want %s", got, want)
	}
}

func TestConnectedAppsGateway_RechecksProjectMembership(t *testing.T) {
	for _, kind := range []string{"issue", "chat"} {
		t.Run(kind, func(t *testing.T) {
			project := dbfx.Project(t, "membership test project", testutil.Cols{"visibility": "private"})
			f := newAppsFixture(t)
			addProjectMemberRow(t, project, testUserID)
			if kind == "chat" {
				sessionID := dbfx.ChatSession(t, f.agentID, testutil.Cols{"project_id": project})
				dbfx.Exec(t, "UPDATE agent_task_queue SET issue_id = NULL, chat_session_id = $1 WHERE id = $2", sessionID, f.taskID)
			} else {
				dbfx.Exec(t, "UPDATE issue SET project_id = $1 WHERE id = $2", project, f.issueID)
			}
			w := f.putAgentApps(t, testUserID, []map[string]string{{"toolkit_slug": "gmail", "account_scope": "personal", "level": "read"}})
			if w.Code != http.StatusOK {
				t.Fatalf("UpdateAgentApps: %d %s", w.Code, w.Body.String())
			}
			token := f.token(t)
			status, result, failed := f.gateway(t, token, "apps_list", nil)
			if status != http.StatusOK || failed || !strings.Contains(result, `"app": "gmail"`) {
				t.Fatalf("before revocation: %d %s", status, result)
			}
			removeProjectMemberRow(t, project, testUserID)
			status, result, _ = f.gateway(t, token, "apps_list", nil)
			if status != http.StatusUnauthorized || result != "unauthorized\n" {
				t.Fatalf("after revocation: %d %s", status, result)
			}
		})
	}
}
