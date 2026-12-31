//go:build !windows

package agent

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParkedWorkerExitRemovesWarmDirectory(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			base := newTestTempDir(t)
			fakeWorker := filepath.Join(base, "worker")
			writeTestExecutable(t, fakeWorker, []byte(`#!/bin/sh
while IFS= read -r line; do
	case "$line" in
		probe) printf 'alive' > "$TMPDIR/probe" ;;
		exit) exit 0 ;;
	esac
done
`))
			evicted := make(chan struct{}, 1)
			pool := NewWarmSessionPool(WarmSessionPoolConfig{
				IdleTTL: time.Hour,
				OnEvict: func(_, _ string) { evicted <- struct{}{} },
			})
			t.Cleanup(func() { pool.Close() })
			cfg := Config{Logger: slog.Default(), Env: map[string]string{}}
			var proc warmPoolProcess
			var dir string
			var pid int
			var send func([]byte) (int, error)
			switch provider {
			case "claude":
				b := claudeBackend{cfg: cfg}
				p, _, err := b.spawnClaudeProcess(t.Context(), fakeWorker, ExecOptions{}, true, "test")
				if err != nil {
					t.Fatal(err)
				}
				go p.readStdout()
				proc, dir, pid, send = p, p.sessionDir, p.cmd.Process.Pid, p.inputWriter.Write
			case "codex":
				b := codexBackend{cfg: cfg}
				p, err := b.spawnCodexProcess(Command{Path: fakeWorker}, nil, ExecOptions{}, true, "test", time.Second, time.Second, 1)
				if err != nil {
					t.Fatal(err)
				}
				go p.readStdout()
				proc, dir, pid, send = p, p.sessionDir, p.cmd.Process.Pid, p.stdin.Write
			}
			t.Cleanup(func() { proc.Close() })
			if got, err := os.ReadFile(filepath.Join(dir, warmWorkerPIDFile)); err != nil || string(got) != fmt.Sprintln(pid) {
				t.Fatalf("worker PID record = %q, %v, want %d", got, err, pid)
			}
			if !pool.Park(provider, "session", proc) {
				t.Fatal("could not park worker")
			}
			if _, err := send([]byte("probe\n")); err != nil {
				t.Fatal(err)
			}
			probe := filepath.Join(dir, "tmp", "probe")
			for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				if data, err := os.ReadFile(probe); err == nil && string(data) == "alive" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("parked live worker could not write to its temp directory")
				}
			}
			if pool.Acquire(provider, "session", "test") != proc || !pool.Park(provider, "session", proc) {
				t.Fatal("live worker could not be reused and parked again")
			}
			if _, err := send([]byte("exit\n")); err != nil {
				t.Fatal(err)
			}
			select {
			case <-evicted:
			case <-time.After(2 * time.Second):
				t.Fatal("exited parked worker was not evicted")
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("exited worker's directory remains: %v", err)
			}
		})
	}
}
