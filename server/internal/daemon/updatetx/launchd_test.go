//go:build unix

package updatetx

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type agent struct {
	Launchd
	plist  map[string]any
	health map[string]any
	loaded bool
	from   string // the plist launchctl says it loaded
	calls  []string
}

// newAgent is a correctly set up LaunchAgent with a ready, idle daemon, on a
// build whose launchd adapter counts as verified.
func newAgent(t *testing.T) *agent {
	t.Helper()
	root := t.TempDir()
	live, pinned := filepath.Join(root, "multica"), filepath.Join(root, "guard")
	for _, name := range []string{live, pinned} {
		if err := os.WriteFile(name, []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	a := &agent{loaded: true, from: filepath.Join(root, "daemon.plist")}
	a.plist = map[string]any{
		"Label":                "ai.example.daemon",
		"ProgramArguments":     []string{pinned, "daemon", "update-guard", "--journal", root, "--live", live, "--", live, "daemon", "start", "--foreground"},
		"EnvironmentVariables": map[string]string{"MULTICA_DAEMON_UPDATE_JOURNAL": root},
	}
	a.health = map[string]any{"status": "running", "pid": 42, "active_task_count": 0, "update_ready": root, "update_work_settled": true}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(a.health)
	}))
	a.Launchd = Launchd{Label: "ai.example.daemon", Plist: a.from, Health: server.URL, Journal: root, Live: live, Guard: pinned}
	oldCtl, oldUtil, oldAlive, oldPoll, oldVerified := launchctl, plutil, groupAlive, pollEvery, launchdVerified
	t.Cleanup(func() {
		server.Close()
		launchctl, plutil, groupAlive, pollEvery, launchdVerified = oldCtl, oldUtil, oldAlive, oldPoll, oldVerified
	})
	pollEvery, launchdVerified = time.Millisecond, true
	groupAlive = func(int) bool { return false }
	plutil = func(context.Context, string) ([]byte, error) { return json.Marshal(a.plist) }
	launchctl = func(_ context.Context, args ...string) ([]byte, error) {
		a.calls = append(a.calls, args[0])
		switch {
		case args[0] == "print" && !a.loaded:
			return []byte(`Could not find service "ai.example.daemon" in domain for user gui: 501`), errors.New("exit status 113")
		case args[0] == "print":
			return []byte("gui/501/ai.example.daemon = {\n\tpath = " + a.from + "\n\tstate = running\n\tpid = 42\n}\n"), nil
		case args[0] == "bootout":
			a.loaded = false
		case args[0] == "bootstrap":
			a.loaded = true
		}
		return nil, nil
	}
	return a
}

// No macOS host has run this adapter, so the shipped build refuses launchd.
func TestLaunchdPreflightRefusesUntilVerifiedOnMacOS(t *testing.T) {
	if launchdVerified {
		t.Fatal("launchd must stay refused until a macOS host has verified it")
	}
	a := newAgent(t)
	launchdVerified = false
	if err := a.Preflight(context.Background()); err == nil || len(a.calls) != 0 {
		t.Fatalf("unverified = %v, calls %v", err, a.calls)
	}
}

