package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
)

func newMirrorUpdateTestDaemon(t *testing.T, current string) (*Daemon, *[]string) {
	t.Helper()
	d, _ := newAutoUpdateTestDaemon(t, current)
	d.cfg.UpdateSource = UpdateSourceServer
	d.client = NewClient("https://multica.example")
	d.client.SetToken("daemon-token")
	prev := fetchLatestRelease
	fetchLatestRelease = func() (*cli.GitHubRelease, error) {
		t.Fatal("server update source consulted the public release API")
		return nil, nil
	}
	t.Cleanup(func() { fetchLatestRelease = prev })

	var calls []string
	prevFetch := fetchMirrorManifest
	fetchMirrorManifest = func(_ context.Context, serverURL, token string) (*cli.MirrorManifest, error) {
		calls = append(calls, "manifest "+serverURL+" "+token)
		return &cli.MirrorManifest{Version: "0.17.0-20261221-0011"}, nil
	}
	t.Cleanup(func() { fetchMirrorManifest = prevFetch })
	return d, &calls
}

func TestTryAutoUpdate_ServerSourceFollowsTheMirrorManifest(t *testing.T) {
	d, calls := newMirrorUpdateTestDaemon(t, "0.17.0-20261220-1212")
	var target string
	d.runUpdateFn = func(v string) (string, error) { target = v; return "ok", nil }

	d.tryAutoUpdate(context.Background())

	if target != "0.17.0-20261221-0011" {
		t.Fatalf("upgraded to %q, want the mirror's pinned version", target)
	}
	if len(*calls) != 1 || (*calls)[0] != "manifest https://multica.example daemon-token" {
		t.Fatalf("manifest requests = %v", *calls)
	}
}

func TestTryAutoUpdate_ServerSourceSkipsWhenPinIsNotNewer(t *testing.T) {
	d, _ := newMirrorUpdateTestDaemon(t, "0.17.0-20261221-0011")
	d.tryAutoUpdate(context.Background()) // runUpdateFn fails the test if called
}

func TestRunUpdate_ServerSourceUsesOnlyTheMirror(t *testing.T) {
	d, _ := newMirrorUpdateTestDaemon(t, "0.17.0-20261220-1212")
	var got []string
	prev := updateViaMirror
	updateViaMirror = func(_ context.Context, serverURL, token, target string, _ time.Duration) (string, error) {
		got = append(got, serverURL, token, target)
		return "installed", nil
	}
	t.Cleanup(func() { updateViaMirror = prev })

	if _, err := d.runUpdate("0.17.0-20261221-0011"); err != nil {
		t.Fatalf("runUpdate: %v", err)
	}
	if len(got) != 3 || got[0] != "https://multica.example" || got[1] != "daemon-token" || got[2] != "0.17.0-20261221-0011" {
		t.Fatalf("mirror update called with %v", got)
	}
}

func TestAutoUpdateLoop_ServerSourceAcceptsStampedBuilds(t *testing.T) {
	d, calls := newMirrorUpdateTestDaemon(t, "0.17.0-20261220-1212")
	d.logger = slog.Default()
	prevDelay := autoUpdateInitialDelay
	autoUpdateInitialDelay = 0
	t.Cleanup(func() { autoUpdateInitialDelay = prevDelay })
	upgraded := make(chan struct{})
	d.runUpdateFn = func(string) (string, error) { close(upgraded); return "", context.Canceled }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go d.autoUpdateLoop(ctx)
	select {
	case <-upgraded:
	case <-time.After(5 * time.Second):
		t.Fatalf("a stamped build never checked the mirror (requests: %v)", *calls)
	}
}

func TestLoadUpdateSource(t *testing.T) {
	for raw, want := range map[string]string{"": "", "server": UpdateSourceServer, " Server ": UpdateSourceServer} {
		got, err := parseUpdateSource(raw)
		if err != nil || got != want {
			t.Errorf("parseUpdateSource(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	if _, err := parseUpdateSource("github"); err == nil {
		t.Error("parseUpdateSource accepted an unknown source")
	}
}

// The server can only tell mirror-mode machines apart when the daemon says
// where it updates from, on every register path.
func TestRegisterReportsTheUpdateSource(t *testing.T) {
	for source, want := range map[string]string{UpdateSourceServer: "server", "": "release"} {
		t.Run(want, func(t *testing.T) {
			fx := newBatchFixture(t)
			d := fx.daemon
			d.cfg.UpdateSource = source
			agents := map[string]AgentEntry{"claude": {Path: "/fake/claude"}}
			d.cfg.Agents = agents
			fx.setWorkspaces(WorkspaceInfo{ID: "ws-1", Name: "one"})
			stubAgentProbe(t, agents)
			if err := d.syncWorkspacesFromAPI(context.Background(), false); err != nil {
				t.Fatalf("syncWorkspacesFromAPI: %v", err)
			}
			err := d.withWorkspaceRegisterLock("ws-1", func() error {
				_, err := d.registerBuiltinRuntimesForWorkspaceLocked(context.Background(), "ws-1",
					[]map[string]string{{"name": "Claude", "type": "claude", "version": "9.9.9", "status": "online"}})
				return err
			})
			if err != nil {
				t.Fatalf("registerBuiltinRuntimesForWorkspaceLocked: %v", err)
			}
			fx.mu.Lock()
			defer fx.mu.Unlock()
			if len(fx.registered) < 2 {
				t.Fatalf("register calls = %d, want the profile and the built-in path", len(fx.registered))
			}
			for i, call := range fx.registered {
				if call.updateSource != want {
					t.Errorf("register call %d reported update_source %q, want %q", i, call.updateSource, want)
				}
			}
		})
	}
}

// A fork build must not need MULTICA_DAEMON_UPDATE_SOURCE to stay off upstream.
func TestAStampedBuildUpdatesFromTheMirrorWithoutTheSetting(t *testing.T) {
	for version, want := range map[string]bool{"0.17.2-20261224-2114": true, "v0.17.2": false, "v0.1.13-235-gabcdef0": false} {
		d := &Daemon{cfg: Config{CLIVersion: version}}
		if got := d.updatesFromMirror(); got != want {
			t.Errorf("updatesFromMirror() with %s = %v, want %v", version, got, want)
		}
	}
}
