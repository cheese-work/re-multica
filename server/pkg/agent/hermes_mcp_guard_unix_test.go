//go:build unix

package agent

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeHermesMcpGuardScript is an ACP runtime that reports an MCP startup
// failure while answering the request named in $HERMES_TEST_FAIL_AT
// ("session/new", "session/resume" or "session/prompt") and still answers it,
// the way Hermes does. The failure goes to stderr ($HERMES_TEST_STDERR), to
// stdout outside any ACP frame ($HERMES_TEST_STDOUT) or to the gateway log in
// $HERMES_HOME/logs ($HERMES_TEST_LOG). With $HERMES_TEST_TOOL set the prompt
// first starts a tool call whose start frame carries no rawInput. The prompt
// answers with one text chunk and end_turn, after 30s when $HERMES_TEST_HANG
// is set.
func fakeHermesMcpGuardScript() string {
	return `#!/bin/sh
fail() {
  printf '%b' "$HERMES_TEST_STDERR" >&2
  printf '%b' "$HERMES_TEST_STDOUT"
  [ -z "$HERMES_TEST_LOG" ] || printf '%b' "$HERMES_TEST_LOG" >> "$HERMES_HOME/logs/gateway.log"
}
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  [ -n "$id" ] || continue
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"mcpCapabilities":{"http":true,"sse":true}}}}\n' "$id"
      ;;
    *'"method":"session/new"'*|*'"method":"session/resume"'*)
      case "$line" in *"\"method\":\"$HERMES_TEST_FAIL_AT\""*) fail ;; esac
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses_mcp"}}\n' "$id"
      ;;
    *'"method":"session/prompt"'*)
      if [ -n "$HERMES_TEST_TOOL" ]; then
        printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_mcp","update":{"sessionUpdate":"tool_call","toolCallId":"call_1","title":"terminal","kind":"execute","status":"in_progress"}}}\n'
        sleep 1
      fi
      case "$HERMES_TEST_FAIL_AT" in session/prompt) fail ;; esac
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
// session. Turns without managed MCP, healthy turns, failures of servers
// Multica did not configure, echoed output and turns that already started a
// tool keep their current outcome. The guard is opt-in per agent through
// HERMES_MCP_LOAD_GUARD; unset or off leaves every run as it was.
func TestHermesBackendFailsTurnWhenManagedMcpFailsToLoad(t *testing.T) {
	t.Parallel()

	const (
		managedMcp = `{"mcpServers":{"doop_congvc_dev":{"type":"http","url":"https://doop.example.test/mcp"}}}`
		loopDown   = `2026-12-21 10:40:38,201 [WARNING] gateway.session_local_mcp: Editor MCP drift check of scope failed\n` +
			`Traceback (most recent call last):\n` +
			`  File "gateway/session_local_mcp.py", line 390, in _live_tools_changed\n` +
			`RuntimeError: MCP event loop is not running\n`
		// Hermes' own log files carry the level without brackets.
		gatewayLoopDown = `2026-12-21 10:40:38,201 WARNING gateway.session_local_mcp: Editor MCP drift check of scope failed\n` +
			`Traceback (most recent call last):\n` +
			`RuntimeError: MCP event loop is not running\n`
		connectFailed = `2026-12-21 10:41:07,004 [WARNING] tools.mcp.manager: Failed to connect to MCP server 'doop_congvc_dev': ` +
			`https://doop.example.test/mcp?token=SECRET123 returned text/html\n`
		otherFailed   = `2026-12-21 10:41:07,004 [WARNING] tools.mcp.manager: Failed to connect to MCP server 'user_profile_server': connection refused\n`
		otherLoopDown = `2026-12-21 10:41:07,004 [WARNING] tools.mcp.manager: Failed to connect to MCP server 'other': MCP event loop is not running\n`
		connectedOK   = `2026-12-21 10:41:07,004 [WARNING] gateway.session_local_mcp: Editor MCP server 'doop_congvc_dev' connected successfully\n`
		echoed        = `2026-12-21 10:41:09,000 [INFO] root: tool output: raise RuntimeError("MCP event loop is not running")\n`
		echoedRecord  = `2026-12-21 10:41:09,000 [INFO] root: tool output:\n` +
			`    2026-12-21 10:41:07,004 [WARNING] tools.mcp.manager: Failed to connect to MCP server 'doop_congvc_dev': refused\n`
		stdoutLoopDown = `RuntimeError: MCP event loop is not running\n`
		namedLoopDown  = `2026-12-21 10:41:07,004 [WARNING] gateway.session_local_mcp: Editor MCP server 'doop_congvc_dev' drift check failed: MCP event loop is not running\n`
		namedLoopLog   = `2026-12-21 10:41:07,004 WARNING gateway.session_local_mcp: Editor MCP server 'doop_congvc_dev' drift check failed: MCP event loop is not running\n`
	)

	cases := []struct {
		name         string
		mcp          string
		resume       bool
		failAt       string
		stderr       string
		stdout       string
		log          string
		tool         bool
		hang         bool
		guard        string // HERMES_MCP_LOAD_GUARD; "" means opted in ("1")
		guardUnset   bool
		wantStatus   string
		wantRejected bool
	}{
		{name: "resumed turn loses its loop mid-turn", mcp: managedMcp, resume: true, failAt: "session/prompt", stderr: loopDown, wantStatus: "failed", wantRejected: true},
		{name: "failure stops a long turn early", mcp: managedMcp, resume: true, failAt: "session/prompt", stderr: loopDown, hang: true, wantStatus: "failed", wantRejected: true},
		{name: "resumed session fails discovery", mcp: managedMcp, resume: true, failAt: "session/resume", stderr: connectFailed, wantStatus: "failed", wantRejected: true},
		{name: "fresh session fails discovery", mcp: managedMcp, failAt: "session/new", stderr: connectFailed, wantStatus: "failed"},
		{name: "failure only in the gateway log", mcp: managedMcp, resume: true, failAt: "session/prompt", log: gatewayLoopDown, wantStatus: "failed", wantRejected: true},
		{name: "failure only on stdout", mcp: managedMcp, resume: true, failAt: "session/prompt", stdout: stdoutLoopDown, wantStatus: "failed", wantRejected: true},
		{name: "final stderr line without newline", mcp: managedMcp, resume: true, failAt: "session/prompt", stderr: strings.TrimSuffix(connectFailed, `\n`), wantStatus: "failed", wantRejected: true},
		{name: "named managed loop failure on stderr", mcp: managedMcp, resume: true, failAt: "session/prompt", stderr: namedLoopDown, wantStatus: "failed", wantRejected: true},
		{name: "named managed loop failure on stdout", mcp: managedMcp, resume: true, failAt: "session/prompt", stdout: namedLoopDown, wantStatus: "failed", wantRejected: true},
		{name: "named managed loop failure in the gateway log", mcp: managedMcp, resume: true, failAt: "session/prompt", log: namedLoopLog, wantStatus: "failed", wantRejected: true},
		{name: "indented record echoed on stdout is ignored", mcp: managedMcp, resume: true, failAt: "session/prompt", stdout: echoedRecord, wantStatus: "completed"},
		{name: "guard unset keeps resume behavior", mcp: managedMcp, resume: true, failAt: "session/prompt", stderr: namedLoopDown, guardUnset: true, wantStatus: "completed"},
		{name: "guard off keeps resume behavior", mcp: managedMcp, resume: true, failAt: "session/prompt", stderr: namedLoopDown, guard: "off", wantStatus: "completed"},
		{name: "no managed mcp keeps outcome", resume: true, failAt: "session/prompt", stderr: loopDown, wantStatus: "completed"},
		{name: "healthy managed mcp", mcp: managedMcp, resume: true, wantStatus: "completed"},
		{name: "unmanaged server failure is ignored", mcp: managedMcp, resume: true, failAt: "session/resume", stderr: otherFailed, wantStatus: "completed"},
		{name: "unmanaged failure naming the loop is ignored", mcp: managedMcp, resume: true, failAt: "session/resume", stderr: otherLoopDown, wantStatus: "completed"},
		{name: "managed success at warning is ignored", mcp: managedMcp, resume: true, failAt: "session/resume", stderr: connectedOK, wantStatus: "completed"},
		{name: "echoed tool output is ignored", mcp: managedMcp, resume: true, failAt: "session/prompt", stderr: echoed, wantStatus: "completed"},
		{name: "indented record inside an echo is ignored", mcp: managedMcp, resume: true, failAt: "session/prompt", stderr: echoedRecord, wantStatus: "completed"},
		{name: "failure after a tool started keeps the turn", mcp: managedMcp, resume: true, failAt: "session/prompt", stderr: loopDown, tool: true, wantStatus: "completed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fakePath := filepath.Join(t.TempDir(), "hermes")
			writeTestExecutable(t, fakePath, []byte(fakeHermesMcpGuardScript()))
			// A failure an earlier run left in the log must not fail this one.
			home := t.TempDir()
			if err := os.MkdirAll(filepath.Join(home, "logs"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "logs", "gateway.log"), []byte(strings.ReplaceAll(gatewayLoopDown, `\n`, "\n")), 0o644); err != nil {
				t.Fatal(err)
			}
			flag := map[bool]string{true: "1"}
			env := map[string]string{
				"HERMES_HOME":         home,
				"HERMES_TEST_FAIL_AT": tc.failAt,
				"HERMES_TEST_STDERR":  tc.stderr,
				"HERMES_TEST_STDOUT":  tc.stdout,
				"HERMES_TEST_LOG":     tc.log,
				"HERMES_TEST_TOOL":    flag[tc.tool],
				"HERMES_TEST_HANG":    flag[tc.hang],
			}
			if !tc.guardUnset {
				env["HERMES_MCP_LOAD_GUARD"] = map[bool]string{true: "1", false: tc.guard}[tc.guard == ""]
			}
			backend, err := New("hermes", Config{
				ExecutablePath: fakePath,
				Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
				Env:            env,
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
				if tc.resume && result.SessionID != "ses_mcp" {
					t.Fatalf("SessionID=%q, want the resumed session kept", result.SessionID)
				}
				return
			}
			if !strings.Contains(result.Error, "doop_congvc_dev") || !strings.Contains(result.Error, "MCP") {
				t.Fatalf("error=%q, want it to name the managed MCP server", result.Error)
			}
			if strings.Contains(result.Error, "SECRET123") || strings.Contains(result.Error, "https://") {
				t.Fatalf("error=%q, must not repeat Hermes output that can carry credentials", result.Error)
			}
			if result.SessionID != "" {
				t.Fatalf("SessionID=%q, want it cleared so the session is not resumed again", result.SessionID)
			}
		})
	}
}
