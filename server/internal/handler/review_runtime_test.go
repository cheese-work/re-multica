package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestReviewRuntimeHoldsOpsReviewWithUnknownAuthor(t *testing.T) {
	review := createTestCustomStatus(t, "agent_review", "started").Key
	project := createWorkflowTestProject(t, "Review routing "+workflowTestSuffix())
	wf := createTestWorkflow(t, "Review routing "+workflowTestSuffix(), "in_progress", review)
	setProjectWorkflow(t, project, map[string]any{"workflow_id": wf.ID}).Want(200)
	runtime := dbfx.Runtime(t, "review", testutil.Cols{"provider": "codex"})
	reviewer := dbfx.Agent(t, "reviewer", runtime)
	setWorkflowHandoff(t, wf.ID, review, handToAgent(reviewer, "Review")).Want(200)
	useReviewRouting(t, "claude", "saver")
	for _, tc := range []struct {
		name, message string
		worker, hold  bool
	}{
		{name: "unknown plan author holds", message: "OpsReview request: " + reviewRuntimeTestMention(reviewer), hold: true},
		{name: "worker proceeds", worker: true},
		{name: "reviewer discussing a plan proceeds", message: reviewRuntimeTestMention(reviewer) + " no OpsReview is needed here"},
		{name: "reviewer receiving a verdict proceeds", message: "OpsReview (Claude) plan-123: PASS " + reviewRuntimeTestMention(reviewer)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent, message, step := reviewer, tc.message, review
			if tc.worker {
				agent = dbfx.Agent(t, "worker", runtime)
				message = "OpsReview request: " + reviewRuntimeTestMention(agent)
				step = "in_progress"
			}
			issue := dbfx.Issue(t, "Maintenance", testutil.Cols{"project_id": project, "status": step, "assignee_type": "agent", "assignee_id": agent})
			comment := dbfx.Comment(t, issue, message)
			task := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": runtime, "trigger_comment_id": comment, "workflow_step": step})
			claimed, _, _, raw := claimAgentInstructionsForTest(t, runtime)
			if (claimed != task) != tc.hold {
				t.Fatalf("claim = %q, task = %q, want hold = %v (%s)", claimed, task, tc.hold, raw)
			}
			if tc.hold {
				row, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(task))
				if err != nil || row.Status != "queued" {
					t.Fatalf("OpsReview must stay queued: %s %v", row.Status, err)
				}
			}
		})
	}
}

func reviewRuntimeTestMention(agent string) string {
	return "[@Agent](mention://agent/" + agent + ")"
}

