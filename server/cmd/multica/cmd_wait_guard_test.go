package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type fakeWaitParent struct {
	command string
	killed  int
}

func (p *fakeWaitParent) guard(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code, err := waitGuard(args, mapEnv(env), func() string { return p.command }, func() { p.killed++ }, &stdout, &stderr)
	if err != nil {
		t.Fatalf("waitGuard(%q): %v", args, err)
	}
	return code, stdout.String(), stderr.String()
}

func TestWaitGuardRefusesLongSleepsWatchAndPollLoops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shims only")
	}
	root := t.TempDir()
	guardDir, realDir := filepath.Join(root, "guard"), filepath.Join(root, "real")
	for _, dir := range []string{guardDir, realDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The guard's own shims come first on PATH and must never run again.
	writeGHFixture(t, filepath.Join(guardDir, "sleep"), "#!/bin/sh\necho shim-recursed\nexit 99\n")
	writeGHFixture(t, filepath.Join(realDir, "sleep"), "#!/bin/sh\necho real-sleep \"$@\"\nexit 4\n")
	writeGHFixture(t, filepath.Join(realDir, "watch"), "#!/bin/sh\necho real-watch\n")
	writeGHFixture(t, filepath.Join(realDir, "timeout"), "#!/bin/sh\necho real-timeout \"$@\"\n")
	env := map[string]string{"PATH": guardDir + string(os.PathListSeparator) + realDir, "MULTICA_GH_GUARD_DIR": guardDir}

	for _, tc := range []struct {
		name, parent string
		args         []string
		kill         int
	}{
		{"long sleep", "", []string{"--", "sleep", "30"}, 0},
		{"watch", "", []string{"--", "watch", "-n", "5", "gh", "pr", "checks", "1"}, 0},
		{"poll loop in the agent's shell", "/bin/bash -c while true; do gh pr checks 1; sleep 5; done", []string{"--", "sleep", "5"}, 1},
		{"login shell loop", "-bash -lc until curl -sf x; do sleep 2; done", []string{"--", "sleep", "2"}, 1},
		{"long timeout around a wait", "", []string{"--", "timeout", "120", "kubectl", "wait", "pod/web"}, 0},
	} {
		p := &fakeWaitParent{command: tc.parent}
		code, stdout, stderr := p.guard(t, env, tc.args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "multica issue wakeup create") || p.killed != tc.kill {
			t.Errorf("%s: code=%d stdout=%q stderr=%q killed=%d; want refusal (exit 2) with a wakeup hint and %d parent stop", tc.name, code, stdout, stderr, p.killed, tc.kill)
		}
	}

	for _, tc := range []struct{ name, parent string }{
		{"no parent", ""},
		{"script file", "/bin/bash ./scripts/wait-for-db.sh"},
		{"non-shell parent", "node /opt/agent.js while true; do sleep 5; done"},
	} {
		p := &fakeWaitParent{command: tc.parent}
		code, stdout, _ := p.guard(t, env, "--", "sleep", "5")
		if code != 4 || stdout != "real-sleep 5\n" || p.killed != 0 {
			t.Errorf("%s: code=%d stdout=%q killed=%d; want the real sleep once with its exit code", tc.name, code, stdout, p.killed)
		}
	}

	// A zero-only loop must reach the real tool without stopping its shell.
	pzero := &fakeWaitParent{command: "/bin/bash -c for item in a b; do sleep 0; done"}
	if code, stdout, _ := pzero.guard(t, env, "--", "sleep", "0"); code != 4 || stdout != "real-sleep 0\n" || pzero.killed != 0 {
		t.Errorf("zero sleep: code=%d stdout=%q killed=%d; want pass-through", code, stdout, pzero.killed)
	}

	// A timeout around ordinary work runs the real timeout.
	if code, stdout, _ := (&fakeWaitParent{}).guard(t, env, "--", "timeout", "600", "go", "test"); code != 0 || stdout != "real-timeout 600 go test\n" {
		t.Errorf("timeout around a build: code=%d stdout=%q; want the real timeout", code, stdout)
	}

	// Outside a task (no guard marker or shim on PATH) nothing is refused.
	env = map[string]string{"PATH": realDir}
	p := &fakeWaitParent{command: "bash -c while true; do sleep 30; done"}
	if code, stdout, _ := p.guard(t, env, "--", "sleep", "30"); code != 4 || stdout != "real-sleep 30\n" || p.killed != 0 {
		t.Fatalf("outside a task: code=%d stdout=%q killed=%d; want pass-through", code, stdout, p.killed)
	}
}

func TestWaitGuardParentCommandReadsTheRealParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX only")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got := processCommandLine(os.Getpid()); !strings.Contains(got, filepath.Base(self)) {
		t.Fatalf("processCommandLine(self) = %q; want it to name %s", got, filepath.Base(self))
	}
	if got := processCommandLine(-1); got != "" {
		t.Fatalf("unknown process: %q, want empty (fail open)", got)
	}
}
