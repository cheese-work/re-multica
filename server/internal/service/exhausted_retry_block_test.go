package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// failWorkerTask fails one worker task on an in_progress issue through the
// daemon report path or the sweeper path.
func failWorkerTask(t *testing.T, f *delegatedFailureFixture, svc *TaskService, sweeper bool, reason string, attempt, maxAttempts int32) {
	t.Helper()
	ctx := t.Context()
	fx := dbfx.New(f.pool, f.workspaceID, f.userID)
	fx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.workerIssue)
	id := f.insertWorkerTask(t, "running", "comment", attempt, maxAttempts)
	errMsg := "dial tcp: connection refused"
	if reason == "agent_error.provider_capacity_or_rate_limit" {
		errMsg = "API Error: 529 Overloaded"
	}
	if !sweeper {
		if _, err := svc.FailTask(ctx, id, errMsg, "", "", "", reason, false, "", ""); err != nil {
			t.Fatalf("FailTask: %v", err)
		}
		return
	}
	fx.Exec(t, `UPDATE agent_task_queue SET status = 'failed', completed_at = now(), failure_reason = $2, error = $3 WHERE id = $1`, id, reason, errMsg)
	failed, err := svc.Queries.GetAgentTask(ctx, id)
	if err != nil {
		t.Fatalf("load failed task: %v", err)
	}
	svc.HandleFailedTasks(ctx, []db.AgentTaskQueue{failed})
}

func workerIssueState(t *testing.T, f *delegatedFailureFixture) (status string, notes string) {
	t.Helper()
	if err := f.pool.QueryRow(t.Context(), `
		SELECT i.status, COALESCE((SELECT string_agg(content, E'\n') FROM comment c WHERE c.issue_id = i.id AND c.type = 'system'), '')
		FROM issue i WHERE i.id = $1`, f.workerIssue).Scan(&status, &notes); err != nil {
		t.Fatalf("read worker issue: %v", err)
	}
	return status, notes
}

func TestExhaustedTransientRetriesBlockInProgressIssue(t *testing.T) {
	for _, tc := range []struct {
		reason  string
		attempt int32
		max     int32
		want    string
	}{
		{"timeout", 2, 2, "attempt 2 of 2"},
		{"agent_error.provider_network", 3, 2, "attempt 3 of 3"},
		{"runtime_reconnect_timeout", 2, 2, "attempt 2 of 2"},
		{"agent_error.provider_capacity_or_rate_limit", 4, 4, "attempt 4 of 4"},
	} {
		for _, path := range []string{"daemon", "sweeper"} {
			t.Run(tc.reason+"/"+path, func(t *testing.T) {
				f, svc := seedDelegatedFailureFixture(t)
				failWorkerTask(t, f, svc, path == "sweeper", tc.reason, tc.attempt, tc.max)

				status, notes := workerIssueState(t, f)
				if status != "blocked" {
					t.Fatalf("issue status = %q, want blocked", status)
				}
				for _, want := range []string{"`" + tc.reason + "`", tc.want, "Next action"} {
					if !strings.Contains(notes, want) {
						t.Errorf("system comments %q lack %q", notes, want)
					}
				}
			})
		}
	}
}

// seedChildDoneWakeup gives the worker issue one sub-issue and the platform
// rule that resumes the issue when its sub-issues are done.
func seedChildDoneWakeup(t *testing.T, f *delegatedFailureFixture, fx *dbfx.Fixture, childStatus string) {
	t.Helper()
	fx.Exec(t, `INSERT INTO issue (workspace_id, title, status, creator_type, creator_id, parent_issue_id, number) VALUES ($1, 'child', $2, 'member', $3, $4, 3)`,
		f.workspaceID, childStatus, f.userID, f.workerIssue)
	fx.Exec(t, `INSERT INTO issue_wakeup (id, workspace_id, issue_id, instruction, kind, mode, event_types, condition, system_rule)
		VALUES (gen_random_uuid(), $1, $2, '', 'event', 'continuous', '{child_done}', '{"type":"children_done"}', 'child_done')
		ON CONFLICT (issue_id, system_rule) WHERE system_rule IS NOT NULL DO NOTHING`,
		f.workspaceID, f.workerIssue)
}

// A platform rule with nothing left to fire resumes nothing.
func TestExhaustedTransientRetriesBlockPastSpentSystemWakeup(t *testing.T) {
	f, svc := seedDelegatedFailureFixture(t)
	seedChildDoneWakeup(t, f, dbfx.New(f.pool, f.workspaceID, f.userID), "done")
	failWorkerTask(t, f, svc, true, "timeout", 2, 2)

	if status, _ := workerIssueState(t, f); status != "blocked" {
		t.Fatalf("issue status = %q, want blocked", status)
	}
}

