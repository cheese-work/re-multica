package service

import (
	"context"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/agent"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestHermesManagedMcpRetryBudgetAndDelay(t *testing.T) {
	const raw = "hermes could not load managed MCP server(s) multica_apps: the connection or tool discovery failed. The run stopped instead of continuing without their tools"
	reason := taskfailure.Classify(raw).String()
	task := db.AgentTaskQueue{Attempt: 1, MaxAttempts: 2, IssueID: pgtype.UUID{Valid: true}}
	if !retryEligible(reason, task) {
		t.Fatal("managed MCP outage must retry")
	}
	schedule := retrySchedule(reason, raw)
	for attempt, want := range []time.Duration{30 * time.Second, 2 * time.Minute, 5 * time.Minute} {
		task.Attempt = int32(attempt + 1)
		if !retryEligible(reason, task) {
			t.Fatalf("attempt %d must retry", task.Attempt)
		}
		if got := retryDelayForAttempt(schedule, task.Attempt); got != want {
			t.Errorf("delay = %v, want %v", got, want)
		}
	}
	if !resumeUnsafeFailureReason(reason) {
		t.Fatal("MCP outage session must not be resumed")
	}
	task.Attempt = 4
	if retryEligible(reason, task) {
		t.Fatal("exhausted run must remain failed")
	}
	task.Attempt, task.MaxAttempts = 1, 1
	if retryEligible(reason, task) {
		t.Fatal("explicitly disabled retry must stay disabled")
	}
	task.MaxAttempts = 2
	task.AutopilotRunID.Valid = true
	if retryEligible(reason, task) {
		t.Fatal("autopilot owns its retry policy")
	}
}

func TestHermesManagedMcpRetryChildStartsFresh(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake ACP uses a shell executable")
	}
	f, _, issueID, agentID := wakeFixture(t)
	runtimeID := f.Runtime(t, "hermes-mcp-test")
	f.Exec(t, "UPDATE agent SET runtime_id=$2 WHERE id=$1", agentID, runtimeID)
	parentID := f.Task(t, agentID, testutil.Cols{
		"runtime_id": runtimeID, "issue_id": issueID, "status": "failed", "attempt": 1, "max_attempts": 2,
		"failure_reason": "managed_mcp_unavailable", "session_id": "rejected-mcp-session",
	})
	parent, err := f.q.GetAgentTask(context.Background(), parseTestUUID(t, parentID))
	if err != nil {
		t.Fatal(err)
	}
	child, err := f.svc.TaskSvc.MaybeRetryFailedTask(context.Background(), parent)
	if err != nil || child == nil {
		t.Fatalf("retry: %v, child=%+v", err, child)
	}
	if !child.ForceFreshSession || child.SessionID.Valid {
		t.Fatalf("child resumes rejected session: %+v", child)
	}
	replayHermesRetryChild(t, child.SessionID.String)
	if child.Status != "deferred" || !child.FireAt.Valid || child.MaxAttempts != 4 || child.Attempt != 2 {
		t.Fatalf("child must persist cooldown and budget: %+v", child)
	}
	for failedAttempt := int32(2); failedAttempt <= 4; failedAttempt++ {
		f.Exec(t, "UPDATE agent_task_queue SET status='failed', failure_reason='managed_mcp_unavailable' WHERE id=$1", child.ID)
		failed, err := f.q.GetAgentTask(t.Context(), child.ID)
		if err != nil {
			t.Fatal(err)
		}
		next, err := f.svc.TaskSvc.MaybeRetryFailedTask(t.Context(), failed)
		if err != nil {
			t.Fatal(err)
		}
		if failedAttempt == 4 {
			if next != nil {
				t.Fatal("exhausted retry chain must remain failed")
			}
			break
		}
		if next == nil || !next.ForceFreshSession || next.SessionID.Valid || next.Attempt != failedAttempt+1 {
			t.Fatalf("retry chain: %+v", next)
		}
		child = next
	}

}

// Replays the session selected by the persisted retry child. The fake runtime
// refuses resume and only completes when the required managed server is sent.
func replayHermesRetryChild(t *testing.T, resume string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hermes")
	script := `#!/bin/sh
while IFS= read -r line; do
 id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
 [ -n "$id" ] || continue
 case "$line" in
  *'"method":"initialize"'*)
   printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"mcpCapabilities":{"http":true}}}}\n' "$id" ;;
  *'"method":"session/resume"'*) exit 1 ;;
  *'"method":"session/new"'*)
   case "$line" in *'"name":"doop"'*) ;; *) exit 1 ;; esac
   printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"tools-loaded"}}\n' "$id" ;;
  *'"method":"session/prompt"'*)
   printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id" ;;
 esac
done
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	backend, err := agent.New("hermes", agent.Config{ExecutablePath: path,
		Env: map[string]string{"HERMES_HOME": t.TempDir(), "HERMES_MCP_LOAD_GUARD": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	session, err := backend.Execute(t.Context(), "use required tools", agent.ExecOptions{
		Timeout: 10 * time.Second, ResumeSessionID: resume, ResumeExpected: resume != "",
		McpConfig: []byte(`{"mcpServers":{"doop":{"type":"http","url":"https://doop.example.test/mcp"}}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	for range session.Messages {
	}
	result := <-session.Result
	if result.Status != "completed" || result.SessionID != "tools-loaded" {
		t.Fatalf("retry replay: %+v", result)
	}
}
