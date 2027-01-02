//go:build linux

package agent

import (
	"context"
	"log/slog"
	"os/exec"
	"testing"
	"time"
)

func TestRuntimeSandboxLaunchPipe(t *testing.T) {
	for _, tc := range []struct{ script, want string }{
		{"printf 'on\n' >&3", "on"},
		{"printf 'off\n' >&3", "off"},
		{"exit 0", ""},
		{"printf 'on\noff\n' >&3", ""},
		{"printf 'on' >&3", ""},
	} {
		t.Run(tc.script, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := newRuntimeCmd(exec.CommandContext(ctx, "/bin/sh", "-c", tc.script))
			report := make(chan string, 1)
			opts := ExecOptions{SandboxLaunchPath: cmd.Path, OnSandboxLaunch: func(v string) { report <- v }}
			launch, err := startReportedRuntime(cmd, slog.Default(), opts)
			if err != nil {
				t.Fatal(err)
			}
			if err := waitOwnedProcessTree(cmd); err != nil {
				t.Fatal(err)
			}
			select {
			case <-launch.done:
				if launch.state != tc.want {
					t.Fatalf("report = %q, want %q", launch.state, tc.want)
				}
			case <-ctx.Done():
				t.Fatal("report pipe did not close")
			}
			if tc.want == "" {
				return
			}
			// A second run using the same process sees the original launch.
			reused := make(chan string, 1)
			launch.reportTo(func(state string) { reused <- state })
			for _, report := range []chan string{report, reused} {
				select {
				case got := <-report:
					if got != tc.want {
						t.Fatalf("report = %q, want %q", got, tc.want)
					}
				case <-ctx.Done():
					t.Fatal("no launch report")
				}
			}
		})
	}
}
