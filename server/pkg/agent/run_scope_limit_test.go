//go:build linux || darwin

package agent

import (
	"errors"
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
		// Ten sleeps and the shell: over the limit of six.
		{"over", "for i in 1 2 3 4 5 6 7 8 9 10; do sleep 30 & done; wait", true},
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
