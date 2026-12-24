package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
)

// list_runs returns run facts and usage only, pages both lists, and shows
// exactly the runs the issue and agent pages show the caller.
func TestPublicMCPListRuns(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}

	fx := dbfx.New(testPool, testWorkspaceID, testUserID)
	suffix := uuid.NewString()[:8]
	slugA, slugB := "mcp-runs-a-"+suffix, "mcp-runs-b-"+suffix
	member := fx.User(t, "Runs Member", "runs-member-"+suffix+"@example.test")
	guest := fx.User(t, "Runs Guest", "runs-guest-"+suffix+"@example.test")

	// Workspace B, which the same owner can also open.
	wsB := fx.Workspace(t, "MCP Runs B", slugB)
	fx.Member(t, wsB, fx.UserID, "owner")
	fx.WorkspaceID = wsB
	fx.Cleanup(t, `DELETE FROM mcp_call_log WHERE workspace_id = $1`, wsB)
	runtimeB := fx.Runtime(t, "Runs Runtime B")
	agentB := fx.Agent(t, "Runs Agent B", runtimeB)
	issueB := fx.Issue(t, "Issue in B")
	runB := fx.Task(t, agentB, dbfx.Cols{"runtime_id": runtimeB, "issue_id": issueB})

	wsA := fx.Workspace(t, "MCP Runs A", slugA)
	fx.Member(t, wsA, fx.UserID, "owner")
	fx.Member(t, wsA, member, "member")
	fx.Member(t, wsA, guest, "guest")
	fx.WorkspaceID = wsA
	fx.Cleanup(t, `DELETE FROM mcp_call_log WHERE workspace_id = $1`, wsA)
	runtime := fx.Runtime(t, "Runs Runtime A")
	shared := fx.Agent(t, "Shared Runs Agent", runtime, dbfx.Cols{"permission_mode": "public_to"})
	fx.Insert(t, "agent_invocation_target", dbfx.Cols{"agent_id": shared, "target_type": "workspace", "target_id": wsA})
	private := fx.Agent(t, "Private Runs Agent", runtime)
	issue := fx.Issue(t, "Issue with runs")
	hiddenIssue := fx.Issue(t, "Hidden issue", dbfx.Cols{
		"project_id": fx.Project(t, "Private Runs Project", dbfx.Cols{"visibility": "private"}),
	})
	fx.Task(t, shared, dbfx.Cols{"runtime_id": runtime, "issue_id": hiddenIssue, "created_at": time.Now().Add(-24 * time.Hour)})

	const secret = "do-not-return-this"
	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	var runs []string // newest first
	for i := range 3 {
		created := base.Add(time.Duration(i) * time.Minute)
		runs = append([]string{fx.Task(t, shared, dbfx.Cols{
			"runtime_id": runtime, "issue_id": issue, "status": "failed", "created_at": created,
			"started_at": created.Add(time.Second), "completed_at": created.Add(30 * time.Second),
			"failure_reason": "timeout", "error": secret, "trigger_summary": secret, "handoff_note": secret,
			"work_dir": "/srv/" + secret, "branch_name": secret,
			"result":  dbfx.Raw(fmt.Sprintf(`'{"comment":%q,"output":%q}'::jsonb`, secret, secret)),
			"context": dbfx.Raw(fmt.Sprintf(`'{"prompt":%q}'::jsonb`, secret)),
		})}, runs...)
	}
	// One model under two providers: each row has to say whose it is.
	for i, row := range [][2]string{{"test", "model-a"}, {"test", "model-b"}, {"test-2", "model-a"}} {
		fx.Insert(t, "task_usage", dbfx.Cols{
			"task_id": runs[0], "provider": row[0], "model": row[1],
			"input_tokens": 10 + i, "output_tokens": 20 + i, "cache_read_tokens": 30 + i, "cache_write_tokens": 40 + i,
		})
	}
	privateRun := fx.Task(t, private, dbfx.Cols{"runtime_id": runtime, "issue_id": issue, "created_at": base.Add(-time.Minute)})

	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{})
	read := []string{auth.PATScopeMCPRead}
	ownerA := mintScopedPATDirect(t, fx.UserID, read, wsA)
	ownerAny := mintScopedPATDirect(t, fx.UserID, read, "")
	memberA := mintScopedPATDirect(t, member, read, wsA)
	guestA := mintScopedPATDirect(t, guest, read, wsA)
	memberAny := mintScopedPATDirect(t, member, read, "")

	// call returns the tool's text and, when it succeeded, its decoded result.
	call := func(token, path string, args map[string]any) (string, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "list_runs", "arguments": args},
		})
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var env struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &env) != nil || len(env.Result.Content) != 1 {
			t.Fatalf("unexpected MCP response: status=%d body=%s", rec.Code, rec.Body)
		}
		text := env.Result.Content[0].Text
		if env.Result.IsError {
			return text, nil
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatal(err)
		}
		return text, out
	}
	ids := func(out map[string]any) []string {
		t.Helper()
		if out == nil {
			t.Fatal("list_runs failed")
		}
		var got []string
		for _, run := range out["runs"].([]any) {
			got = append(got, run.(map[string]any)["id"].(string))
		}
		return got
	}
	pathA := "/w/" + slugA + "/mcp"

	t.Run("returns only run facts and usage", func(t *testing.T) {
		for _, args := range []map[string]any{{"issue": issue}, {"agent_id": shared}} {
			text, out := call(ownerA, pathA, args)
			if out == nil {
				t.Fatalf("%v: %s", args, text)
			}
			if got := ids(out); got[0] != runs[0] {
				t.Fatalf("%v: first run = %s, want %s", args, got[0], runs[0])
			}
			if strings.Contains(text, secret) {
				t.Fatalf("%v: result leaks run content: %s", args, text)
			}
			run := out["runs"].([]any)[0].(map[string]any)
			want := []string{"agent_id", "completed_at", "created_at", "failure_reason", "id", "started_at", "status", "usage"}
			if got := slices.Sorted(maps.Keys(run)); !slices.Equal(got, want) {
				t.Fatalf("%v: run fields = %v, want %v", args, got, want)
			}
			if run["agent_id"] != shared || run["status"] != "failed" || run["failure_reason"] != "timeout" {
				t.Fatalf("%v: run = %v", args, run)
			}
			var usage []string
			for _, row := range run["usage"].([]any) {
				line, _ := json.Marshal(row)
				usage = append(usage, string(line))
			}
			slices.Sort(usage) // the two lists do not promise one row order
			if got := strings.Join(usage, "\n"); got != `{"cache_read_tokens":30,"cache_write_tokens":40,"input_tokens":10,"model":"model-a","output_tokens":20,"provider":"test"}`+"\n"+
				`{"cache_read_tokens":31,"cache_write_tokens":41,"input_tokens":11,"model":"model-b","output_tokens":21,"provider":"test"}`+"\n"+
				`{"cache_read_tokens":32,"cache_write_tokens":42,"input_tokens":12,"model":"model-a","output_tokens":22,"provider":"test-2"}` {
				t.Errorf("%v: usage = %s", args, got)
			}
		}
	})

	t.Run("pages through every run once", func(t *testing.T) {
		for name, args := range map[string]map[string]any{"issue": {"issue": issue}, "agent": {"agent_id": shared}} {
			args["limit"] = 1
			var got []string
			for range 10 {
				_, out := call(ownerA, pathA, args)
				got = append(got, ids(out)...)
				if out["next_cursor"] == nil {
					break
				}
				args["cursor"] = out["next_cursor"]
			}
			if len(got) != 4 || !slices.Equal(got[:3], runs) {
				t.Fatalf("%s: paged runs = %v, want %v and one older", name, got, runs)
			}
		}
	})

	t.Run("refuses unclear arguments", func(t *testing.T) {
		for _, args := range []map[string]any{
			{},
			{"issue": issue, "agent_id": shared},
			{"issue": issue, "cursor": runB},
			{"agent_id": shared, "cursor": "nonsense"},
			{"agent_id": "../issues"},
		} {
			if text, out := call(ownerA, pathA, args); out != nil {
				t.Fatalf("%v succeeded: %s", args, text)
			}
		}
	})

	t.Run("another workspace", func(t *testing.T) {
		for name, tc := range map[string]struct {
			token, path string
			args        map[string]any
		}{
			"limited token, other workspace's URL":       {ownerA, "/w/" + slugB + "/mcp", map[string]any{"issue": issueB}},
			"limited token, workspace argument":          {ownerA, "/mcp", map[string]any{"workspace": slugB, "agent_id": agentB}},
			"limited token, other workspace's issue":     {ownerA, "/mcp", map[string]any{"issue": issueB}},
			"limited token, other workspace's agent":     {ownerA, "/mcp", map[string]any{"agent_id": agentB}},
			"unlimited token, issue of another one":      {ownerAny, pathA, map[string]any{"issue": issueB}},
			"unlimited token, agent of another one":      {ownerAny, pathA, map[string]any{"agent_id": agentB}},
			"unlimited token of someone not a member":    {memberAny, "/mcp", map[string]any{"workspace": slugB, "issue": issueB}},
			"unlimited token, not a member, URL and run": {memberAny, "/w/" + slugB + "/mcp", map[string]any{"agent_id": agentB}},
		} {
			if text, out := call(tc.token, tc.path, tc.args); out != nil || strings.Contains(text, runB) {
				t.Errorf("%s: returned %s", name, text)
			}
		}
		// The same request succeeds where the token reaches, so the refusals
		// above are about access.
		if _, out := call(ownerAny, "/mcp", map[string]any{"workspace": slugB, "issue": issueB}); !slices.Equal(ids(out), []string{runB}) {
			t.Errorf("owner's runs in B = %v, want %s", out, runB)
		}
	})

	t.Run("private agent and private project", func(t *testing.T) {
		if text, out := call(memberA, pathA, map[string]any{"agent_id": private}); out != nil || strings.Contains(text, privateRun) {
			t.Errorf("a member read a private agent's runs: %s", text)
		}
		if _, out := call(ownerA, pathA, map[string]any{"agent_id": private}); !slices.Equal(ids(out), []string{privateRun}) {
			t.Errorf("owner's view of the private agent = %v", out)
		}
		if text, out := call(memberA, pathA, map[string]any{"issue": hiddenIssue}); out != nil {
			t.Errorf("a member read runs of a hidden issue: %s", text)
		}
		if _, out := call(memberA, pathA, map[string]any{"agent_id": shared}); len(ids(out)) != 4 {
			t.Errorf("member's view of the shared agent = %v", out)
		}
		if text, out := call(guestA, pathA, map[string]any{"agent_id": shared}); out != nil {
			t.Errorf("a guest read an agent's runs: %s", text)
		}
		if text, out := call(guestA, pathA, map[string]any{"issue": issue}); out != nil {
			t.Errorf("a guest read runs outside its projects: %s", text)
		}
		// As on the issue page, a visible issue lists every run on it.
		if _, out := call(memberA, pathA, map[string]any{"issue": issue}); !slices.Equal(ids(out), append(slices.Clone(runs), privateRun)) {
			t.Errorf("member's view of the issue = %v", out)
		}
	})
}
