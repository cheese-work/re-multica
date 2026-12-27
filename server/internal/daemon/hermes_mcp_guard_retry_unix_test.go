//go:build unix

package daemon

import (
	"context"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// fakeHermesDeadLoopOnResume is an ACP runtime whose resumed sessions report
// the managed MCP server's dead event loop (the C00 incident, RC-285) and whose
// fresh sessions load it.
const fakeHermesDeadLoopOnResume = `#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  [ -n "$id" ] || continue
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"mcpCapabilities":{"http":true}}}}\n' "$id" ;;
    *'"method":"session/resume"'*)
      printf '%s\n' "2026-12-21 10:41:07,004 [WARNING] gateway.session_local_mcp: Editor MCP server 'doop' drift check failed: MCP event loop is not running" >&2
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses_old"}}\n' "$id" ;;
    *'"method":"session/new"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses_fresh"}}\n' "$id" ;;
    *'"method":"session/prompt"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id" ;;
    *'"method":"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id" ;;
  esac
done
`

// A resumed Hermes run whose managed MCP server lost its event loop gets one
// fresh-session retry only when the agent opted into the guard, and that
// retry is not retried again. Without the opt-in the resume completes as
// before and keeps its session.
func TestHermesManagedMcpGuardRetriesOnceInFreshSession(t *testing.T) {
	fakePath := filepath.Join(t.TempDir(), "hermes")
	writeTestExecutable(t, fakePath, []byte(fakeHermesDeadLoopOnResume))
	run := func(t *testing.T, guard, resume string) agent.Result {
		t.Helper()
		env := map[string]string{"HERMES_HOME": t.TempDir()}
		if guard != "" {
			env["HERMES_MCP_LOAD_GUARD"] = guard
		}
		backend, err := agent.New("hermes", agent.Config{ExecutablePath: fakePath, Env: env,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		session, err := backend.Execute(ctx, "create the canvas", agent.ExecOptions{
			Timeout:         10 * time.Second,
			ResumeSessionID: resume,
			ResumeExpected:  resume != "",
			McpConfig:       []byte(`{"mcpServers":{"doop":{"type":"http","url":"https://doop.example.test/mcp"}}}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		for range session.Messages {
		}
		return <-session.Result
	}

	t.Run("opted in", func(t *testing.T) {
		first := run(t, "1", "ses_old")
		if !shouldRetryWithFreshSession(first, "ses_old", 0, "hermes") {
			t.Fatalf("first attempt %+v: want one fresh-session retry", first)
		}
		retry := run(t, "1", "")
		if retry.Status != "completed" || retry.SessionID != "ses_fresh" {
			t.Fatalf("retry %+v: want completed on ses_fresh", retry)
		}
		if shouldRetryWithFreshSession(retry, "", 0, "hermes") {
			t.Fatal("the fresh retry must not be retried again")
		}
	})
	for _, guard := range []string{"", "off"} {
		t.Run("guard="+guard, func(t *testing.T) {
			first := run(t, guard, "ses_old")
			if first.Status != "completed" || first.SessionID != "ses_old" || first.ResumeRejected {
				t.Fatalf("result %+v: want the resume to complete on ses_old as before", first)
			}
			if shouldRetryWithFreshSession(first, "ses_old", 0, "hermes") {
				t.Fatal("no retry without the opt-in")
			}
		})
	}
}

// A connection outage takes the server's delayed retry path even on resume;
// a fresh session cannot repair an unavailable endpoint.
func TestHermesManagedMcpConnectionOutage(t *testing.T) {
	script := strings.ReplaceAll(fakeHermesDeadLoopOnResume,
		"Editor MCP server 'doop' drift check failed: MCP event loop is not running",
		"MCP server 'doop' connected successfully")
	// Emit before either session RPC responds, mirroring Hermes startup discovery.
	script = strings.ReplaceAll(script, "printf '{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"sessionId\"",
		"[ -z \"$HERMES_TEST_UNAVAILABLE\" ] || printf \"Failed to connect to MCP server 'doop': connection refused\\n\" >&2\n      printf '{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"sessionId\"")
	fakePath := filepath.Join(t.TempDir(), "hermes")
	writeTestExecutable(t, fakePath, []byte(script))
	run := func(resume string, unavailable bool) agent.Result {
		env := map[string]string{"HERMES_HOME": t.TempDir(), "HERMES_MCP_LOAD_GUARD": "1"}
		if unavailable {
			env["HERMES_TEST_UNAVAILABLE"] = "1"
		}
		backend, err := agent.New("hermes", agent.Config{ExecutablePath: fakePath, Env: env, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		session, err := backend.Execute(ctx, "use required tools", agent.ExecOptions{
			Timeout: 10 * time.Second, ResumeSessionID: resume, ResumeExpected: resume != "",
			McpConfig: []byte(`{"mcpServers":{"doop":{"type":"http","url":"https://doop.example.test/mcp"}}}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		for range session.Messages {
		}
		return <-session.Result
	}
	for _, resume := range []string{"", "ses_old"} {
		t.Run("resume="+resume, func(t *testing.T) {
			failed := run(resume, true)
			if failed.Status != "failed" || failed.SessionID != "" {
				t.Fatalf("outage must fail closed: %+v", failed)
			}
			if got := taskfailure.Classify(failed.Error); got != taskfailure.ReasonManagedMCPUnavailable {
				t.Fatalf("reason = %q: %+v", got, failed)
			}
			if shouldRetryWithFreshSession(failed, resume, 0, "hermes") {
				t.Fatal("outage must wait for delayed server retry")
			}
			recovered := run("", false)
			if recovered.Status != "completed" {
				t.Fatalf("healthy retry: %+v", recovered)
			}
			exhausted := run("", true)
			if exhausted.Status != "failed" {
				t.Fatalf("persistent outage must stay failed: %+v", exhausted)
			}
		})
	}
}
