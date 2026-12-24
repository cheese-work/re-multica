package daemon

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// runTask registers propose_agent_update on the daemon session MCP proxy. A
// warm session keeps one multica-task URL across turns, and each call through
// it submits with the turn's own task identity and token, never a former one.
func TestRunTaskProposalToolFollowsTheBoundTurnOnTheSessionProxy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script agent fixture is POSIX-only")
	}
	redirectTestHome(t, t.TempDir())

	var mu sync.Mutex
	var submissions, spoolDirs []string
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	proxy := newDaemonSessionMCPProxy(true, logger)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/config-proposals") {
			mu.Lock()
			submissions = append(submissions, r.Header.Get("Authorization")+" "+r.Header.Get("X-Task-ID"))
			dir, _ := proxy.toolOutputDirs.Load(r.Header.Get("X-Task-ID"))
			spoolDirs = append(spoolDirs, fmt.Sprint(dir))
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"p1","status":"pending"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	captureDir := t.TempDir()
	fakeClaude := filepath.Join(t.TempDir(), "claude")
	writeTestExecutable(t, fakeClaude, []byte(`#!/bin/sh
mcp_file=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--mcp-config" ]; then
    mcp_file="$2"
  fi
  shift
done
tool_url=$(sed -n 's/.*"multica-task":{"type":"http","url":"\([^"]*\)".*/\1/p' "$mcp_file")
while IFS= read -r line; do
  [ -z "$line" ] && continue
  echo "$$" >> "`+captureDir+`/pids.log"
  echo "$tool_url" >> "`+captureDir+`/urls.log"
  curl -sS -X POST -H "Content-Type: application/json" -d '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"propose_agent_update","arguments":{"agent_id":"`+proposalMCPTestAgent+`","model":"claude-sonnet-5-5","reason":"quota"}}}' "$tool_url" >> "`+captureDir+`/calls.log" 2>&1
  echo >> "`+captureDir+`/calls.log"
  printf '%s\n' '{"type":"result","subtype":"success","session_id":"proposal-sess-1","result":"ok"}'
done
`))

	pool := agent.NewWarmSessionPool(agent.WarmSessionPoolConfig{IdleTTL: time.Minute, MaxIdle: 4, Logger: logger})
	defer pool.Close()
	workspacesRoot := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(workspacesRoot); err == nil {
		workspacesRoot = resolved
	}
	pool.SetOnEvict(func(provider, sessionID string) {
		proxy.DetachSession(provider, sessionID)
	})
	d := &Daemon{
		client:          NewClient(srv.URL),
		logger:          logger,
		warmPool:        pool,
		sessionMCPProxy: proxy,
		workspaces:      make(map[string]*workspaceState),
		activeEnvRoots:  make(map[string]int),
		cfg: Config{
			WorkspacesRoot:   workspacesRoot,
			AgentTimeout:     10 * time.Second,
			ServerBaseURL:    srv.URL,
			AgentProposalMCP: true,
			Agents:           map[string]AgentEntry{"claude": {Path: fakeClaude}},
		},
	}
	defer d.closeSessionMCPProxy()

	makeTask := func(taskID, priorSession, priorWorkDir string) Task {
		return Task{
			ID:             taskID,
			AuthToken:      "mat_" + taskID,
			WorkspaceID:    "ws-proposal",
			RuntimeID:      "rt-proposal",
			IssueID:        "issue-proposal-1",
			AgentID:        "agent-proposal-1",
			PriorSessionID: priorSession,
			PriorWorkDir:   priorWorkDir,
			Agent:          &AgentData{ID: "agent-proposal-1", Name: "ProposalAgent"},
		}
	}
	res1, err := d.runTask(t.Context(), makeTask("proposal-1", "", ""), "claude", 0, logger)
	if err != nil || res1.Status != "completed" {
		t.Fatalf("turn 1 failed: %q %v", res1.Status, err)
	}
	res2, err := d.runTask(t.Context(), makeTask("proposal-2", res1.SessionID, res1.WorkDir), "claude", 0, logger)
	if err != nil || res2.Status != "completed" {
		t.Fatalf("turn 2 failed: %q %v", res2.Status, err)
	}

	read := func(name string) []string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(captureDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
	pids, urls := read("pids.log"), read("urls.log")
	if len(pids) != 2 || pids[0] != pids[1] {
		t.Fatalf("expected one warm process for both turns, got pids=%v", pids)
	}
	if len(urls) != 2 || urls[0] == "" || urls[0] != urls[1] || !strings.Contains(urls[0], "/task/") {
		t.Fatalf("expected one stable multica-task proxy route, got urls=%v (calls: %v)", urls, read("calls.log"))
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"Bearer mat_proposal-1 proposal-1", "Bearer mat_proposal-2 proposal-2"}
	if strings.Join(submissions, "|") != strings.Join(want, "|") {
		t.Fatalf("submissions = %v; want each turn's own identity %v (calls: %v)", submissions, want, read("calls.log"))
	}
	// While a turn runs, the proxy spools into that task's own directory, and
	// forgets it when the turn ends.
	if len(spoolDirs) != 2 || spoolDirs[0] == spoolDirs[1] || !strings.HasSuffix(spoolDirs[0], "tool-output") {
		t.Fatalf("spool directories = %v", spoolDirs)
	}
	proxy.toolOutputDirs.Range(func(task, dir any) bool {
		t.Errorf("finished task %v kept %v", task, dir)
		return true
	})
}