// One sweep can fail two agents' runs on the same issue. The outcome does not
// depend on which one the sweep lists first.
func TestSweepWithTwoFailuresOnOneIssueIgnoresTheirOrder(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		attempt      int32
		retried      int
		want         string
	}{
		{"other run retried", "timeout", 1, 1, "in_progress"},
		{"other run not retryable", "agent_error.process_failure", 1, 0, "blocked"},
	} {
		for _, exhaustedFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/exhausted first %v", tc.name, exhaustedFirst), func(t *testing.T) {
				f, svc := seedDelegatedFailureFixture(t)
				fx := dbfx.New(f.pool, f.workspaceID, f.userID)
				fx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.workerIssue)
				fail := func(agentID, reason string, attempt int32) db.AgentTaskQueue {
					id := f.insertWorkerTask(t, "running", "comment", attempt, 2)
					fx.Exec(t, `UPDATE agent_task_queue SET agent_id = $2, status = 'failed', completed_at = now(), failure_reason = $3, error = 'run failed' WHERE id = $1`, id, agentID, reason)
					task, err := svc.Queries.GetAgentTask(t.Context(), id)
					if err != nil {
						t.Fatal(err)
					}
					return task
				}
				batch := []db.AgentTaskQueue{fail(f.worker, "timeout", 2), fail(f.coordinator, tc.reason, tc.attempt)}
				if !exhaustedFirst {
					slices.Reverse(batch)
				}
				if retried := svc.HandleFailedTasks(t.Context(), batch); retried != tc.retried {
					t.Fatalf("retried = %d, want %d", retried, tc.retried)
				}
				if status, _ := workerIssueState(t, f); status != tc.want {
					t.Fatalf("issue status = %q, want %q", status, tc.want)
				}
			})
		}
	}
}

// The status and its explanation commit together: when the comment cannot be
// written, the issue is not left blocked without a reason.
func TestBlockedStatusRollsBackWithoutItsExplanation(t *testing.T) {
	f, svc := seedDelegatedFailureFixture(t)
	fx := dbfx.New(f.pool, f.workspaceID, f.userID)
	fx.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.workerIssue)
	// Named and filtered by this fixture's issue, so other packages' comments
	// on the shared table are not touched.
	name := "reject_blocked_note_" + strings.ReplaceAll(f.workerIssue, "-", "")
	t.Cleanup(func() {
		if err := dbfx.ExecDDL(context.Background(), f.pool, fmt.Sprintf(`DROP TRIGGER IF EXISTS %[1]s ON comment; DROP FUNCTION IF EXISTS %[1]s()`, name)); err != nil {
			t.Errorf("drop comment failure trigger: %v", err)
		}
	})
	if err := dbfx.ExecDDL(t.Context(), f.pool, fmt.Sprintf(`
		CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected comment failure'; END $$;
		CREATE TRIGGER %[1]s BEFORE INSERT ON comment FOR EACH ROW WHEN (NEW.issue_id = '%[2]s') EXECUTE FUNCTION %[1]s()`, name, f.workerIssue)); err != nil {
		t.Fatalf("install comment failure trigger: %v", err)
	}
	task := failedTimeoutTask(t, f, svc)
	published := 0
	svc.Bus.SubscribeAll(func(events.Event) { published++ })

	svc.blockIssueAfterExhaustedRetries(t.Context(), task)
	if status, _ := workerIssueState(t, f); status != "in_progress" {
		t.Fatalf("status = %q, want in_progress", status)
	}
	if published != 0 {
		t.Fatalf("published %d events for a rolled back change", published)
	}
}

// Deleting the comment that started the run must not stop the issue from
// being blocked: the explanation then starts its own thread.
func TestBlockedExplanationSurvivesDeletedTriggerComment(t *testing.T) {
	f, svc := seedDelegatedFailureFixture(t)
	dbfx.New(f.pool, f.workspaceID, f.userID).Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.workerIssue)
	task := failedTimeoutTask(t, f, svc)
	task.TriggerCommentID = dbid.NewV7()

	svc.blockIssueAfterExhaustedRetries(t.Context(), task)
	if status, notes := workerIssueState(t, f); status != "blocked" || !strings.Contains(notes, "`timeout`") {
		t.Fatalf("status = %q, comments = %q; want blocked with its explanation", status, notes)
	}
}

func failedTimeoutTask(t *testing.T, f *delegatedFailureFixture, svc *TaskService) db.AgentTaskQueue {
	t.Helper()
	task, err := svc.Queries.GetAgentTask(t.Context(), f.insertWorkerTask(t, "failed", "comment", 2, 2))
	if err != nil {
		t.Fatal(err)
	}
	task.FailureReason = pgtype.Text{String: "timeout", Valid: true}
	return task
}

