//go:build unix

package daemon

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// fakeHermesRefusedResume replays RC-726: a daemon stop left the session with
// accepted input, so Hermes resumes it and then refuses the prompt.
const fakeHermesRefusedResume = `#!/bin/sh
resumed=
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  [ -n "$id" ] || continue
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{}}}\n' "$id" ;;
    *'"method":"session/resume"'*)
      resumed=1
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses_old"}}\n' "$id" ;;
    *'"method":"session/new"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses_fresh"}}\n' "$id" ;;
    *'"method":"session/prompt"'*)
      if [ -n "$resumed" ]; then
        printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"Internal error","data":{"details":"unknown_execution: do not resend accepted input; inspect the session"}}}\n' "$id"
      else
        printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id"
      fi ;;
    *'"method":"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id" ;;
  esac
done
`

func TestHermesRefusedResumeRunsAgainInFreshSession(t *testing.T) {
	fakePath := filepath.Join(t.TempDir(), "hermes")
	writeTestExecutable(t, fakePath, []byte(fakeHermesRefusedResume))
	backend, err := agent.New("hermes", agent.Config{ExecutablePath: fakePath,
		Env:    map[string]string{"HERMES_HOME": t.TempDir()},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	run := func(resume string) agent.Result {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		session, err := backend.Execute(ctx, "do the task", agent.ExecOptions{
			Timeout: 10 * time.Second, ResumeSessionID: resume, ResumeExpected: resume != "",
		})
		if err != nil {
			t.Fatal(err)
		}
		for range session.Messages {
		}
		return <-session.Result
	}

	first := run("ses_old")
	if first.Status != "failed" || !strings.Contains(first.Error, "unknown_execution") {
		t.Fatalf("first attempt %+v: want the refusal", first)
	}
	if !first.ResumeRejected || first.SessionID != "" {
		t.Fatalf("first attempt %+v: want the refused session retired", first)
	}
	if !shouldRetryWithFreshSession(first, "ses_old", 0, "hermes") {
		t.Fatalf("first attempt %+v: want one fresh-session retry", first)
	}
	retry := run("")
	if retry.Status != "completed" || retry.SessionID != "ses_fresh" {
		t.Fatalf("retry %+v: want completed on ses_fresh", retry)
	}
}

// When the fresh session fails too, the reported error must still name the
// refusal: the server blocks the issue on it instead of leaving it in_progress.
func TestReconcileFreshRetryKeepsRefusedResumeVisible(t *testing.T) {
	first := agent.Result{Status: "failed", Error: "hermes session/prompt failed: unknown_execution: do not resend accepted input", ResumeRejected: true}
	for name, tt := range map[string]struct {
		retry       agent.Result
		wantRefused bool
	}{
		"new session":   {agent.Result{Status: "failed", Error: "boom", SessionID: "ses_fresh"}, true},
		"no session":    {agent.Result{Status: "failed", Error: "boom"}, true},
		"idle watchdog": {agent.Result{Status: "idle_watchdog", Error: "idle timeout", SessionID: "ses_fresh"}, true},
		"completed":     {agent.Result{Status: "completed", SessionID: "ses_fresh"}, false},
		"cancelled":     {agent.Result{Status: "cancelled", SessionID: "ses_fresh"}, false},
	} {
		got, _ := reconcileFreshRetryResult(first, nil, 0, tt.retry, 0, nil)
		if strings.Contains(got.Error, "unknown_execution") != tt.wantRefused {
			t.Errorf("%s: error = %q, refusal named want %v", name, got.Error, tt.wantRefused)
		}
	}
}
