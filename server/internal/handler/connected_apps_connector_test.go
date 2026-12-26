package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/connectedapps"
)

// TestConnectorApp_ConnectReadAndStore runs the Sub2API connector the way a
// workspace uses it: connect in Apps, call it from a run, read the stored
// metrics.
func TestConnectorApp_ConnectReadAndStore(t *testing.T) {
	var down atomic.Bool
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() || r.Method != http.MethodGet {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		ict := time.Now().In(time.FixedZone("ICT", 7*60*60)).Format(time.DateOnly)
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			fmt.Fprintf(w, `{"data":{"total":1,"items":[{"id":4,"name":"pool","platform":"openai","type":"oauth","extra":{"codex_7d_used_percent":55,"codex_usage_updated_at":%q}}]}}`,
				time.Now().UTC().Format(time.RFC3339))
		case "/api/v1/admin/dashboard/api-keys-trend":
			if r.URL.Query().Get("start_date") != ict {
				w.Write([]byte(`{"data":{"trend":[]}}`))
				return
			}
			fmt.Fprintf(w, `{"data":{"trend":[{"date":%q,"api_key_id":9,"key_name":"runner","requests":3,"tokens":1200}]}}`, ict)
		}
	}))
	defer service.Close()
	f := newRemoteAppsFixture(t, func(cfg *connectedapps.Config) {
		env := map[string]string{"MULTICA_SUB2API_URL": service.URL, "MULTICA_SUB2API_READ_KEY": "test-read-key", "MULTICA_SUB2API_WORKSPACE_ID": testWorkspaceID}
		cfg.Connectors = connectedapps.ConnectorsFromEnv(func(k string) string { return env[k] })
	})
	ctx := context.Background()
	t.Cleanup(func() {
		testPool.Exec(ctx, `DELETE FROM metric_point WHERE workspace_id = $1 AND source LIKE 'sub2api.%'`, testWorkspaceID)
	})
	stored := func() string {
		var out string
		if err := testPool.QueryRow(ctx, `
			SELECT COALESCE(string_agg(metric || ':' || scope_id || '=' || COALESCE(value::text, 'null'), ',' ORDER BY metric), '')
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

	w := httptest.NewRecorder()
	f.h.ConnectTeamApp(w, appsReqAs(t, testUserID, http.MethodPost, "/api/apps/team/connect", map[string]string{"toolkit_slug": "sub2api"}))
	var init ComposioConnectInitResponse
	json.Unmarshal(w.Body.Bytes(), &init)
	redirect, err := url.Parse(init.RedirectURL)
	if w.Code != http.StatusOK || err != nil || redirect.Path != connectedapps.RemoteCallbackPath {
		t.Fatalf("connect: %d %s", w.Code, w.Body.String())
	}
	if loc := f.callback(t, redirect.RawQuery); !strings.Contains(loc, "connected=sub2api") {
		t.Fatalf("callback redirect = %q", loc)
	}

	if w := f.putAgentApps(t, testUserID, []map[string]string{{"toolkit_slug": "sub2api", "account_scope": "team", "level": "read"}}); w.Code != http.StatusOK {
		t.Fatalf("UpdateAgentApps: %d %s", w.Code, w.Body.String())
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "list_key_usage", "arguments": map[string]any{}}})
	req := httptest.NewRequest(http.MethodPost, connectedapps.GatewayPath+"/sub2api", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+f.token(t))
	w = httptest.NewRecorder()
	f.h.AppsRemoteGateway(w, withURLParam(req, "app", "sub2api"))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"key_name":"runner"`) {
		t.Fatalf("call: %d %s", w.Code, w.Body.String())
	}

	// The burn governor (RC-659) reads the same quota for the connected team.
	got, rows, ok, err := f.h.ConnectedApps.AccountQuota(ctx)
	if err != nil || !ok || uuidToString(got) != testWorkspaceID || len(rows) != 1 || rows[0]["used_percent"] != 55.0 {
		t.Fatalf("AccountQuota = %v %v %v %v", got, rows, ok, err)
	}

	f.h.ConnectedApps.CollectConnectorMetrics(ctx)
	want := "sub2api_key_requests:9=3,sub2api_key_tokens:9=1200,sub2api_quota_pace_7d:4=null,sub2api_quota_used_percent_7d:4=55"
	if got := stored(); got != want {
		t.Fatalf("stored = %s, want %s", got, want)
	}
	// A failed read is "no data", not yesterday's number and not zero.
	down.Store(true)
	f.h.ConnectedApps.CollectConnectorMetrics(ctx)
	want = "sub2api_key_requests:9=null,sub2api_key_tokens:9=null,sub2api_quota_pace_7d:4=null,sub2api_quota_used_percent_7d:4=null"
	if got := stored(); got != want {
		t.Fatalf("after failure stored = %s, want %s", got, want)
	}
}