func TestLaunchdPreflightRefusesAnUnsafeInstallation(t *testing.T) {
	if err := newAgent(t).Preflight(context.Background()); err != nil {
		t.Fatalf("correct installation: %v", err)
	}
	arg := func(i int, value string) func(*agent) {
		return func(a *agent) { a.plist["ProgramArguments"].([]string)[i] = value }
	}
	for name, breakIt := range map[string]func(*agent){
		"job not loaded":              func(a *agent) { a.loaded = false },
		"loaded from another plist":   func(a *agent) { a.from = "/elsewhere.plist" },
		"plist for another label":     func(a *agent) { a.plist["Label"] = "ai.example.other" },
		"no launch guard":             func(a *agent) { a.plist["ProgramArguments"] = []string{a.Live, "daemon", "start"} },
		"guard run by the candidate":  func(a *agent) { arg(0, a.Live)(a); a.Guard = "" },
		"guard is not the helper":     func(a *agent) { a.Guard = a.Live },
		"guard for another journal":   arg(4, "/elsewhere"),
		"guard starts another binary": arg(8, "/usr/bin/other"),
		"program overrides arguments": func(a *agent) { a.plist["Program"] = "/usr/bin/other" },
		"children outlive the job":    func(a *agent) { a.plist["AbandonProcessGroup"] = true },
		"daemon not told the journal": func(a *agent) { delete(a.plist, "EnvironmentVariables") },
		"another daemon answers":      func(a *agent) { a.health["pid"] = 7 },
		"daemon cannot acknowledge":   func(a *agent) { delete(a.health, "update_ready") },
	} {
		a := newAgent(t)
		breakIt(a)
		if err := a.Preflight(context.Background()); err == nil || errors.Is(err, ErrNotIdle) {
			t.Errorf("%s: %v", name, err)
		}
	}
	a := newAgent(t)
	a.health["active_task_count"] = 1
	if err := a.Preflight(context.Background()); !errors.Is(err, ErrNotIdle) {
		t.Errorf("task running: %v", err)
	}
}

func TestLaunchdStopWaitsForTheJobAndItsProcessGroup(t *testing.T) {
	a := newAgent(t)
	alive := true
	groupAlive = func(pid int) bool { return pid == 42 && alive }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := a.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("processes left behind: %v", err)
	}
	a.loaded, alive = true, false
	if err := a.Stop(context.Background()); err != nil || a.loaded {
		t.Fatalf("stop = %v, loaded %v", err, a.loaded)
	}
	a.calls = nil // stopping a stopped job is not a failure
	if err := a.Stop(context.Background()); err != nil || slices.Contains(a.calls, "bootout") {
		t.Fatalf("stopped job = %v, calls %v", err, a.calls)
	}
}

// A retry, possibly by a later helper, still waits for the group the first stop
// could not prove empty, although launchd has forgotten the job.
func TestLaunchdStopRetryStillSeesTheSurvivingGroup(t *testing.T) {
	a := newAgent(t)
	alive := true
	groupAlive = func(pid int) bool { return pid == 42 && alive }
	stop := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		return a.Launchd.Stop(ctx) // a copy: nothing is remembered in memory
	}
	for attempt := range 3 {
		if err := stop(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("stop %d with group 42 alive: %v", attempt+1, err)
		}
	}
	alive = false
	if err := stop(); err != nil {
		t.Fatalf("retry after the group exited: %v", err)
	}
	alive = true // the number is reused once the stop has been proven
	if err := stop(); err != nil {
		t.Fatalf("a proven stop must be forgotten: %v", err)
	}
}

func TestLaunchdStopRefusesAnUnreadableGroupRecord(t *testing.T) {
	a := newAgent(t)
	if err := os.WriteFile(filepath.Join(a.Journal, groupFile), []byte("42 nonsense"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Stop(context.Background()); err == nil || slices.Contains(a.calls, "bootout") {
		t.Fatalf("stop = %v, calls %v", err, a.calls)
	}
}

// Recovery starts the daemon without knowing whether it still runs.
func TestLaunchdStartLoadsOnlyAnUnloadedJob(t *testing.T) {
	a := newAgent(t)
	for loaded, want := range map[bool]string{false: "bootstrap", true: "kickstart"} {
		a.loaded, a.calls = loaded, nil
		if err := a.Start(context.Background()); err != nil || !slices.Equal(a.calls, []string{"print", want}) {
			t.Errorf("loaded %v: %v %v", loaded, err, a.calls)
		}
	}
	launchctl = func(context.Context, ...string) ([]byte, error) {
		return []byte("no domain"), errors.New("exit status 125")
	}
	if err := a.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "no domain") {
		t.Errorf("unreadable job = %v", err)
	}
}
