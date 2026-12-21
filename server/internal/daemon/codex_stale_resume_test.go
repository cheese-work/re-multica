package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

// TestGateCodexResumeToIdle pins the opt-in stale-resume cutoff: once a Codex
// thread has been idle longer than the provider's prompt cache keeps its prefix,
// resuming it re-bills the whole history as uncached input on the first call.
// With MULTICA_CODEX_RESUME_MAX_IDLE set, an issue run whose prior rollout was
// last written longer ago than the limit starts a fresh thread instead and
// carries the existing continuity notice. Runs without an issue (chat, doc
// discussion) keep their resume. With the limit unset (the default) nothing
// changes.
func TestGateCodexResumeToIdle(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	codexHome := filepath.Join(t.TempDir(), "codex-home")
	seed := func(sessionID string, lastWrite time.Time) {
		t.Helper()
		path := filepath.Join(codexHome, "sessions", "2026", "12", "21",
			"rollout-2026-12-21T00-00-00-"+sessionID+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir sessions: %v", err)
		}
		if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
			t.Fatalf("write rollout: %v", err)
		}
		if err := os.Chtimes(path, lastWrite, lastWrite); err != nil {
			t.Fatalf("chtimes rollout: %v", err)
		}
	}
	seed("stale-session", now.Add(-2*time.Hour))
	seed("warm-session", now.Add(-10*time.Minute))

	tests := []struct {
		name        string
		provider    string
		sessionID   string
		chatSession string
		docID       string
		noIssue     bool
		maxIdle     time.Duration
		wantSession string
	}{
		{name: "stale rollout drops resume", provider: "codex", sessionID: "stale-session", maxIdle: time.Hour, wantSession: ""},
		{name: "warm rollout keeps resume", provider: "codex", sessionID: "warm-session", maxIdle: time.Hour, wantSession: "warm-session"},
		{name: "unset limit keeps stale resume", provider: "codex", sessionID: "stale-session", maxIdle: 0, wantSession: "stale-session"},
		{name: "chat session keeps stale resume", provider: "codex", sessionID: "stale-session", chatSession: "chat-1", maxIdle: time.Hour, wantSession: "stale-session"},
		{name: "non-codex provider is a no-op", provider: "claude", sessionID: "stale-session", maxIdle: time.Hour, wantSession: "stale-session"},
		{name: "missing rollout is left to the presence gate", provider: "codex", sessionID: "gone-session", maxIdle: time.Hour, wantSession: "gone-session"},
		// Doc discussion runs resume a session the handler supplies without an
		// issue; the issue-history notice would be wrong there.
		{name: "doc run keeps stale resume", provider: "codex", sessionID: "stale-session", docID: "doc-1", noIssue: true, maxIdle: time.Hour, wantSession: "stale-session"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task := Task{IssueID: "issue-1", PriorSessionID: tt.sessionID, ChatSessionID: tt.chatSession, DocID: tt.docID}
			if tt.noIssue {
				task.IssueID = ""
			}
			taskCtx := execenv.TaskContextForEnv{PriorSessionResumed: true}

			gateCodexResumeToIdle(&task, &taskCtx, tt.provider, codexHome, tt.maxIdle, now, slog.Default())

			if task.PriorSessionID != tt.wantSession {
				t.Fatalf("PriorSessionID = %q, want %q", task.PriorSessionID, tt.wantSession)
			}
			dropped := tt.wantSession == ""
			if taskCtx.PriorSessionResumed == dropped {
				t.Fatalf("PriorSessionResumed = %v, want %v", taskCtx.PriorSessionResumed, !dropped)
			}
			// A dropped resume must reach the prompt as the continuity notice so
			// the agent re-reads the issue instead of assuming prior turns.
			if task.PriorSessionResumeUnavailable != dropped || taskCtx.PriorSessionResumeUnavailable != dropped {
				t.Fatalf("PriorSessionResumeUnavailable = (task %v, ctx %v), want %v",
					task.PriorSessionResumeUnavailable, taskCtx.PriorSessionResumeUnavailable, dropped)
			}
		})
	}
}

// TestLoadConfig_CodexResumeMaxIdle pins that the cutoff is off unless the
// operator sets MULTICA_CODEX_RESUME_MAX_IDLE, and that unsetting it (or "0")
// turns it back off.
func TestLoadConfig_CodexResumeMaxIdle(t *testing.T) {
	stageFakeAgent(t)
	for _, tc := range []struct {
		env  string
		want time.Duration
	}{
		{env: "", want: 0},
		{env: "1h", want: time.Hour},
		{env: "0", want: 0},
	} {
		t.Setenv("MULTICA_CODEX_RESUME_MAX_IDLE", tc.env)
		cfg, err := LoadConfig(Overrides{
			ServerURL:      "http://localhost:8080",
			WorkspacesRoot: t.TempDir(),
		})
		if err != nil {
			t.Fatalf("LoadConfig with %q: %v", tc.env, err)
		}
		if cfg.CodexResumeMaxIdle != tc.want {
			t.Fatalf("CodexResumeMaxIdle with %q = %s, want %s", tc.env, cfg.CodexResumeMaxIdle, tc.want)
		}
	}
}
