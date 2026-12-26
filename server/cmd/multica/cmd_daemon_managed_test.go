//go:build unix

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// markManaged makes the test binary a managed install.
func markManaged(t *testing.T) (journal string) {
	t.Helper()
	live, err := os.Executable()
	if err == nil {
		live, err = filepath.EvalSymlinks(live)
	}
	if err != nil {
		t.Fatal(err)
	}
	journal, marker := t.TempDir(), live+".update-journal"
	t.Cleanup(func() { os.Remove(marker) })
	if err := os.WriteFile(marker, []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(journal, 0o700); err != nil {
		t.Fatal(err)
	}
	return journal
}

// A start from a shell runs outside the unit, so it skips the launch guard.
func TestManagedInstallRefusesAShellStart(t *testing.T) {
	markManaged(t)
	clearDaemonTaskEnv(t)
	t.Setenv("MULTICA_DAEMON_UPDATE_JOURNAL", "")
	// Without a login, a start that gets past the guard stops before it runs a daemon.
	const idle, live = "shell-start-test", "shell-restart-test"
	home := mkProfiles(t, idle, live)

	command := func(profile string) *cobra.Command {
		cmd := &cobra.Command{}
		cmd.Flags().String("profile", profile, "")
		cmd.Flags().Bool("foreground", false, "")
		return cmd
	}
	const refusal = "this install is managed by an update helper"
	for name, run := range map[string]func() error{
		"start":              func() error { return runDaemonBackground(command(idle)) },
		"start --foreground": func() error { return runDaemonForeground(command(idle)) },
		"autostart enable":   func() error { return runDaemonAutostartEnable(command(idle), nil) },
	} {
		if err := run(); err == nil || !strings.HasPrefix(err.Error(), refusal) {
			t.Errorf("%s = %v", name, err)
		}
	}

	// Restart has a login and a running daemon it could stop. Its own subtest, so
	// that a busy port skips only this case.
	t.Run("restart", func(t *testing.T) {
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{}`)) }))
		defer api.Close()
		config := filepath.Join(home, ".multica", "profiles", live, "config.json")
		if err := os.WriteFile(config, []byte(`{"token":"test","server_url":"`+api.URL+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		stopped := fakeRunningDaemon(t, live)
		if err := runDaemonRestart(command(live), nil); err == nil || !strings.HasPrefix(err.Error(), refusal) {
			t.Errorf("restart = %v", err)
		}
		select {
		case <-stopped:
			t.Error("restart stopped the running daemon")
		default:
		}
	})
}

func TestManagedUnitMayStartItsDaemon(t *testing.T) {
	t.Setenv("MULTICA_DAEMON_UPDATE_JOURNAL", markManaged(t))
	if err := refuseUnguardedStart(true); err != nil {
		t.Fatalf("the unit's own start = %v", err)
	}
	t.Setenv("MULTICA_DAEMON_UPDATE_JOURNAL", t.TempDir())
	if err := refuseUnguardedStart(true); err == nil {
		t.Fatal("a start that names another journal was allowed")
	}
}

func TestUpdateSaysNothingAboutRestartingWhenUpToDate(t *testing.T) {
	markManaged(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"version":"0.0.1-20260101-0000","assets":[]}`))
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_DAEMON_UPDATE_SOURCE", "server")
	t.Setenv("MULTICA_TOKEN", "test")
	old, oldVersion, stderr := os.Stderr, version, filepath.Join(t.TempDir(), "stderr")
	f, err := os.Create(stderr)
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr, version = f, "0.0.1-20260101-0000"
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.Flags().String("profile", "managed-update-test", "")
	err = runUpdate(cmd, nil)
	os.Stderr, version = old, oldVersion
	f.Seek(0, io.SeekStart)
	out, _ := io.ReadAll(f)
	if err != nil || !strings.Contains(string(out), "Already up to date") || strings.Contains(string(out), "restart") {
		t.Fatalf("runUpdate = %v, output:\n%s", err, out)
	}
}
