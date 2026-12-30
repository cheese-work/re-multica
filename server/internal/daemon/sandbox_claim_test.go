package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/multica-ai/multica/server/pkg/agent"
)

func testSandboxLauncher(t *testing.T, name string) (string, func(string)) {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("rc-run", "#!/bin/sh\nexit 1\n")
	write("bin/"+name, "#!/bin/sh\nexec \"$(dirname \"$0\")/../rc-run\" "+name+" \"$@\"\n")
	return filepath.Join(root, "bin", name), func(state string) { write("rc-run.toml", "sandbox = \""+state+"\"\n") }
}

func TestSandboxClaim(t *testing.T) {
	t.Setenv("MULTICA_SANDBOX_REQUIRED", "true")
	t.Setenv("MULTICA_SANDBOX_PURPOSE", "")
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/daemon/tasks/claim" {
			requests = append(requests, r.URL.Path)
			_, _ = w.Write([]byte(`{"task":null}`))
			return
		}
		var req struct {
			IDs    []string `json:"runtime_ids"`
			Forced []string `json:"force_recheck_runtime_ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		requests = append(requests, req.IDs...)
		if !slices.Equal(req.IDs, req.Forced) {
			t.Errorf("forced %v, claimed %v", req.Forced, req.IDs)
		}
		_, _ = w.Write([]byte(`{"tasks":[{"id":"job","runtime_id":"wrapped"}]}`))
	}))
	defer srv.Close()
	path, configure := testSandboxLauncher(t, "agy")
	configure("on")
	d := New(Config{ServerBaseURL: srv.URL, Agents: map[string]AgentEntry{
		"antigravity": {Path: path}, "claude": {Path: filepath.Join(t.TempDir(), "missing")},
	}}, slog.New(slog.NewTextHandler(noopWriter{}, nil)))
	d.runtimeIndex["wrapped"] = Runtime{ID: "wrapped", Provider: "antigravity"}
	d.runtimeIndex["profile"] = Runtime{ID: "profile", Provider: "antigravity", ProfileID: "custom"}
	ids := []string{"wrapped", "profile", "gone"}
	for _, p := range []string{"opencode", "muse", "claude", "future"} {
		d.runtimeIndex[p] = Runtime{ID: p, Provider: p}
		ids = append(ids, p)
	}
	claim := func(want ...string) {
		t.Helper()
		requests = nil
		res, err := d.claimUnheld(t.Context(), ids, 1, ids)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(requests, want) {
			t.Fatalf("claim requests = %v, want %v", requests, want)
		}
		if len(want) == 0 && len(res.Tasks) != 0 {
			t.Fatal("blocked task reached dispatch")
		}
		if len(want) > 0 && !d.batchClaimUnsupported.Load() && (len(res.Tasks) != 1 || res.Tasks[0].ID != "job") {
			t.Fatal("missing task")
		}
	}
	claim("wrapped")
	configure("off")
	claim()
	t.Setenv("MULTICA_SANDBOX_PURPOSE", "host_maintenance")
	claim("wrapped")
	configure("bad")
	claim()
	configure("on")
	d.batchClaimUnsupported.Store(true)
	claim("/api/daemon/runtimes/wrapped/tasks/claim")
	configure("off")
	t.Setenv("MULTICA_SANDBOX_PURPOSE", "")
	claim()
	d.batchClaimUnsupported.Store(false)
	t.Setenv("MULTICA_SANDBOX_REQUIRED", "false")
	claim(ids...)
}

func TestSandboxProviderDeclarations(t *testing.T) {
	// The list of providers must not silently outgrow the sandbox policy.
	providers := slices.Clone(agent.SupportedTypes)
	for _, builtin := range agent.BuiltinRuntimes {
		providers = append(providers, builtin.ID)
	}
	d := New(Config{}, slog.New(slog.NewTextHandler(noopWriter{}, nil)))
	for _, provider := range providers {
		if report := d.sandboxReport(provider); report == nil || report.State != "unknown" {
			t.Errorf("%s has no explicit unknown state without a launcher: %+v", provider, report)
		}
	}
}

func TestSandboxClaimReportsAndHealedPath(t *testing.T) {
	t.Setenv("MULTICA_SANDBOX_REQUIRED", "1")
	t.Setenv("MULTICA_SANDBOX_PURPOSE", "")
	shim, configure := testSandboxLauncher(t, "codex")
	configure("on")
	d := New(Config{Agents: map[string]AgentEntry{"codex": {Path: shim}}}, slog.New(slog.NewTextHandler(noopWriter{}, nil)))
	d.runtimeIndex["a"] = Runtime{ID: "a", Provider: "codex"}
	d.runtimeIndex["b"] = Runtime{ID: "b", Provider: "codex", ProfileID: "profile"}
	reg := d.registerSandboxReports([]map[string]string{{"type": "codex"}, {"type": "muse"}})
	if reg["codex"].ClaimBlocked || !reg["muse"].ClaimBlocked {
		t.Fatalf("wrong registration: %+v", reg)
	}
	check := func(blocked bool) {
		t.Helper()
		reports := d.client.sandboxReports([]string{"a", "b"})
		if reports["a"].ClaimBlocked != blocked || !reports["b"].ClaimBlocked {
			t.Fatalf("incorrect claim status %#v %#v", reports["a"], reports["b"])
		}
	}
	check(false)
	configure("off")
	check(true)
	configure("on")
	check(false)
	raw := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(raw, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	d.resolvedPaths = map[string]healedAgent{"codex": {path: raw}}
	check(true)
}

func TestSandboxClaimRechecksBeforeDispatch(t *testing.T) {
	t.Setenv("MULTICA_SANDBOX_REQUIRED", "on")
	t.Setenv("MULTICA_SANDBOX_PURPOSE", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	shim, configure := testSandboxLauncher(t, "claude")
	d := New(Config{WorkspacesRoot: t.TempDir(), ServerBaseURL: srv.URL, Agents: map[string]AgentEntry{"claude": {Path: shim}}}, slog.New(slog.NewTextHandler(noopWriter{}, nil)))
	d.runtimeIndex["a"] = Runtime{ID: "a", Provider: "claude"}
	calls := 0
	d.runner = taskRunnerFunc(func(context.Context, Task, string, int, *slog.Logger) (TaskResult, error) {
		calls++
		return TaskResult{Status: "completed"}, nil
	})
	configure("on")
	if d.runtimeSandboxReport("a").ClaimBlocked {
		t.Fatal("wrapped launcher blocked")
	}
	configure("off")
	d.handleTask(t.Context(), Task{ID: "changed", RuntimeID: "a"}, newTestTaskSlot(0))
	if calls != 0 {
		t.Fatal("launcher changed during claim but reached task preparation")
	}
	configure("on")
	d.handleTask(t.Context(), Task{ID: "ready", RuntimeID: "a"}, newTestTaskSlot(0))
	if calls != 1 {
		t.Fatal("wrapped task did not run")
	}
}

func TestSandboxRechecksAtLaunch(t *testing.T) {
	t.Setenv("MULTICA_SANDBOX_REQUIRED", "true")
	t.Setenv("MULTICA_SANDBOX_PURPOSE", "")
	shim, configure := testSandboxLauncher(t, "claude")
	d := New(Config{
		WorkspacesRoot: t.TempDir(),
		Agents:         map[string]AgentEntry{"claude": {Path: shim}},
	}, slog.New(slog.NewTextHandler(noopWriter{}, nil)))
	d.runtimeIndex["a"] = Runtime{ID: "a", Provider: "claude"}
	configure("on")
	if d.runtimeSandboxReport("a").ClaimBlocked {
		t.Fatal("wrapped launcher blocked before dispatch")
	}

	// The launcher changed after handleTask checked it.
	d.executionEnvironmentCommand = func() ([]string, error) {
		t.Error("reached environment preparation after sandbox was disabled")
		return nil, os.ErrPermission
	}
	configure("off")
	task := Task{ID: "changed", RuntimeID: "a", WorkspaceID: "ws", AgentID: "agent", Agent: &AgentData{ID: "agent"}}
	_, err := d.runTask(t.Context(), task, "claude", 0, d.logger)
	if err == nil || err.Error() != "sandbox required for claude" {
		t.Fatalf("expected launch to reject the changed sandbox, got %v", err)
	}
}
