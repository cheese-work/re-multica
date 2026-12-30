package agent

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestClaudeExecuteMemoryScopeConfig(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("memory scope launcher requires Linux")
	}
	wrapper, err := filepath.Abs("../../../scripts/run-with-memory-limit.sh")
	if err != nil {
		t.Fatal(err)
	}
	provider := filepath.Join(t.TempDir(), "claude")
	writeTestExecutable(t, provider, []byte(`#!/usr/bin/env bash
set -euo pipefail
IFS= read -r cgroup </proc/self/cgroup
here=/sys/fs/cgroup${cgroup#0::}
[[ ${here##*/} == multica-run-*.scope && $(<"$here/memory.max") == 67108864 ]]
IFS= read -r _
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"scoped provider completed"}'
`))
	t.Setenv("AGENT_SCOPE_CLI", provider)

	execute := func(t *testing.T, memory string) Result {
		t.Helper()
		t.Setenv("AGENT_SCOPE_MEMORY_BYTES", memory)
		backend, err := New("claude", Config{
			ExecutablePath: wrapper,
			Env:            map[string]string{"IS_SANDBOX": "1"},
			Logger:         slog.Default(),
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		session, err := backend.Execute(ctx, "fixture", ExecOptions{Cwd: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for range session.Messages {
			}
		}()
		select {
		case result, ok := <-session.Result:
			if !ok {
				t.Fatal("result channel closed without a value")
			}
			return result
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return Result{}
		}
	}

	t.Run("validates inherited configuration", func(t *testing.T) {
		// Both values have to reach the actual wrapper. An invalid ceiling
		// lets this run on CI without a user systemd manager.
		result := execute(t, "invalid")
		if result.Status != "failed" || !strings.Contains(result.Error, "AGENT_SCOPE_MEMORY_BYTES must be") {
			t.Fatalf("expected the wrapper's invalid ceiling error, got %q (%s)", result.Error, result.Status)
		}
	})
	t.Run("starts scoped provider", func(t *testing.T) {
		if os.Getenv("AGENT_SCOPE_SYSTEMD_TEST") != "1" {
			t.Skip("run inside a systemd user service with AGENT_SCOPE_SYSTEMD_TEST=1")
		}
		result := execute(t, "67108864")
		if result.Status != "completed" {
			t.Fatalf("scoped provider did not complete: %q (%s)", result.Error, result.Status)
		}
	})
}
