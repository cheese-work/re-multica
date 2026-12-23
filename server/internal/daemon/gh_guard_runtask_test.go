package daemon

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// With the gh guard on, consecutive turns of one session still reuse the warm
// process: the guard lives in one daemon-wide directory, so PATH and the guard
// variables are identical across tasks, and `gh` resolves to that guard.
func TestRunTaskGHGuardKeepsWarmPoolReuse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script agent fixture is POSIX-only")
	}
	t.Setenv(ghGuardEnv, "")
	redirectTestHome(t, t.TempDir())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	captureDir := t.TempDir()
	fakeClaude := filepath.Join(t.TempDir(), "claude")
	writeTestExecutable(t, fakeClaude, []byte(`#!/bin/sh
while IFS= read -r line; do
  [ -z "$line" ] && continue
  echo "$$" >> "`+captureDir+`/pids.log"
  command -v gh >> "`+captureDir+`/gh.log"
  printf '%s\n' "$MULTICA_GH_GUARD_DIR" >> "`+captureDir+`/guard.log"
  printf '%s\n' '{"type":"result","subtype":"success","session_id":"guard-sess-1","result":"ok"}'
done
`))

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool := agent.NewWarmSessionPool(agent.WarmSessionPoolConfig{IdleTTL: time.Minute, MaxIdle: 4, Logger: logger})
	defer pool.Close()

	workspacesRoot := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(workspacesRoot); err == nil {
		workspacesRoot = resolved
	}
	d := &Daemon{
		client:          NewClient(srv.URL),
		logger:          logger,
		warmPool:        pool,
		sessionMCPProxy: newDaemonSessionMCPProxy(true, logger),
		workspaces:      make(map[string]*workspaceState),
		activeEnvRoots:  make(map[string]int),
		cfg: Config{
			WorkspacesRoot: workspacesRoot,
			AgentTimeout:   10 * time.Second,
			ServerBaseURL:  srv.URL,
			Agents:         map[string]AgentEntry{"claude": {Path: fakeClaude}},
		},
	}
	defer d.closeSessionMCPProxy()

	makeTask := func(taskID, priorSession, priorWorkDir string) Task {
		return Task{
			ID:             taskID,
			AuthToken:      "mat_" + taskID,
			WorkspaceID:    "ws-guard",
			RuntimeID:      "rt-guard",
			IssueID:        "issue-guard-1",
			AgentID:        "agent-guard-1",
			PriorSessionID: priorSession,
			PriorWorkDir:   priorWorkDir,
			Agent:          &AgentData{ID: "agent-guard-1", Name: "GuardAgent"},
		}
	}

	res1, err := d.runTask(t.Context(), makeTask("guard-1", "", ""), "claude", 0, logger)
	if err != nil || res1.Status != "completed" {
		t.Fatalf("turn 1 failed: %q %v", res1.Status, err)
	}
	res2, err := d.runTask(t.Context(), makeTask("guard-2", res1.SessionID, res1.WorkDir), "claude", 0, logger)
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
	if pids := read("pids.log"); len(pids) != 2 || pids[0] != pids[1] {
		t.Fatalf("expected warm reuse of one process with the gh guard on, got pids=%v", pids)
	}
	wantDir := filepath.Join(workspacesRoot, ".multica-gh-guard")
	for i, dir := range read("guard.log") {
		if dir != wantDir {
			t.Fatalf("turn %d: MULTICA_GH_GUARD_DIR = %q, want the daemon-wide %q", i+1, dir, wantDir)
		}
	}
	for i, gh := range read("gh.log") {
		if gh != filepath.Join(wantDir, "gh") {
			t.Fatalf("turn %d: gh resolves to %q, want the guard shim first on PATH", i+1, gh)
		}
	}
}