func TestReviewRuntimeRoutesPRByStartedAuthor(t *testing.T) {
	for _, tc := range []struct {
		name, writer, limited, mode             string
		mixed, unknown, offline, stopAtStart    bool
		wantTarget, noOrder, independentBinding bool
	}{
		{name: "Anthropic saver", writer: "codex", limited: "claude", mode: "saver", wantTarget: true},
		{name: "OpenAI saver", writer: "claude", limited: "codex", mode: "saver", wantTarget: true},
		{name: "review provider stops after claim", writer: "claude", limited: "codex", mode: "saver", wantTarget: true, stopAtStart: true},
		{name: "unexpected author lab", writer: "codex", limited: "codex", mode: "saver", wantTarget: true},
		{name: "mixed authors", writer: "claude", limited: "codex", mode: "saver", mixed: true},
		{name: "unknown author", writer: "claude", limited: "codex", mode: "saver", unknown: true},
		{name: "stopped review provider", writer: "claude", limited: "codex", mode: "stop"},
		{name: "offline review runtime", writer: "claude", limited: "codex", mode: "saver", offline: true},
		{name: "independent binding without order", writer: "claude", limited: "codex", mode: "saver", noOrder: true, independentBinding: true, wantTarget: true},
		{name: "same-lab binding without order", writer: "claude", limited: "codex", mode: "saver", noOrder: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opposite := "codex"
			if tc.writer == opposite {
				opposite = "claude"
			}
			binding := tc.writer
			if tc.independentBinding {
				binding = opposite
			}
			f := newAgentReviewFixture(t, binding)
			dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed' WHERE id=$1", f.taskID)
			useReviewRouting(t, tc.limited, tc.mode)
			review := createTestCustomStatus(t, "agent_review", "started").Key
			project := createWorkflowTestProject(t, "Review routing "+workflowTestSuffix())
			wf := createTestWorkflow(t, "Review routing "+workflowTestSuffix(), "in_progress", review)
			setProjectWorkflow(t, project, map[string]any{"workflow_id": wf.ID}).Want(200)
			setWorkflowHandoff(t, wf.ID, review, handToAgent(f.reviewerID, "Review this PR")).Want(200)
			dbfx.Exec(t, "UPDATE issue SET project_id=$2,status=$3,assignee_type='agent',assignee_id=$4 WHERE id=$1", f.issueID, project, review, f.reviewerID)
			if !tc.independentBinding {
				dbfx.Exec(t, "UPDATE agent_task_queue SET runtime_id=$2 WHERE id=$1", f.authorTaskID, f.reviewerRuntime)
			}
			if tc.unknown {
				dbfx.Exec(t, "UPDATE agent_task_queue SET started_at=NULL WHERE id=$1", f.authorTaskID)
			}
			status := "online"
			if tc.offline {
				status = "offline"
			}
			target := dbfx.Runtime(t, "independent", testutil.Cols{"provider": opposite, "status": status})
			if tc.independentBinding {
				target = f.reviewerRuntime
			}
			var runtimeOrder []string
			if !tc.noOrder {
				runtimeOrder = []string{f.reviewerRuntime, target}
			}
			for i, runtime := range runtimeOrder {
				dbfx.Exec(t, `INSERT INTO agent_runtime_pool_member (workspace_id,agent_id,runtime_id,position,authorized_by)
     VALUES ($1,$2,$3,$4,$5)`, testWorkspaceID, f.reviewerID, runtime, i+1, testUserID)
				dbfx.Cleanup(t, "DELETE FROM agent_runtime_pool_member WHERE agent_id=$1 AND runtime_id=$2", f.reviewerID, runtime)
			}
			otherRun := testutil.Cols{"status": "cancelled", "issue_id": f.issueID, "runtime_id": target, "completed_at": reviewCommitTime.Add(time.Minute)}
			if tc.mixed {
				otherRun["started_at"] = reviewCommitTime.Add(-time.Minute)
			}
			dbfx.Task(t, f.authorID, otherRun)
			comment := dbfx.Comment(t, f.issueID, "Review this PR")
			task := dbfx.Task(t, f.reviewerID, testutil.Cols{
				"issue_id": f.issueID, "runtime_id": f.reviewerRuntime, "trigger_comment_id": comment, "workflow_step": review,
			})
			if err := testHandler.routeQueuedReviews(t.Context()); err != nil {
				t.Fatal(err)
			}
			row, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(task))
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantTarget {
				if row.RuntimeID != parseUUID(target) {
					t.Fatalf("review runtime = %s, want %s", uuidToString(row.RuntimeID), target)
				}
				claimed, _, _, raw := claimAgentInstructionsForTest(t, target)
				if claimed != task {
					t.Fatalf("independent runtime failed to claim review: %s", raw)
				}
				want := http.StatusOK
				if tc.stopAtStart {
					dbfx.Exec(t, `UPDATE workspace SET settings=jsonb_set(settings, '{provider_limits,codex,mode}', '"stop"') WHERE id=$1`, testWorkspaceID)
					want = http.StatusConflict
				}
				request := withURLParam(newOwnerDaemonRequest("POST", "/api/daemon/tasks/"+task+"/start", nil), "taskId", task)
				testutil.Call(t, testHandler.StartTask, request).Want(want)
				started, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(task))
				if err != nil || started.StartedAt.Valid == tc.stopAtStart {
					t.Fatalf("review start does not match admission: status=%s started=%v err=%v", started.Status, started.StartedAt.Valid, err)
				}
			} else {
				if claimed, _, _, _ := claimAgentInstructionsForTest(t, f.reviewerRuntime); claimed == task {
					t.Fatal("review started without eligible independent runtime")
				}
			}
		})
	}
}

