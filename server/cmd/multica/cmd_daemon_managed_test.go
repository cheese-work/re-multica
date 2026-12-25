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
	t.Setenv("HOME", t.TempDir())
	for _, key := range []string{"MULTICA_TASK_ID", "MULTICA_AGENT_ID", "MULTICA_RUN_SCOPE", "MULTICA_DAEMON_PORT", "MULTICA_DAEMON_UPDATE_JOURNAL"} {
		t.Setenv(key, "")
	}
	cmd := &cobra.Command{}
	cmd.Flags().String("profile", "managed-start-test", "")
	cmd.Flags().Bool("foreground", false, "")
	for name, run := range map[string]func() error{
		"start":              func() error { return runDaemonBackground(cmd) },
		"start --foreground": func() error { return runDaemonForeground(cmd) },
		"restart":            func() error { return runDaemonRestart(cmd, nil) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "managed") {
			t.Errorf("%s = %v", name, err)
		}
	}
}

func TestManagedUnitMayStartItsDaemon(t *testing.T) {
	t.Setenv("MULTICA_DAEMON_UPDATE_JOURNAL", markManaged(t))
	if err := refuseUnguardedStart(true); err != nil {
		t.Fatalf("the unit's own start = %v", err)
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
