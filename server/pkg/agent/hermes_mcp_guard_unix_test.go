//go:build unix

package agent

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeHermesMcpGuardScript is an ACP runtime that writes $HERMES_TEST_STDERR to
// stderr while answering the request named in $HERMES_TEST_FAIL_AT
// ("session/new", "session/resume" or "session/prompt"), the way Hermes logs an
// MCP startup failure and still answers the request. The prompt answers with
// one text chunk and end_turn, after 30s when $HERMES_TEST_HANG is set.
func fakeHermesMcpGuardScript() string {
	return `#!/bin/sh
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  [ -n "$id" ] || continue
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"mcpCapabilities":{"http":true,"sse":true}}}}\n' "$id"
      ;;
    *'"method":"session/new"'*|*'"method":"session/resume"'*)
      case "$line" in *"\"method\":\"$HERMES_TEST_FAIL_AT\""*) printf '%b' "$HERMES_TEST_STDERR" >&2 ;; esac
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses_mcp"}}\n' "$id"
      ;;
    *'"method":"session/prompt"'*)
      case "$HERMES_TEST_FAIL_AT" in session/prompt) printf '%b' "$HERMES_TEST_STDERR" >&2 ;; esac
      [ -z "$HERMES_TEST_HANG" ] || sleep 30
      printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_mcp","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"I could not find the Doop tools."}}}}\n'
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id"
      ;;
    *'"method":"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id"
      ;;
  esac
done
`
}

// The C00 incident (RC-285): a resumed Hermes session whose managed MCP server
// failed discovery logged "MCP event loop is not running" and ran the whole
// turn with zero MCP tools. The backend must fail such a turn instead, and on
// a resume flag the session as rejected so the daemon retries once in a fresh
// session. Turns without managed MCP, healthy turns and failures of servers
// Multica did not configure keep their current outcome.
func TestHermesBackendFailsTurnWhenManagedMcpFailsToLoad(t *testing.T) {
	t.Parallel()

	const (
		managedMcp = `{"mcpServers":{"doop_congvc_dev":{"type":"http","url":"https://doop.example.test/mcp"}}}`
		loopDown   = `2026-12-21 10:40:38,201 [WARNING] gateway.session_local_mcp: Editor MCP drift check of scope failed\n` +
			`Traceback (most recent call last):\n` +
			`  File "gateway/session_local_mcp.py", line 390, in _live_tools_changed\n` +
			`RuntimeError: MCP event loop is not running\n`
		connectFailed = `2026-12-21 10:41:07,004 [WARNING] tools.mcp.manager: Failed to connect to MCP server 'doop_congvc_dev': unexpected content type text/html\n`
		otherFailed   = `2026-12-21 10:41:07,004 [WARNING] tools.mcp.manager: Failed to connect to MCP server 'user_profile_server': connection refused\n`
		echoed        = `2026-12-21 10:41:09,000 [INFO] root: tool output: raise RuntimeError("MCP event loop is not running")\n`
	)

	cases := []struct {
		name         string
		mcp          string
		resume       bool
		failAt       string
		stderr       string
		wantStatus   string
		hang         bool
		wantRejected bool
	}{
		{name: "resumed turn loses its loop mid-turn", mcp: managedMcp, resume: true, failAt: "session/prompt", stderr: loopDown, wantStatus: "failed", wantRejected: true},
		{name: "failure stops a long turn early", mcp: managedMcp, resume: true, failAt: "session/prompt", stderr: loopDown, hang: true, wantStatus: "failed", wantRejected: true},
		{name: "resumed session fails discovery", mcp: managedMcp, resume: true, failAt: "session/resume", stderr: connectFailed, wantStatus: "failed", wantRejected: true},
		{name: "fresh session fails discovery", mcp: managedMcp, failAt: "session/new", stderr: connectFailed, wantStatus: "failed"},
		{name: "no managed mcp keeps outcome", resume: true, failAt: "session/prompt", stderr: loopDown, wantStatus: "completed"},
		{name: "healthy managed mcp", mcp: managedMcp, resume: true, wantStatus: "completed"},
		{name: "unmanaged server failure is ignored", mcp: managedMcp, resume: true, failAt: "session/resume", stderr: otherFailed, wantStatus: "completed"},
		{name: "echoed tool output is ignored", mcp: managedMcp, resume: true, failAt: "session/prompt", stderr: echoed, wantStatus: "completed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fakePath := filepath.Join(t.TempDir(), "hermes")
			writeTestExecutable(t, fakePath, []byte(fakeHermesMcpGuardScript()))
			backend, err := New("hermes", Config{
				ExecutablePath: fakePath,
				Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
				Env: map[string]string{
					"HERMES_TEST_FAIL_AT": tc.failAt,
					"HERMES_TEST_STDERR":  tc.stderr,
					"HERMES_TEST_HANG":    map[bool]string{true: "1"}[tc.hang],
				},
			})
			if err != nil {
				t.Fatalf("new hermes backend: %v", err)
			}
			opts := ExecOptions{Timeout: 10 * time.Second}
			if tc.mcp != "" {
				opts.McpConfig = []byte(tc.mcp)
			}
			if tc.resume {
				opts.ResumeSessionID = "ses_mcp"
				opts.ResumeExpected = true
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			session, err := backend.Execute(ctx, "create the SA004 canvas", opts)
			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			go func() {
				for range session.Messages {
				}
			}()
			started := time.Now()
			var result Result
			select {
			case result = <-session.Result:
			case <-time.After(15 * time.Second):
				t.Fatal("timeout waiting for terminal result")
			}

			if elapsed := time.Since(started); tc.hang && elapsed > 5*time.Second {
				t.Fatalf("run took %s; a managed MCP failure must stop the turn without waiting for it", elapsed)
			}
			if result.Status != tc.wantStatus {
				t.Fatalf("status=%q error=%q, want status %q", result.Status, result.Error, tc.wantStatus)
			}
			if result.ResumeRejected != tc.wantRejected {
				t.Fatalf("ResumeRejected=%v, want %v (error=%q)", result.ResumeRejected, tc.wantRejected, result.Error)
			}
			if tc.wantStatus != "failed" {
				return
			}
			if !strings.Contains(result.Error, "doop_congvc_dev") || !strings.Contains(result.Error, "MCP") {
				t.Fatalf("error=%q, want it to name the managed MCP server", result.Error)
			}
			if result.SessionID != "" {
				t.Fatalf("SessionID=%q, want it cleared so the session is not resumed again", result.SessionID)
			}
		})
	}
}
