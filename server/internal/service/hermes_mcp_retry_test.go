package service

import (
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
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
	if delay := retryDelayForAttempt(reason, 1); delay != 5*time.Second {
		t.Errorf("delay = %v, want 5s", delay)
	}
	task.Attempt = 2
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
