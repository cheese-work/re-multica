package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/daemon"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/testutil"
)

const guardProfile = "daemon-concurrency-guard"

// TestPersonChangesDaemonTaskLimit runs a real daemon against the real router:
// a person's PATCH reaches it on a heartbeat, resizes the live limit and is
// saved, and a daemon started again from that profile keeps it. Heartbeats are
// the daemon's own; nothing here simulates them.
//
// Everything is isolated: a scratch HOME and workspaces root, a random health
// port, and a fake agent CLI that only answers --version.
func TestPersonChangesDaemonTaskLimit(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the fake agent CLI is a shell script")
	}
	home := isolateDaemonEnv(t)

	// The agent acts for the workspace owner, who could make this change in
	// person, so nothing but the daemon-limit gate stands in its way.
	issueID, agentID, taskID := setupSweeperTestFixture(t, "running")
	t.Cleanup(func() { cleanupSweeperFixture(t, issueID, agentID) })
	if _, err := testPool.Exec(t.Context(), `UPDATE agent_task_queue SET originator_user_id = $1, accountable_user_id = $1 WHERE id = $2`, testUserID, taskID); err != nil {
		t.Fatal(err)
	}
	agentToken := mintAgentTaskToken(t, agentID, taskID, testUserID)

	var pat struct {
		ID          string `json:"id"`
		Token       string `json:"token"`
		WorkspaceID string `json:"workspace_id"`
	}
	status, raw := call(t, testServer.URL, testToken, http.MethodPost, "/api/tokens", `{"name":"daemon concurrency guard","expires_in_days":1,"workspace_id":"`+testWorkspaceID+`"}`)
	if err := json.Unmarshal(raw, &pat); err != nil || status != http.StatusCreated || pat.Token == "" || pat.WorkspaceID != testWorkspaceID {
		t.Fatalf("create workspace token: status=%d, workspace=%q, error=%v", status, pat.WorkspaceID, err)
	}
	// New each run: the server remembers a daemon's previous boot for a while.
	daemonID := uuid.NewString()
	t.Cleanup(func() {
		ctx := context.Background()
		for _, stmt := range []struct{ sql, arg string }{
			{`DELETE FROM agent_runtime WHERE daemon_id = $1`, daemonID},
			{`DELETE FROM personal_access_token WHERE id = $1`, pat.ID},
		} {
			if _, err := testPool.Exec(ctx, stmt.sql, stmt.arg); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	if err := cli.SaveCLIConfigForProfile(cli.CLIConfig{Token: pat.Token, MaxConcurrentTasks: 10}, guardProfile); err != nil {
		t.Fatal(err)
	}

	stop := startProfileDaemon(t, home, testServer.URL, daemonID)
	runtimeID, slots := awaitDaemonSlots(t, testServer.URL, daemonID, func(s daemonSlots) bool { return s.Max == 10 })
	path := "/api/runtimes/" + runtimeID

	// Rejected requests queue nothing and change nothing.
	if status, raw := call(t, testServer.URL, agentToken, http.MethodGet, "/api/runtimes", ""); status != http.StatusOK {
		t.Fatalf("agent token cannot even list runtimes: %d %s", status, raw)
	}
	// Each refusal must come from the daemon-limit gate, not a later check.
	for _, tc := range []struct {
		who, token, body, reason string
		want                     int
	}{
		{"agent", agentToken, `{"daemon_max_concurrent_tasks":24}`, "only a person", http.StatusForbidden},
		{"person below range", testToken, `{"daemon_max_concurrent_tasks":0}`, "between 1 and 100", http.StatusBadRequest},
		{"person above range", testToken, `{"daemon_max_concurrent_tasks":101}`, "between 1 and 100", http.StatusBadRequest},
	} {
		status, raw := call(t, testServer.URL, tc.token, http.MethodPatch, path, tc.body)
		if status != tc.want || !strings.Contains(string(raw), tc.reason) {
			t.Fatalf("%s: %d %s, want %d with %q", tc.who, status, raw, tc.want, tc.reason)
		}
	}
	_, slots = awaitDaemonSlots(t, testServer.URL, daemonID, func(daemonSlots) bool { return true })
	if slots.Max != 10 || slots.PendingMax != 0 || savedLimit(t) != 10 {
		t.Fatalf("after rejected requests: slots %+v, saved %d, want 10 and nothing pending", slots, savedLimit(t))
	}

	// The person's PATCH reaches the running daemon on its own heartbeat.
	if status, raw := call(t, testServer.URL, testToken, http.MethodPatch, path, `{"daemon_max_concurrent_tasks":24}`); status != http.StatusOK {
		t.Fatalf("person PATCH: %d %s", status, raw)
	}
	awaitDaemonSlots(t, testServer.URL, daemonID, func(s daemonSlots) bool { return s.Max == 24 && s.PendingMax == 0 })
	if got := savedLimit(t); got != 24 {
		t.Fatalf("saved max_concurrent_tasks = %d, want 24", got)
	}
	stop()

	// A new server holds no lease or pending request, so what the next daemon
	// reports can only come from its saved profile.
	hub := realtime.NewHub()
	go hub.Run()
	router, _ := NewRouterWithOptions(testPool, hub, events.New(), analytics.NoopClient{}, nil, RouterOptions{})
	fresh := httptest.NewServer(router)
	t.Cleanup(fresh.Close)

	stop = startProfileDaemon(t, home, fresh.URL, daemonID)
	defer stop()
	_, slots = awaitDaemonSlots(t, fresh.URL, daemonID, func(daemonSlots) bool { return true })
	if slots.Max != 24 || slots.PendingMax != 0 {
		t.Fatalf("after reloading the profile: slots %+v, want 24 and nothing pending", slots)
	}
}

func TestWorkspaceProfileClaimsTask(t *testing.T) {
	ctx := t.Context()
	fx := testutil.New(testPool, testWorkspaceID, testUserID)
	token := mintScopedPATDirect(t, testUserID, []string{auth.PATScopeFull}, testWorkspaceID)
	client := daemon.NewClient(testServer.URL)
	client.SetToken(token)
	t.Cleanup(client.CloseIdleConnections)

	if status, _ := call(t, testServer.URL, token, http.MethodGet, "/api/me", ""); status != http.StatusOK {
		t.Fatalf("verify profile: status = %d", status)
	}
	if _, err := client.RenewToken(ctx); err != nil {
		t.Fatalf("renew profile: %v", err)
	}
	workspaces, err := client.ListWorkspaces(ctx)
	if err != nil || len(workspaces) != 1 || workspaces[0].ID != testWorkspaceID {
		t.Fatalf("list daemon workspaces: count = %d, error = %v", len(workspaces), err)
	}
	repos, err := client.GetWorkspaceRepos(ctx, testWorkspaceID)
	if err != nil || repos.WorkspaceID != testWorkspaceID {
		t.Fatalf("load workspace repositories: %v", err)
	}

	daemonID := uuid.NewString()
	fx.Cleanup(t, "DELETE FROM agent_runtime WHERE daemon_id = $1", daemonID)
	registration, err := client.Register(ctx, map[string]any{
		"workspace_id": testWorkspaceID,
		"daemon_id":    daemonID,
		"runtimes":     []map[string]string{{"name": "Claude", "type": "claude"}},
	})
	if err != nil {
		t.Fatalf("register runtime: %v", err)
	}
	if len(registration.Runtimes) != 1 {
		t.Fatalf("registered %d runtimes, want 1", len(registration.Runtimes))
	}

	runtimeID := registration.Runtimes[0].ID
	agentID := fx.Agent(t, "Workspace profile agent", runtimeID, testutil.Cols{"runtime_mode": "local"})
	issueID := fx.Issue(t, "Workspace profile task", testutil.Cols{"assignee_type": "agent", "assignee_id": agentID})
	taskID := fx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": issueID, "originator_user_id": testUserID, "accountable_user_id": testUserID})
	tasks, err := client.ClaimTasks(ctx, daemonID, []string{runtimeID}, 1)
	if err != nil {
		t.Fatalf("claim task: %v", err)
	}
	if len(tasks) != 1 || tasks[0].ID != taskID || tasks[0].AuthToken == "" {
		t.Fatalf("expected the queued task and its credential, got %d tasks", len(tasks))
	}
}

// isolateDaemonEnv hides the host's Multica settings, config, login shell and
// agent CLIs from the daemon, and returns the scratch HOME.
func isolateDaemonEnv(t *testing.T) string {
	t.Helper()
	for _, kv := range os.Environ() {
		if key, _, _ := strings.Cut(kv, "="); strings.HasPrefix(key, "MULTICA_") {
			t.Setenv(key, "") // restores the value afterwards
			os.Unsetenv(key)
		}
	}
	// Not t.TempDir: the daemon's background loops may still be writing here
	// when the test ends, which would fail its cleanup.
	home, err := os.MkdirTemp("", "multica-daemon-guard-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(bin, "claude")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho '99.0.0 (Claude Code)'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	t.Setenv("SHELL", "")
	t.Setenv("MULTICA_CLAUDE_PATH", fake)
	// These also look inside desktop app bundles, outside PATH and HOME.
	for _, key := range []string{"MULTICA_CODEX_PATH", "MULTICA_DSH_PATH", "MULTICA_ZCODE_PATH"} {
		t.Setenv(key, filepath.Join(bin, "missing"))
	}
	return home
}

// startProfileDaemon starts a daemon with the saved profile's limit, as
// `multica daemon start` does, and returns a func that stops it.
func startProfileDaemon(t *testing.T, home, serverURL, daemonID string) (stop func()) {
	t.Helper()
	cfg, err := daemon.LoadConfig(daemon.Overrides{
		ServerURL:          serverURL,
		Profile:            guardProfile,
		DaemonID:           daemonID,
		WorkspacesRoot:     filepath.Join(home, "workspaces"),
		HeartbeatInterval:  100 * time.Millisecond,
		MaxConcurrentTasks: savedLimit(t),
		DisableAutoUpdate:  true,
		DisableAutoReload:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	health, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.HealthPort = health.Addr().(*net.TCPAddr).Port
	d := daemon.New(cfg, slog.New(slog.DiscardHandler))
	d.EnableManualRestart(func(context.Context, string) error { return nil }, nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.RunWithHealthListener(ctx, health) }()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case <-done:
		case <-time.After(time.Minute):
			t.Error("daemon did not stop")
		}
	}
	t.Cleanup(stop)
	return stop
}

func savedLimit(t *testing.T) int {
	t.Helper()
	cfg, err := cli.LoadCLIConfigForProfile(guardProfile)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.MaxConcurrentTasks
}

type daemonSlots struct {
	Max        int `json:"max"`
	PendingMax int `json:"pending_max"`
}

// awaitDaemonSlots polls the runtime list as the person until the daemon's
// runtime reports slots that satisfy ok.
func awaitDaemonSlots(t *testing.T, serverURL, daemonID string, ok func(daemonSlots) bool) (string, daemonSlots) {
	t.Helper()
	var last string
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		status, raw := call(t, serverURL, testToken, http.MethodGet, "/api/runtimes", "")
		last = fmt.Sprintf("%d %s", status, raw)
		var runtimes []struct {
			ID          string       `json:"id"`
			DaemonID    string       `json:"daemon_id"`
			DaemonSlots *daemonSlots `json:"daemon_slots"`
		}
		if status != http.StatusOK || json.Unmarshal(raw, &runtimes) != nil {
			continue
		}
		for _, rt := range runtimes {
			if rt.DaemonID == daemonID && rt.DaemonSlots != nil && ok(*rt.DaemonSlots) {
				return rt.ID, *rt.DaemonSlots
			}
		}
	}
	t.Fatalf("daemon slots never matched; last list: %s", last)
	return "", daemonSlots{}
}

func call(t *testing.T, serverURL, token, method, path, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, serverURL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, raw
}
