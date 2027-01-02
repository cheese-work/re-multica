package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestDraftCIStallSource(t *testing.T) {
	ctx := t.Context()
	runtime := dbfx.Runtime(t, "draft CI")
	worker := dbfx.Agent(t, "draft author", runtime)
	issue := dbfx.Issue(t, "RC-1469 red draft", testutil.Cols{"status": "in_progress"})
	const branch = "agent/requeue-fixture"
	const head = "75a0a00000000000000000000000000000000001"
	const bot = "multica-test[bot]"
	commitAt := time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339)
	task := parseUUID(dbfx.Task(t, worker, testutil.Cols{
		"issue_id": issue, "runtime_id": runtime, "status": "completed", "started_at": time.Now().Add(-time.Minute),
		"completed_at": time.Now().Add(-time.Second),
	}))
	pr, err := testHandler.Queries.UpsertGitHubPullRequest(ctx, db.UpsertGitHubPullRequestParams{
		WorkspaceID: parseUUID(testWorkspaceID), InstallationID: 8758187, RepoOwner: "acme", RepoName: "draft-ci",
		PrNumber: 723, State: "draft", HeadSha: head, AuthorLogin: pgtype.Text{String: bot, Valid: true}, Branch: pgtype.Text{String: branch, Valid: true},
		PrCreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		PrUpdatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, "DELETE FROM github_pull_request WHERE id=$1", pr.ID)
	dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE pull_request_id=$1", pr.ID)
	dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issue)
	dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id, pull_request_id) VALUES ($1,$2)", issue, pr.ID)
	dbfx.Exec(t, "UPDATE github_pull_request SET snapshot_head_sha=$2, checks_rollup_state='FAILURE' WHERE id=$1", pr.ID, head)
	check := func(t *testing.T, want bool) {
		t.Helper()
		var got pgtype.UUID
		err := testPool.QueryRow(ctx, draftCIStallSource, parseUUID(issue), pr.ID, head, false, reviewCITimeoutNote(pr.PrNumber, head), pgtype.UUID{}, parseUUID(worker)).Scan(&got)
		if want && (err != nil || !got.Valid) {
			t.Fatalf("source = %v, %v, want a run for %s", got, err, worker)
		}
		if !want && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("source = %v, %v, want no candidate", got, err)
		}
	}
	check(t, true)
	dbfx.Exec(t, `INSERT INTO issue_wakeup
		(id, workspace_id, issue_id, agent_id, created_by, instruction, kind, mode, event_types, condition, enabled)
		VALUES (gen_random_uuid(), $1, $2, $3, $4, 'resume when checks finish', 'event', 'once', '{}',
		'{"type":"pull_request","event":"checks_finished"}', true)`, testWorkspaceID, issue, worker, testUserID)
	check(t, false)
	dbfx.Exec(t, `UPDATE issue_wakeup SET condition='{"type":"pull_request","event":"conflicts"}' WHERE issue_id=$1`, issue)
	check(t, true)
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='running' WHERE id=$1", task)
	check(t, false)
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed' WHERE id=$1", task)
	fixture, _ := newGitHubFixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"ghs_test","permissions":{"pull_requests":"read","checks":"read","statuses":"read"}}`)
		case strings.HasSuffix(r.URL.Path, "/pulls/723"):
			fmt.Fprintf(w, `{"head":{"sha":%q},"base":{"ref":"main"},"mergeable":false,"state":"open","draft":true,"merged":false,"labels":[],"updated_at":%q}`, head, time.Now().UTC().Format(time.RFC3339))
		case strings.HasSuffix(r.URL.Path, "/commits/"+head):
			fmt.Fprintf(w, `{"sha":%q,"author":{"login":%q,"type":"Bot"},"commit":{"author":{"name":"draft author (Multica)","date":%q}}}`, head, bot, commitAt)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			fmt.Fprintf(w, `{"total_count":1,"check_runs":[{"id":1,"head_sha":%q,"name":"backend","status":"completed","conclusion":"cancelled"}]}`, head)
		case strings.HasSuffix(r.URL.Path, "/rules/branches/main"):
			fmt.Fprint(w, `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"backend"}]}}]`)
		case strings.HasSuffix(r.URL.Path, "/branches/main"):
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/status"):
			fmt.Fprint(w, `{"total_count":0,"statuses":[]}`)
		default:
			http.NotFound(w, r)
		}
	})
	_, key := generateTestRSAKeyPEM(t)
	old := testHandler.PRRefresh
	testHandler.PRRefresh = testHandler.newPRRefresh(ghsnapshot.NewClient("424242", key, "https://api.github.com", fixture))
	t.Cleanup(func() { testHandler.PRRefresh = old })
	t.Run("shared Stop history", func(t *testing.T) {
		t.Setenv("MULTICA_FLOW_RECOVERY", "enabled")
		bulk := func(t *testing.T, stopped string) {
			w := httptest.NewRecorder()
			testHandler.CancelAgentTasks(w, withURLParam(newRequest(http.MethodPost, "/api/agents/"+worker+"/cancel-tasks", nil), "id", worker))
			if w.Code != http.StatusOK {
				t.Fatalf("cancel tasks = %d: %s", w.Code, w.Body.String())
			}
			var member bool
			dbfx.QueryRow(t, "SELECT cancelled_by_type='member' AND cancelled_by_id=$2 FROM agent_task_queue WHERE id=$1", stopped, testUserID).Scan(&member)
			if !member {
				t.Fatal("bulk Stop did not record the member")
			}
		}
		dbfx.ExerciseRecoveryStops(t, issue, worker, runtime, bulk, func(t *testing.T, allow bool) {
			check(t, allow)
			note := reviewCITimeoutNote(pr.PrNumber, head)
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id=$1 AND handoff_note=$2"), issue, note)
			if err := testHandler.observeDraftCIStall(t.Context(), parseUUID(issue), pr); err != nil {
				t.Fatal(err)
			}
			var sent bool
			dbfx.QueryRow(t, "SELECT EXISTS (SELECT 1 FROM agent_task_queue WHERE issue_id=$1 AND handoff_note=$2)", issue, note).Scan(&sent)
			if sent != allow {
				t.Fatalf("draft recovery queued = %t, want %t", sent, allow)
			}
		})
	})
	other := dbfx.Agent(t, "another agent on the same branch", runtime)
	dbfx.Task(t, other, testutil.Cols{
		"issue_id": issue, "runtime_id": runtime, "status": "completed", "started_at": time.Now().Add(-time.Minute),
		"completed_at": time.Now(), "branch_name": branch,
	})
	for range 2 {
		if err := testHandler.observeDraftCIStall(ctx, parseUUID(issue), pr); err != nil {
			t.Fatal(err)
		}
		check(t, false)
	}
	var marked int
	dbfx.QueryRow(t, `SELECT count(*) FROM agent_task_queue WHERE id=$1 AND context->'draft_ci_stall_heads' ? $2`,
		task, head).Scan(&marked)
	if marked != 1 {
		t.Fatal("log-only observation did not mark the author run")
	}
	t.Run("late red CI wakes the author despite a newer run on the branch", func(t *testing.T) {
		t.Setenv("MULTICA_FLOW_RECOVERY", "enabled")
		note := reviewCITimeoutNote(pr.PrNumber, head)
		dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id=$1 AND handoff_note=$2"), issue, note)
		for range 2 {
			if err := testHandler.observeDraftCIStall(t.Context(), parseUUID(issue), pr); err != nil {
				t.Fatal(err)
			}
		}
		var authored, total int
		dbfx.QueryRow(t, `SELECT count(*) FILTER (WHERE agent_id=$3), count(*) FROM agent_task_queue
			WHERE issue_id=$1 AND handoff_note=$2`, issue, note, worker).Scan(&authored, &total)
		if authored != 1 || total != 1 {
			t.Fatalf("late CI follow-ups: author=%d total=%d, want one for the author", authored, total)
		}
	})
	t.Setenv("MULTICA_FLOW_RECOVERY", "enabled")
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='running' WHERE id=$1", task)
	finished := completeTaskViaHandler(t, uuidToString(task), "Draft fix.")
	if finished.Code != http.StatusOK {
		t.Fatalf("completion with a queued CI follow-up = %d, want 200", finished.Code)
	}
	for range 2 {
		if err := testHandler.observeDraftCIStall(ctx, parseUUID(issue), pr); err != nil {
			t.Fatal(err)
		}
	}
	var dispatches int
	dbfx.QueryRow(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND handoff_note=$2",
		issue, reviewCITimeoutNote(pr.PrNumber, head)).Scan(&dispatches)
	if dispatches != 1 {
		t.Fatalf("red draft started %d follow-ups, want 1", dispatches)
	}
	var followup string
	dbfx.QueryRow(t, "SELECT id FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND handoff_note=$3",
		issue, worker, reviewCITimeoutNote(pr.PrNumber, head)).Scan(&followup)
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='running', started_at=now(), branch_name=$2 WHERE id=$1", followup, branch)
	t.Run("follow-up completes while the same head is red", func(t *testing.T) {
		if reply := completeTaskViaHandler(t, followup, "Still red."); reply.Code != http.StatusOK {
			t.Fatalf("follow-up completion = %d, want 200", reply.Code)
		}
		var status string
		dbfx.QueryRow(t, "SELECT status FROM agent_task_queue WHERE id=$1", followup).Scan(&status)
		dbfx.QueryRow(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND handoff_note=$2",
			issue, reviewCITimeoutNote(pr.PrNumber, head)).Scan(&dispatches)
		if status != "completed" || dispatches != 1 {
			t.Fatalf("follow-up status = %s, total follow-ups = %d, want completed and 1", status, dispatches)
		}
	})
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed' WHERE id=$1", followup)
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='running' WHERE id=$1", task)
	dbfx.Exec(t, `UPDATE issue_wakeup SET condition='{"type":"pull_request","event":"checks_finished"}' WHERE issue_id=$1`, issue)
	if reply := completeTaskViaHandler(t, uuidToString(task), "Waiting for CI."); reply.Code != http.StatusOK {
		t.Fatalf("completion with a checks wait = %d, want 200", reply.Code)
	}
}