// RC-726: a refused resume that the daemon's fresh session did not recover has
// no further retry, so the issue must not stay in_progress.
func TestRefusedResumeBlocksInProgressIssue(t *testing.T) {
	f, svc := seedDelegatedFailureFixture(t)
	dbfx.New(f.pool, f.workspaceID, f.userID).Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, f.workerIssue)
	id := f.insertWorkerTask(t, "running", "comment", 2, 2)
	errMsg := "hermes session/prompt failed: unknown_execution: do not resend accepted input"
	if _, err := svc.FailTask(t.Context(), id, errMsg, "", "", "", "agent_error.provider_server_error", false, "", ""); err != nil {
		t.Fatalf("FailTask: %v", err)
	}
	status, notes := workerIssueState(t, f)
	if status != "blocked" || !strings.Contains(notes, "refused to resume") {
		t.Fatalf("status = %q, comments = %q; want blocked with its explanation", status, notes)
	}
}

// A deliberate wait or an unfinished run still resumes the issue, so an
// exhausted failure beside it leaves the status alone.
func TestExhaustedTransientRetriesLeavePendingWorkAlone(t *testing.T) {
	waits := map[string]func(t *testing.T, f *delegatedFailureFixture, fx *dbfx.Fixture){
		"registered wakeup": func(t *testing.T, f *delegatedFailureFixture, fx *dbfx.Fixture) {
			fx.Exec(t, `INSERT INTO issue_wakeup (id, workspace_id, issue_id, agent_id, instruction, kind, mode, next_fire_at)
				VALUES (gen_random_uuid(), $1, $2, $3, 'check the deploy', 'at', 'once', now() + interval '1 hour')`,
				f.workspaceID, f.workerIssue, f.worker)
		},
		"unanswered question": func(t *testing.T, f *delegatedFailureFixture, fx *dbfx.Fixture) {
			fx.Exec(t, `INSERT INTO comment (workspace_id, issue_id, author_type, author_id, content, question)
				VALUES ($1, $2, 'agent', $3, 'which one?', '{}'::jsonb)`,
				f.workspaceID, f.workerIssue, f.worker)
		},
		"open blocker": func(t *testing.T, f *delegatedFailureFixture, fx *dbfx.Fixture) {
			fx.Exec(t, `WITH blocker AS (
					INSERT INTO issue (workspace_id, title, creator_type, creator_id, number) VALUES ($1, 'blocker', 'member', $3, 3) RETURNING id
				)
				INSERT INTO issue_blocker (workspace_id, issue_id, blocker_issue_id, created_by_type, created_by_id)
				SELECT $1, $2, id, 'member', $3 FROM blocker`,
				f.workspaceID, f.workerIssue, f.userID)
		},
		"sub-issue wakeup": func(t *testing.T, f *delegatedFailureFixture, fx *dbfx.Fixture) {
			seedChildDoneWakeup(t, f, fx, "in_progress")
		},
		"pending system wakeup": func(t *testing.T, f *delegatedFailureFixture, fx *dbfx.Fixture) {
			seedChildDoneWakeup(t, f, fx, "done")
			fx.Exec(t, `UPDATE issue_wakeup SET next_fire_at = now() + interval '1 minute' WHERE issue_id = $1`, f.workerIssue)
		},
		"deferred run": func(t *testing.T, f *delegatedFailureFixture, fx *dbfx.Fixture) {
			id := f.insertWorkerTask(t, "deferred", "comment", 1, 2)
			fx.Exec(t, `UPDATE agent_task_queue SET fire_at = now() + interval '1 hour' WHERE id = $1`, util.UUIDToString(id))
		},
	}
	for name, seed := range waits {
		for _, path := range []string{"daemon", "sweeper"} {
			t.Run(name+"/"+path, func(t *testing.T) {
				f, svc := seedDelegatedFailureFixture(t)
				seed(t, f, dbfx.New(f.pool, f.workspaceID, f.userID))
				failWorkerTask(t, f, svc, path == "sweeper", "timeout", 2, 2)

				if status, _ := workerIssueState(t, f); status != "in_progress" {
					t.Fatalf("issue status = %q, want in_progress", status)
				}
			})
		}
	}
}

// Only exhausted transient failures are handled; other failures keep the
// behaviour of their path.
func TestNonTransientFailureKeepsExistingRecovery(t *testing.T) {
	for path, want := range map[string]string{"daemon": "in_progress", "sweeper": "todo"} {
		t.Run(path, func(t *testing.T) {
			f, svc := seedDelegatedFailureFixture(t)
			failWorkerTask(t, f, svc, path == "sweeper", "agent_error.process_failure", 2, 2)

			if status, _ := workerIssueState(t, f); status != want {
				t.Fatalf("issue status = %q, want %q", status, want)
			}
		})
	}
}
