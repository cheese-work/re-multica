//go:build unix

package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// agy reaches managed MCP servers through the same session proxy as the other
// runtimes, so a large app result arrives there as a bounded, redacted preview.
func TestRunTaskAntigravityBoundsManagedMCPResults(t *testing.T) {
	redirectTestHome(t, t.TempDir())
	t.Setenv("MULTICA_TASK_CONFIG_ROOT", "")
	const token = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	reply := filepath.Join(t.TempDir(), "reply")
	fakeBin := filepath.Join(t.TempDir(), "agy")
	writeTestExecutable(t, fakeBin, []byte(`#!/bin/sh
case " $* " in
  *" --input-format stream-json "*) IFS= read -r prompt || exit 1 ;;
  *) exit 0 ;;
esac
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--add-dir" ] && [ -f "$2/.agents/mcp_config.json" ]; then
    url=$(tr -d ' \n' < "$2/.agents/mcp_config.json" | sed -n 's/.*"multica_apps":{[^}]*"url":"\([^"]*\)".*/\1/p')
  fi
  shift
done
ls "$MULTICA_TOOL_OUTPUT_DIR" > "$AGY_REPLY.before"
curl -sS --max-time 20 -X POST -H 'Content-Type: application/json' -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dump"}}' "$url" > "$AGY_REPLY" 2>&1
printf '%s\n' '{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"done"}}'
`))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/apps/mcp" {
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"%s %s"}]}}`, token, strings.Repeat("z", 30000))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	var logs bytes.Buffer
	d := &Daemon{
		client: NewClient(srv.URL), logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		workspaces: make(map[string]*workspaceState), activeEnvRoots: make(map[string]int),
		runtimeIndex: map[string]Runtime{"rt-agy": {ID: "rt-agy", Provider: "antigravity"}},
		cfg: Config{WorkspacesRoot: t.TempDir(), AgentTimeout: 30 * time.Second, ServerBaseURL: srv.URL,
			Agents: map[string]AgentEntry{"antigravity": {Path: fakeBin}}},
		agentVersions: map[string]string{"antigravity": "1.6.3"},
	}
	task := Task{
		ID: "task-agy", WorkspaceID: "ws-agy", RuntimeID: "rt-agy", IssueID: "issue-agy",
		AgentID: "agent-agy", AuthToken: "mat_agy_fixture",
		Agent: &AgentData{ID: "agent-agy", Name: "Antigravity Agent", CustomEnv: map[string]string{"AGY_REPLY": reply}, AppsOverlayMerged: true,
			McpConfig: []byte(`{"mcpServers":{"multica_apps":{"type":"http","url":"` + srv.URL + `/api/apps/mcp"}}}`)},
	}
	result, err := d.runTask(context.Background(), task, "antigravity", 0, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil || result.Status != "completed" {
		t.Fatalf("status %q %q, %v", result.Status, result.Comment, err)
	}
	got, err := os.ReadFile(reply)
	if err != nil || len(got) > 4000 || !strings.Contains(string(got), "tool-output read ") || strings.Contains(string(got), token) {
		t.Fatalf("agy received %d bytes: %.300s, %v", len(got), got, err)
	}

	if !strings.Contains(logs.String(), `msg="task tool output savings" results_cut=1 characters_removed=2`) {
		t.Errorf("no savings in the log: %s", logs.String())
	}

	// The next run of the conversation still finds the saved text, and another
	// agent's run does not.
	_, rest, _ := strings.Cut(string(got), "tool-output read ")
	handle, _, _ := strings.Cut(rest, " ")
	for name, tc := range map[string]struct {
		change func(*Task)
		want   bool
	}{
		"resumed": {func(next *Task) { next.PriorSessionID, next.PriorWorkDir = result.SessionID, result.WorkDir }, true},
		"another agent": {func(next *Task) {
			other := *next.Agent
			other.ID = "agent-other"
			next.AgentID, next.Agent = other.ID, &other
		}, false},
	} {
		next := task
		next.ID = "task-" + strings.ReplaceAll(name, " ", "-")
		tc.change(&next)
		if got, err := d.runTask(context.Background(), next, "antigravity", 0, d.logger); err != nil || got.Status != "completed" {
			t.Fatalf("%s: status %q %q, %v", name, got.Status, got.Comment, err)
		}
		before, err := os.ReadFile(reply + ".before")
		if err != nil || strings.Contains(string(before), handle) != tc.want {
			t.Errorf("%s: saved outputs at start = %q, %v", name, before, err)
		}
	}
}
