package daemon

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// A warm Managed Bot session without the dynamic gh proxy (static-token relay
// fallback) runs gh through the generated warm relay with the gh guard on.
// The relay must resolve the real gh, not the guard shim that is already
// first on PATH: otherwise relay -> guard -> relay loops and a valid PR never
// reaches GitHub. Invalid titles reach gh zero times on both the PATH `gh` and
// $MULTICA_GH_PATH; each valid [merge] reaches gh exactly once, across two
// turns of one warm process.
func TestRunTaskWarmManagedGHRelayWithGHGuardReachesRealGH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixtures")
	}
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Skip("needs coreutils timeout to bound a relay loop")
	}
	t.Setenv(ghGuardEnv, "")
	t.Setenv(prTitleStrategyEnv, "")
	redirectTestHome(t, t.TempDir())

	// The real CLI, so the generated relay and `multica gh-guard` run their
	// production code.
	realMulticaBin := filepath.Join(t.TempDir(), "multica")
	buildCmd := exec.Command("go", "build", "-ldflags=-s -w", "-o", realMulticaBin, "../../cmd/multica")
	buildCmd.Env = append(os.Environ(), testGoBuildCacheEnv...)
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ../../cmd/multica: %v\n%s", err, out)
	}
	origResolve := resolveSelfExecutable
	t.Cleanup(func() { resolveSelfExecutable = origResolve })
	resolveSelfExecutable = func() (string, error) { return realMulticaBin, nil }

	captureDir := t.TempDir()
	fakeBinDir := t.TempDir()
	writeTestExecutable(t, filepath.Join(fakeBinDir, "gh"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \""+captureDir+"/gh-calls.log\"\n"))
	t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// A product checkout whose PR base is origin/main, as gh pr create needs.
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"commit", "-q", "--allow-empty", "-m", "base"},
		{"update-ref", "refs/remotes/origin/main", "HEAD"},
		{"symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main"},
	} {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "github/repo-token") {
			_, _ = w.Write([]byte(`{"managed":true,"token":"ghs_managed"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer apiSrv.Close()

	// Each gh call is bounded, so a relay loop shows up as a timeout with no
	// gh call instead of hanging the test.
	fakeClaude := filepath.Join(t.TempDir(), "claude")
	writeTestExecutable(t, fakeClaude, []byte(`#!/bin/sh
cap="`+captureDir+`"
run() {
  out="$cap/$1.txt"; shift
  timeout 15 "$@" > "$out" 2>&1
  echo "rc=$?" >> "$out"
}
turn=0
while IFS= read -r line; do
  [ -z "$line" ] && continue
  turn=$((turn + 1))
  echo "$$" >> "$cap/pids.log"
  cd "`+repo+`"
  if [ "$turn" = 1 ]; then
    run invalid-path gh pr create --title "fix(x): y (RC-1)" --body x
    run invalid-managed "$MULTICA_GH_PATH" pr create --title "[squash] fix(x): y [merge]" --body x
    run valid-path gh pr create --draft --title "fix(x): y (RC-1) [merge]" --body "Closes RC-1"
  else
    run valid-managed "$MULTICA_GH_PATH" pr create --draft --title "fix(x): y (RC-2) [merge]" --body "Closes RC-2"
  fi
  printf '%s\n' '{"type":"result","subtype":"success","session_id":"guard-relay-1","result":"ok"}'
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
		client:          NewClient(apiSrv.URL),
		logger:          logger,
		warmPool:        pool,
		sessionMCPProxy: newDaemonSessionMCPProxy(true, logger),
		workspaces:      make(map[string]*workspaceState),
		activeEnvRoots:  make(map[string]int),
		cfg: Config{
			WorkspacesRoot: workspacesRoot,
			AgentTimeout:   90 * time.Second,
			ServerBaseURL:  apiSrv.URL,
			Agents:         map[string]AgentEntry{"claude": {Path: fakeClaude}},
		},
	}
	defer d.closeSessionMCPProxy()

	makeTask := func(taskID, priorSession, priorWorkDir string) Task {
		return Task{
			ID:                   taskID,
			AuthToken:            "mat_" + taskID,
			WorkspaceID:          "ws-guard-relay",
			RuntimeID:            "rt-guard-relay",
			IssueID:              "issue-guard-relay-1",
			AgentID:              "agent-guard-relay-1",
			PriorSessionID:       priorSession,
			PriorWorkDir:         priorWorkDir,
			AgentGitIdentityMode: "bot",
			Repos:                []RepoData{{URL: "https://github.com/example/repo"}},
			Agent:                &AgentData{ID: "agent-guard-relay-1", Name: "BotAgent"},
		}
	}
	res1, err := d.runTask(t.Context(), makeTask("guard-relay-1", "", ""), "claude", 0, logger)
	if err != nil || res1.Status != "completed" {
		t.Fatalf("turn 1 failed: %q %v", res1.Status, err)
	}
	res2, err := d.runTask(t.Context(), makeTask("guard-relay-2", res1.SessionID, res1.WorkDir), "claude", 0, logger)
	if err != nil || res2.Status != "completed" {
		t.Fatalf("turn 2 failed: %q %v", res2.Status, err)
	}

	read := func(name string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(captureDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return string(raw)
	}
	if pids := strings.Fields(read("pids.log")); len(pids) != 2 || pids[0] != pids[1] {
		t.Fatalf("expected one warm process for both turns, got pids=%v", pids)
	}
	for _, name := range []string{"invalid-path", "invalid-managed"} {
		if out := read(name + ".txt"); !strings.Contains(out, "[squash] or [merge]") || strings.Contains(out, "rc=0") {
			t.Fatalf("%s: want a refusal before gh, got %q", name, out)
		}
	}
	for _, name := range []string{"valid-path", "valid-managed"} {
		if out := read(name + ".txt"); !strings.HasSuffix(strings.TrimSpace(out), "rc=0") {
			t.Fatalf("%s: want gh to run and exit 0, got %q (rc=124 is a relay loop cut by timeout)", name, out)
		}
	}
	calls, _ := os.ReadFile(filepath.Join(captureDir, "gh-calls.log"))
	want := "pr create --draft --title fix(x): y (RC-1) [merge] --body Closes RC-1\npr create --draft --title fix(x): y (RC-2) [merge] --body Closes RC-2\n"
	if string(calls) != want {
		t.Fatalf("real gh calls = %q; want each valid [merge] exactly once and no invalid title:\n%s", calls, want)
	}
}
