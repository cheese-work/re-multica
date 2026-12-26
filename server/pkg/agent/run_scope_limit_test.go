//go:build linux || darwin

package agent

import (
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestRunScopeLimitEndsOnlyARunThatExceedsIt(t *testing.T) {
	interval := runScopeLimitInterval
	runScopeLimitInterval = 50 * time.Millisecond
	t.Cleanup(func() { runScopeLimitInterval = interval })
	t.Setenv(runScopeLimitEnv, "6")

	for _, tc := range []struct {
		name, script string
		stopped      bool
	}{
		// Ten idle children and the shell: over the limit of six. tail, because
		// an agent host may put a guard in front of sleep.
		{"over", "for i in 1 2 3 4 5 6 7 8 9 10; do tail -f /dev/null & done; wait", true},
		{"under", "sleep 0.5 & sleep 0.5 & wait", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", tc.script)
			configureProcessGroup(cmd)
			if err := startOwnedProcessTree(cmd, slog.New(slog.DiscardHandler)); err != nil {
				t.Fatal(err)
			}
			err := waitOwnedProcessTree(cmd)
			if !tc.stopped {
				if err != nil {
					t.Fatalf("a run under the limit ended with %v", err)
				}
				return
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) || !strings.Contains(err.Error(), "over the limit of 6") {
				t.Fatalf("Wait returned %v, want the process limit and the exit error", err)
			}
			if !waitProcessGroupGone(cmd, 5*time.Second) {
				t.Fatal("processes of the stopped run are still running")
			}
		})
	}
}

// A child in a session of its own is outside the leader's group, and one that
// inherited stdout keeps the backend reading, so the reap that would stop it
// never starts.
func TestRunScopeLimitStopsDetachedChildrenHoldingStdout(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid is not installed")
	}
	interval := runScopeLimitInterval
	runScopeLimitInterval = 50 * time.Millisecond
	t.Cleanup(func() { runScopeLimitInterval = interval })
	t.Setenv(runScopeLimitEnv, "6")

	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "for i in 1 2 3 4 5 6 7 8 9 10; do setsid tail -f /dev/null & done; wait")
	configureProcessGroup(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := startOwnedProcessTree(cmd, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	// Backends read stdout to EOF before they reap.
	eof := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, stdout)
		eof <- err
	}()
	select {
	case <-eof:
	case <-time.After(5 * time.Second):
		releaseOwnedProcessTree(cmd)
		t.Fatal("stdout is still open: detached children of the stopped run are alive")
	}
	if err := waitOwnedProcessTree(cmd); err == nil || !strings.Contains(err.Error(), "over the limit of 6") {
		t.Fatalf("Wait returned %v, want the process limit", err)
	}
}