func useReviewRouting(t *testing.T, provider, mode string) {
	t.Helper()
	var settings []byte
	dbfx.QueryRow(t, "SELECT settings FROM workspace WHERE id=$1", testWorkspaceID).Scan(&settings)
	dbfx.Cleanup(t, "UPDATE workspace SET settings=$2 WHERE id=$1", testWorkspaceID, settings)
	dbfx.Exec(t, `UPDATE workspace SET settings=COALESCE(settings,'{}') || jsonb_build_object(
  'runtime_fallback_enabled',true,'provider_limits',jsonb_build_object('enabled',true,$2::text,
  jsonb_build_object('mode',$3::text,'until',now()+interval '1 hour','reason','test'))) WHERE id=$1`, testWorkspaceID, provider, mode)
}

func TestReviewRuntimeCleanSession(t *testing.T) {
	id := parseUUID("00000000-0000-0000-0000-000000000001")
	entry := db.ListRuntimeFallbackEntriesRow{
		RuntimeID: id, Provider: "claude", RuntimePresent: true, Online: true, AuthorizerIsMember: true,
		OwnerID: id, AuthorizedBy: id, AgentOwnerID: id,
		Visibility: pgtype.Text{String: "public", Valid: true}, Model: pgtype.Text{String: "claude-sonnet-5-6", Valid: true},
	}
	entries := []db.ListRuntimeFallbackEntriesRow{entry}
	ordinary := reviewRuntimeEvidence{labs: []string{"anthropic"}, models: []string{"claude-opus-5-5"}, ordinary: true}
	if got := chooseReviewRuntime(entries, ordinary); got.id != id || !got.cleanSession {
		t.Fatalf("same-lab exception did not pick a different model: %+v", got)
	}
	mixed := reviewRuntimeEvidence{labs: []string{"anthropic", "openai"}, models: []string{"claude-opus-5-5", "gpt-6"}, ordinary: true}
	if got := chooseReviewRuntime(entries, mixed); got.id != id || !got.cleanSession {
		t.Fatalf("an ordinary PR by both labs got no clean session: %+v", got)
	}
	for _, evidence := range []reviewRuntimeEvidence{
		{labs: ordinary.labs, models: ordinary.models, ops: true, ordinary: true},
		{labs: ordinary.labs, models: []string{entry.Model.String}, ordinary: true},
		{labs: ordinary.labs, models: []string{""}, ordinary: true},
		{labs: ordinary.labs, models: ordinary.models},
		{labs: []string{"anthropic", "openai"}, models: []string{"claude-opus-5-5", "gpt-6"}},
		{labs: []string{"anthropic", "openai"}, models: []string{"claude-opus-5-5", "gpt-6"}, ops: true, ordinary: true},
		{labs: []string{"anthropic", "openai"}, models: []string{entry.Model.String, "gpt-6"}, ordinary: true},
		{labs: []string{"anthropic", "openai"}, models: []string{"claude-opus-5-5", ""}, ordinary: true},
		{labs: []string{"anthropic", "openai", ""}, models: []string{"claude-opus-5-5", "gpt-6", ""}, ordinary: true},
		{labs: []string{"anthropic", "google"}, models: []string{"claude-opus-5-5", "gemini-4"}, ordinary: true},
	} {
		if got := chooseReviewRuntime(entries, evidence); got.id.Valid {
			t.Fatalf("ineligible same-lab exception: %+v", evidence)
		}
	}
}
