package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// The managed gh entry points run gh without the PATH guard shim: agents are
// told to call $MULTICA_GH_PATH (`multica repo gh-proxy` on the dynamic proxy)
// or `multica gh`, and warm Managed Bot sessions call the gh relay. Each must
// apply the agent PR rules before any auth request or gh call, in cold runs
// (credentials in the environment) and warm runs (credentials in the task env
// file), and leave runs without the daemon's guard marker unchanged.
func TestManagedGHEntryPointsApplyAgentPRRules(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake gh; the rules themselves are covered in internal/prtitle and internal/repoleak")
	}
	root := t.TempDir()
	fakeGH := filepath.Join(root, "real-gh")
	calls := filepath.Join(root, "gh-calls")
	writeGHFixture(t, fakeGH, "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \""+calls+"\"\n")

	var authCalls atomic.Int32
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repo/gh-auth" {
			authCalls.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		var req ghProxyAuthRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Draft != nil {
			_, _ = w.Write([]byte(`{"mode":"draft","draft":{"checked":true}}`))
			return
		}
		_, _ = w.Write([]byte(`{"mode":"bot","token":"ghs_bot"}`))
	}))
	t.Cleanup(daemon.Close)
	daemonPort := strings.TrimPrefix(daemon.URL, "http://127.0.0.1:")

	git := newProductRepo(t, filepath.Join(root, "product"))
	git("checkout", "-q", "-b", "leak")
	leak := filepath.Join(root, "product", ".github", "workflows", "pr-title-strategy.yml")
	if err := os.MkdirAll(filepath.Dir(leak), 0o755); err != nil {
		t.Fatal(err)
	}
	writeGHFixture(t, leak, "name: PR title strategy\non: pull_request\njobs:\n  t:\n    runs-on: ubuntu-latest\n    steps:\n      - if: ${{ !contains(github.event.pull_request.title, '[squash]') }}\n        run: exit 1\n")
	git("add", "-A")
	git("commit", "-q", "-m", "leak")
	git("checkout", "-q", "main")

	taskEnvFile := filepath.Join(root, "task-env.json")
	payload, _ := json.Marshal(map[string]any{"active": true, "env": map[string]string{"MULTICA_TOKEN": "mat_warm", "GH_TOKEN": "ghs_warm"}})
	if err := os.WriteFile(taskEnvFile, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	// Every variable an entry point reads, reset per case so cases stay apart.
	baseEnv := func() {
		for _, key := range []string{
			"MULTICA_GH_GUARD_DIR", "MULTICA_GH_GUARD_TITLES", "MULTICA_DAEMON_PORT", "MULTICA_TOKEN",
			"MULTICA_REAL_GH_PATH", agent.ManagedGHPathEnv, agent.ManagedGHProxyEnv, agent.ManagedGHAuthEnv,
			agent.ManagedGHRealBinEnv, agent.TaskEnvFileEnv, "GH_TOKEN", "GH_REPO",
		} {
			t.Setenv(key, "")
		}
		t.Setenv("MULTICA_REAL_GH_PATH", fakeGH)
		t.Setenv(agent.ManagedGHRealBinEnv, fakeGH)
	}
	proxyCold := func() {
		t.Setenv("MULTICA_DAEMON_PORT", daemonPort)
		t.Setenv("MULTICA_TOKEN", "mat_cold")
		t.Setenv(agent.ManagedGHPathEnv, filepath.Join(root, ".multica-shims", "gh"))
		t.Setenv(agent.ManagedGHProxyEnv, "1")
	}
	proxyWarm := func() {
		proxyCold()
		t.Setenv(agent.TaskEnvFileEnv, taskEnvFile)
		// What main() does first in every warm invocation.
		if err := agent.ApplyTaskEnvFileOverlay(); err != nil {
			t.Fatal(err)
		}
	}
	relayCold := func() {
		t.Setenv("MULTICA_DAEMON_PORT", daemonPort)
		t.Setenv("MULTICA_TOKEN", "mat_cold")
		t.Setenv(agent.ManagedGHAuthEnv, "1")
		t.Setenv("GH_TOKEN", "ghs_cold")
	}
	relayWarm := func() {
		t.Setenv("MULTICA_DAEMON_PORT", daemonPort)
		t.Setenv(agent.ManagedGHAuthEnv, "1")
		t.Setenv(agent.TaskEnvFileEnv, taskEnvFile)
		if err := agent.ApplyTaskEnvFileOverlay(); err != nil {
			t.Fatal(err)
		}
	}
	viaProxy := func(args []string) error { return runRepoGHProxy(nil, append([]string{"--"}, args...)) }
	viaGHCommand := func(args []string) error { return ghCmd.RunE(ghCmd, args) }
	viaWarmRelay := func(args []string) error {
		var stderr bytes.Buffer
		if code := runGHRelayHelper(append([]string{fakeGH}, args...), &stderr); code != 0 {
			// The relay exits with a code and explains on stderr.
			return fmt.Errorf("exit %d: %s", code, strings.TrimSpace(stderr.String()))
		}
		return nil
	}

	entries := []struct {
		name  string
		setup func()
		run   func([]string) error
		auth  bool // the entry point asks the daemon for gh auth before running gh
	}{
		{"MULTICA_GH_PATH proxy, cold", proxyCold, viaProxy, true},
		{"MULTICA_GH_PATH proxy, warm", proxyWarm, viaProxy, true},
		{"multica gh on the proxy, warm", proxyWarm, viaGHCommand, true},
		{"multica gh relay, cold", relayCold, viaGHCommand, false},
		{"multica gh relay, warm", relayWarm, viaGHCommand, false},
		{"warm gh relay shim", relayWarm, viaWarmRelay, false},
	}
	cases := []struct {
		name, branch string
		guarded      bool
		args         []string
		refusal      string // "" means gh runs exactly once
	}{
		{"missing marker", "main", true, []string{"pr", "create", "--title", "fix(x): y (RC-1)", "--body", "x"}, "[squash] or [merge]"},
		{"dual marker", "main", true, []string{"pr", "create", "--title", "[squash] fix(x): y [merge]", "--body", "x"}, "[squash] or [merge]"},
		{"missing marker on edit", "main", true, []string{"pr", "edit", "7", "--title", "fix(x): y"}, "[squash] or [merge]"},
		{"agent rule added to workflows", "leak", true, []string{"pr", "create", "--title", "ci: x (RC-1) [merge]", "--body", "Closes RC-1"}, "pr-title-strategy.yml"},
		{"missing close line", "main", true, []string{"pr", "create", "--title", "fix(x): y (RC-1) [merge]", "--body", "x"}, "Closes RC-1"},
		{"ready-on-create", "main", true, []string{"pr", "create", "--title", "fix(x): y (RC-1) [merge]", "--body", "Closes RC-1"}, "--draft"},
		{"valid draft with merge marker", "main", true, []string{"pr", "create", "--draft", "--repo", "example/product", "--head", "main", "--base", "main", "--title", "fix(x): y (RC-1) [merge]", "--body", "Closes RC-1"}, ""},
		{"guard off on the daemon", "main", false, []string{"pr", "create", "--title", "fix(x): y (RC-1)", "--body", "x"}, ""},
	}
	for _, entry := range entries {
		for _, tc := range cases {
			t.Run(entry.name+"/"+tc.name, func(t *testing.T) {
				git("checkout", "-q", tc.branch)
				baseEnv()
				entry.setup()
				if tc.guarded {
					t.Setenv("MULTICA_GH_GUARD_DIR", filepath.Join(root, ".multica-gh-guard"))
					t.Setenv("MULTICA_GH_GUARD_TITLES", "required")
				}
				_ = os.Remove(calls)
				authBefore := authCalls.Load()

				err := entry.run(tc.args)
				got, _ := os.ReadFile(calls)
				auths := authCalls.Load() - authBefore
				if tc.refusal != "" {
					if err == nil || !strings.Contains(err.Error(), tc.refusal) || !strings.Contains(err.Error(), "before it contacted GitHub") {
						t.Fatalf("err = %v; want a refusal naming %q", err, tc.refusal)
					}
					if len(got) != 0 || auths != 0 {
						t.Fatalf("refused call still reached gh %q or daemon auth %d times", got, auths)
					}
					return
				}
				if err != nil {
					t.Fatalf("err = %v; want gh to run", err)
				}
				if want := strings.Join(tc.args, " ") + "\n"; string(got) != want {
					t.Fatalf("gh calls = %q; want exactly one call %q", got, want)
				}
				if isDraftCreate(tc.args) {
					if auths != 2 {
						t.Fatalf("draft auth calls = %d; want auth and reservation", auths)
					}
					return
				}
				if entry.auth && auths != 1 {
					t.Fatalf("daemon auth calls = %d; want 1", auths)
				}
			})
		}
	}
}
