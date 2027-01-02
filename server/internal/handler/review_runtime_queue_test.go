package handler

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	queueAuthorClaude = "claude-opus-5-5"
	queueAuthorCodex  = "gpt-6"
	queueReviewClaude = "claude-sonnet-5-6"
)

type reviewQueueFixture struct {
	agentReviewFixture
	claude, codex, review string
}

// newReviewQueueFixture queues a review of a PR with the given commits by one
// agent. Runs on the linked issue cover the codex and claude commits; a Codex
// run on another issue covers the elsewhere commits.
func newReviewQueueFixture(t *testing.T, codex, claude, elsewhere int) reviewQueueFixture {
	t.Helper()
	f := reviewQueueFixture{agentReviewFixture: newAgentReviewFixture(t, "claude")}
	dbfx.Exec(t, "DELETE FROM agent_task_queue WHERE id IN ($1,$2)", f.taskID, f.authorTaskID)
	useReviewRouting(t, "codex", "saver")
	step := createTestCustomStatus(t, "agent_review", "started").Key
	project := createWorkflowTestProject(t, "Review queue "+workflowTestSuffix())
	wf := createTestWorkflow(t, "Review queue "+workflowTestSuffix(), "in_progress", step)
	setProjectWorkflow(t, project, map[string]any{"workflow_id": wf.ID}).Want(200)
	setWorkflowHandoff(t, wf.ID, step, handToAgent(f.reviewerID, "Review this PR")).Want(200)
	dbfx.Exec(t, "UPDATE issue SET project_id=$2,status=$3,assignee_type='agent',assignee_id=$4 WHERE id=$1", f.issueID, project, step, f.reviewerID)
	f.claude = f.reviewerRuntime
	f.codex = dbfx.Runtime(t, "queue-codex", testutil.Cols{"provider": "codex"})
	for i, runtime := range []string{f.claude, f.codex} {
		dbfx.Exec(t, `INSERT INTO agent_runtime_pool_member (workspace_id,agent_id,runtime_id,position,authorized_by,model)
			VALUES ($1,$2,$3,$4,$5,$6)`, testWorkspaceID, f.reviewerID, runtime, i+1, testUserID, []string{queueReviewClaude, queueAuthorCodex}[i])
		dbfx.Cleanup(t, "DELETE FROM agent_runtime_pool_member WHERE agent_id=$1 AND runtime_id=$2", f.reviewerID, runtime)
	}
	var commits []any
	at := reviewCommitTime
	for _, group := range []struct {
		count                 int
		issue, runtime, model string
	}{
		{codex, f.issueID, f.codex, queueAuthorCodex},
		{claude, f.issueID, f.claude, queueAuthorClaude},
		{elsewhere, f.otherIssue, f.codex, queueAuthorCodex},
	} {
		if group.count == 0 {
			continue
		}
		start := at
		for range group.count {
			at = at.Add(time.Minute)
			commits = append(commits, reviewAuthorCommit(f.authorName+" (Multica)", at, at))
		}
		run := dbfx.Task(t, f.authorID, testutil.Cols{"status": "completed", "issue_id": group.issue, "runtime_id": group.runtime,
			"started_at": start.Add(time.Second), "completed_at": at.Add(time.Second), "workflow_step": "in_progress"})
		putQueueReceipt(t, run, group.issue, group.model)
		at = at.Add(time.Hour)
	}
	f.gh.set(func(g *fakeReviewGitHub) { g.commits = commits })
	f.review = dbfx.Task(t, f.reviewerID, testutil.Cols{"issue_id": f.issueID, "runtime_id": f.claude, "workflow_step": step})
	return f
}

func putQueueReceipt(t *testing.T, task, issue, model string) {
	t.Helper()
	if err := testHandler.Queries.UpsertTaskContextReceipt(t.Context(), db.UpsertTaskContextReceiptParams{
		TaskID: parseUUID(task), WorkspaceID: parseUUID(testWorkspaceID), IssueID: parseUUID(issue),
		Receipt: fmt.Appendf(nil, `{"schema_version":1,"resumed_session":false,"model":%q}`, model),
	}); err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, "DELETE FROM task_context_receipt WHERE task_id=$1", task)
}

func (f reviewQueueFixture) route(t *testing.T) db.AgentTaskQueue {
	t.Helper()
	if err := testHandler.routeQueuedReview(t.Context(), parseUUID(f.review)); err != nil {
		t.Fatal(err)
	}
	row, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(f.review))
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// Each case is one pull request that waited with no message in the measured
// queue. Unlinked runs can prove a lab for cross-lab review. PRs by both
// labs with linked model evidence can still get a clean session.
func TestReviewRuntimeMeasuredQueue(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		codex, claude, elsewhere int
		clean                    bool
	}{
		{"PR 693", 5, 0, 1, false},
		{"PR 694", 5, 0, 1, false},
		{"PR 662", 8, 0, 1, false},
		{"PR 485", 21, 0, 1, false},
		{"PR in another repository", 1, 0, 1, false},
		{"PR 701", 3, 1, 0, true},
		{"PR 235", 21, 9, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewQueueFixture(t, tc.codex, tc.claude, tc.elsewhere)
			dbfx.Exec(t, "UPDATE agent_task_queue SET runtime_id=$2 WHERE id=$1", f.review, f.codex)
			row := f.route(t)
			state := readReviewRuntimeState(row)
			if !tc.clean {
				if !state.Selected || state.Clean || row.RuntimeID != parseUUID(f.claude) {
					t.Fatalf("unlinked author did not get independent review: runtime=%s context=%s", uuidToString(row.RuntimeID), row.Context)
				}
				return
			}
			if !state.Selected || !state.Clean || !row.ForceFreshSession || row.RuntimeID != parseUUID(f.claude) {
				t.Fatalf("route: runtime=%s state=%+v fresh=%v", uuidToString(row.RuntimeID), state, row.ForceFreshSession)
			}
			out := f.pass(t, http.StatusOK)
			if !strings.Contains(out, "same lab, clean session") || !strings.Contains(out, `"state":"success"`) {
				t.Fatalf("clean PASS: %s", out)
			}
		})
	}
}

func TestReviewAuthorWorkspaceFallback(t *testing.T) {
	for _, tc := range []struct {
		name, extra, lab, model string
		linked                  bool
	}{
		{name: "unlinked", lab: "openai"},
		{name: "overlapping same lab", extra: "same", lab: "openai"},
		{name: "overlapping labs", extra: "mixed"},
		{name: "different lab at author time", extra: "rewrite_mixed"},
		{name: "no run at author time", extra: "rewrite_missing_author"},
		{name: "no run at commit time", extra: "rewrite_missing_commit"},
		{name: "same lab at both ends", extra: "rewrite_same", lab: "openai"},
		{name: "different lab between the two ends", extra: "rewrite_intervening"},
		{name: "unknown runtime", extra: "unknown"},
		{name: "foreign issue", extra: "foreign"},
		{name: "no run", extra: "none"},
		{name: "linked evidence wins", extra: "mixed", lab: "openai", model: queueAuthorCodex, linked: true},
		{name: "linked unknown wins", extra: "linked_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewQueueFixture(t, 0, 0, 1)
			at := reviewCommitTime.Add(time.Minute)
			runAt := func(issue string, runtime any, at time.Time) {
				dbfx.Task(t, f.authorID, testutil.Cols{"status": "completed", "issue_id": issue,
					"runtime_id": runtime, "started_at": at.Add(-time.Second), "completed_at": at.Add(time.Second)})
			}
			if tc.linked {
				dbfx.Exec(t, "UPDATE agent_task_queue SET issue_id=$1 WHERE agent_id=$2 AND issue_id=$3", f.issueID, f.authorID, f.otherIssue)
			}
			switch tc.extra {
			case "same":
				runAt(f.otherIssue, f.codex, at)
			case "mixed":
				runAt(f.otherIssue, f.claude, at)
			case "rewrite_mixed", "rewrite_missing_author", "rewrite_missing_commit", "rewrite_same", "rewrite_intervening":
				authored := at.Add(-10 * time.Minute)
				f.gh.set(func(g *fakeReviewGitHub) {
					g.commits = []any{reviewAuthorCommit(f.authorName+" (Multica)", authored, at)}
				})
				switch tc.extra {
				case "rewrite_mixed":
					runAt(f.otherIssue, f.claude, authored)
				case "rewrite_missing_commit":
					dbfx.Exec(t, "UPDATE agent_task_queue SET started_at=NULL WHERE agent_id=$1", f.authorID)
					runAt(f.otherIssue, f.codex, authored)
				case "rewrite_same":
					runAt(f.otherIssue, f.codex, authored)
				case "rewrite_intervening":
					runAt(f.otherIssue, f.codex, authored)
					runAt(f.otherIssue, f.claude, authored.Add(5*time.Minute))
				}
			case "unknown":
				runAt(f.otherIssue, nil, at)
			case "foreign":
				foreign := dbfx.Workspace(t, "Foreign review workspace", "")
				issue := dbfx.Issue(t, "Foreign run", testutil.Cols{"workspace_id": foreign})
				dbfx.Exec(t, "UPDATE agent_task_queue SET issue_id=$1 WHERE agent_id=$2", issue, f.authorID)
			case "none":
				dbfx.Exec(t, "UPDATE agent_task_queue SET started_at=NULL WHERE agent_id=$1", f.authorID)
			case "linked_unknown":
				runAt(f.issueID, nil, at)
			}
			pr, err := testHandler.Queries.GetGitHubPullRequestInWorkspace(t.Context(), db.GetGitHubPullRequestInWorkspaceParams{
				ID: parseUUID(f.prID), WorkspaceID: parseUUID(testWorkspaceID)})
			if err != nil {
				t.Fatal(err)
			}
			live, err := testHandler.readAgentReviewPR(t.Context(), testHandler.PRRefresh.Client(), pr)
			if err != nil || !slices.Equal(live.AuthorLabs, []string{tc.lab}) || !slices.Equal(live.AuthorModels, []string{tc.model}) {
				t.Fatalf("author labs = %q, models = %q, err=%v, want %q/%q", live.AuthorLabs, live.AuthorModels, err, tc.lab, tc.model)
			}
		})
	}
}

// A cherry-pick keeps the author time and sets a new committer time. A run that
// only falls between them proves nothing about who wrote the commit.
func TestReviewRuntimeRunBetweenCommitTimesGivesNoLab(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 0, 0)
	authored := reviewCommitTime.Add(3 * time.Hour)
	f.gh.set(func(g *fakeReviewGitHub) {
		g.commits = append(g.commits, reviewAuthorCommit(f.authorName+" (Multica)", authored, authored.Add(2*time.Hour)))
	})
	run := dbfx.Task(t, f.authorID, testutil.Cols{"status": "completed", "issue_id": f.otherIssue, "runtime_id": f.codex,
		"started_at": authored.Add(30 * time.Minute), "completed_at": authored.Add(time.Hour)})
	putQueueReceipt(t, run, f.otherIssue, queueAuthorCodex)
	pr, err := testHandler.Queries.GetGitHubPullRequestInWorkspace(t.Context(), db.GetGitHubPullRequestInWorkspaceParams{
		ID: parseUUID(f.prID), WorkspaceID: parseUUID(testWorkspaceID)})
	if err != nil {
		t.Fatal(err)
	}
	live, err := testHandler.readAgentReviewPR(t.Context(), testHandler.PRRefresh.Client(), pr)
	if err != nil || !slices.Equal(live.AuthorLabs, []string{"openai", ""}) {
		t.Fatalf("author labs = %q, err=%v, want the second unknown", live.AuthorLabs, err)
	}
	dbfx.Exec(t, "UPDATE agent_task_queue SET runtime_id=$2 WHERE id=$1", f.review, f.codex)
	if state := readReviewRuntimeState(f.route(t)); state.Selected {
		t.Fatalf("unknown author got a route: %+v", state)
	}
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='running', started_at=now(), runtime_id=$2 WHERE id=$1", f.review, f.claude)
	f.taskID = f.review
	f.recordPass(t, reviewHeadH, reviewBaseB)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "failure", "lab unknown")
}

// pass records a clean-session PASS from the queued review as if it ran.
func (f reviewQueueFixture) pass(t *testing.T, want int) string {
	t.Helper()
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='running', started_at=now() WHERE id=$1", f.review)
	putQueueReceipt(t, f.review, f.issueID, queueReviewClaude)
	f.taskID = f.review
	body := fmt.Sprintf(`{"head_sha":%q,"base_sha":%q,"labels":[],"same_lab_clean_session_reason":"both labs wrote commits"}`, reviewHeadH, reviewBaseB)
	return testutil.Call(t, testHandler.RecordAgentReviewPass, f.passRequest(f.issueID, body, true)).Want(want).Body.String()
}

func TestReviewRuntimeHigherRiskMixedLabsGetNoSameLabPass(t *testing.T) {
	f := newReviewQueueFixture(t, 3, 1, 0)
	f.gh.set(func(g *fakeReviewGitHub) { g.files = []string{"server/migrations/1_change.up.sql"} })
	if state := readReviewRuntimeState(f.route(t)); state.Selected {
		t.Fatalf("higher-risk mixed-lab PR got a route: %+v", state)
	}
	f.pass(t, http.StatusBadRequest)
	// Even a run already routed as clean cannot turn the status green.
	dbfx.Exec(t, `UPDATE agent_task_queue SET context=COALESCE(context,'{}') || '{"review_runtime_selected":true,"review_runtime_clean":true}' WHERE id=$1`, f.review)
	if out := f.pass(t, http.StatusOK); !strings.Contains(out, `"state":"failure"`) {
		t.Fatalf("higher-risk same-lab PASS: %s", out)
	}
}

func TestReviewRuntimeWaitNoticesOncePerHead(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 0, 0)
	f.gh.set(func(g *fakeReviewGitHub) {
		g.commits = append(g.commits, reviewAuthorCommit("Some Human", reviewCommitTime, reviewCommitTime))
	})
	dbfx.Cleanup(t, "DELETE FROM inbox_item WHERE issue_id=$1", f.issueID)
	dbfx.Cleanup(t, "DELETE FROM comment WHERE issue_id=$1", f.issueID)
	dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", f.issueID)
	want := func(when string, each int) {
		t.Helper()
		var runs, comments, inbox int
		dbfx.QueryRow(t, `SELECT (SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND handoff_note LIKE '%no runtime is eligible%'),
			(SELECT count(*) FROM comment WHERE issue_id=$1 AND author_type='system' AND content LIKE '%no runtime is eligible%'),
			(SELECT count(*) FROM inbox_item WHERE issue_id=$1 AND recipient_id=$3 AND details ? 'review_runtime_wait')`,
			f.issueID, f.authorID, testUserID).Scan(&runs, &comments, &inbox)
		if runs != each || comments != each || inbox != each {
			t.Fatalf("%s: author runs=%d comments=%d owner inbox=%d, want %d each", when, runs, comments, inbox, each)
		}
	}
	age := func() {
		dbfx.Exec(t, `UPDATE agent_task_queue SET context=jsonb_set(context,'{review_runtime_wait,since}',to_jsonb(now()-interval '31 minutes')) WHERE id=$1`, f.review)
	}
	f.route(t)
	want("before 30 minutes", 0)
	age()
	f.route(t)
	f.route(t)
	want("after 30 minutes", 1)
	// A rerun on the same head has its own context and still adds no notice.
	dbfx.Exec(t, "UPDATE agent_task_queue SET context=context-'review_runtime_wait' WHERE id=$1", f.review)
	f.route(t)
	age()
	f.route(t)
	want("another run on the same head", 1)

	// The claim returns to the queue with a delay and keeps the wait record.
	if claimed, _, _, _ := claimAgentInstructionsForTest(t, f.claude); claimed == f.review {
		t.Fatal("review started without an eligible runtime")
	}
	row, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(f.review))
	if err != nil || row.Status != "queued" || !row.NotBefore.Time.After(time.Now()) || !strings.Contains(string(row.Context), "notified") {
		t.Fatalf("held claim: status=%s not_before=%v context=%s err=%v", row.Status, row.NotBefore.Time, row.Context, err)
	}

	// A new head starts its own wait.
	dbfx.Exec(t, "UPDATE github_pull_request SET head_sha=$2 WHERE id=$1", f.prID, reviewHeadH2)
	f.gh.set(func(g *fakeReviewGitHub) { g.head = reviewHeadH2 })
	f.route(t)
	want("new head before 30 minutes", 1)
}

func TestReviewRuntimeWaitRetriesAuthorHandBack(t *testing.T) {
	for _, tc := range []struct {
		name, lose, restore string
		runs                int
	}{
		{"author runtime returns", "UPDATE agent SET runtime_id=NULL WHERE id=$1 AND $2::uuid IS NOT NULL", "UPDATE agent SET runtime_id=$2 WHERE id=$1", 1},
		// Without an agent author the notice is complete and nothing is retried.
		{"no agent author", "UPDATE agent_task_queue SET workflow_step=NULL WHERE agent_id=$1 AND $2::uuid IS NOT NULL", "UPDATE agent_task_queue SET workflow_step='in_progress' WHERE agent_id=$1 AND $2::uuid IS NOT NULL", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewQueueFixture(t, 1, 0, 1)
			dbfx.Exec(t, "UPDATE agent_task_queue SET started_at=NULL WHERE agent_id=$1 AND issue_id=$2", f.authorID, f.otherIssue)
			for _, table := range []string{"inbox_item", "comment", "agent_task_queue"} {
				dbfx.Cleanup(t, "DELETE FROM "+table+" WHERE issue_id=$1", f.issueID)
			}
			want := func(when string, runs int) {
				t.Helper()
				var gotRuns, comments, inbox int
				dbfx.QueryRow(t, `SELECT (SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND handoff_note LIKE '%no runtime is eligible%'),
					(SELECT count(*) FROM comment WHERE issue_id=$1 AND author_type='system' AND content LIKE '%no runtime is eligible%'),
					(SELECT count(*) FROM inbox_item WHERE issue_id=$1 AND recipient_id=$3 AND details ? 'review_runtime_wait')`,
					f.issueID, f.authorID, testUserID).Scan(&gotRuns, &comments, &inbox)
				if gotRuns != runs || comments != 1 || inbox != 1 {
					t.Fatalf("%s: author runs=%d comments=%d owner inbox=%d, want %d, 1, 1", when, gotRuns, comments, inbox, runs)
				}
			}
			sweep := func() error { return testHandler.routeQueuedReview(t.Context(), parseUUID(f.review)) }
			dbfx.Exec(t, tc.lose, f.authorID, f.codex)
			f.route(t)
			var unknown bool
			dbfx.QueryRow(t, `SELECT context->'review_unknown_author_lab' = 'true'::jsonb FROM agent_task_queue WHERE id=$1`, f.review).Scan(&unknown)
			if !unknown {
				t.Fatal("queued review is missing its unknown author lab marker")
			}
			dbfx.Exec(t, `UPDATE agent_task_queue SET context=jsonb_set(context,'{review_runtime_wait,since}',to_jsonb(now()-interval '31 minutes')) WHERE id=$1`, f.review)
			for range 2 {
				if err := sweep(); (err != nil) != (tc.runs == 1) {
					t.Fatalf("sweep without a deliverable author: %v", err)
				}
			}
			want("before the author is back", 0)
			dbfx.Exec(t, tc.restore, f.authorID, f.codex)
			for range 2 {
				if err := sweep(); err != nil {
					t.Fatal(err)
				}
			}
			want("after the author is back", tc.runs)
		})
	}
}

func TestReviewRuntimeCapacityRoute(t *testing.T) {
	for _, tc := range []struct {
		name                                         string
		pause                                        protocol.ClaimPause
		seconds, sourceMax, sourceActive, peerActive int
		sameDaemon, alreadyMoved, move               bool
	}{
		{name: "low disk", pause: protocol.LowDisk, seconds: 180, sourceMax: 2, move: true},
		{name: "low memory", pause: protocol.LowMemory, seconds: 180, sourceMax: 2, move: true},
		{name: "short pause", pause: protocol.LowDisk, seconds: 179, sourceMax: 2},
		{name: "full", sourceMax: 2, sourceActive: 2, move: true},
		{name: "already moved by capacity observer", sourceMax: 2, alreadyMoved: true, move: true},
		{name: "both full", sourceMax: 2, sourceActive: 2, peerActive: 2},
		{name: "same daemon", sourceMax: 2, sourceActive: 2, sameDaemon: true},
		{name: "no slot report"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claudeCommits := 0
			if tc.sameDaemon {
				claudeCommits = 1
			}
			f := newReviewQueueFixture(t, 1, claudeCommits, 0)
			// The CI admission gate is covered separately.
			dbfx.Exec(t, "UPDATE agent_task_queue SET runtime_id=$2, trigger_evidence_kind='rerun' WHERE id=$1", f.review, f.codex)
			h := *testHandler
			h.Restarts = NewRestartStore(nil)
			sourceDaemon, peerDaemon := randomID(), randomID()
			dbfx.Exec(t, "UPDATE agent_runtime SET daemon_id=$2 WHERE id=$1", f.codex, randomID())
			peerConfig := testutil.Cols{"provider": "claude", "daemon_id": peerDaemon}
			model := queueReviewClaude
			if tc.sameDaemon {
				// Different owner-scoped reports must not make two runtimes
				// sharing a daemon ID count as distinct machines.
				peerOwner := dbfx.User(t, "Peer owner", randomID()+"@example.com")
				peerConfig = testutil.Cols{
					"provider": "codex", "daemon_id": sourceDaemon, "owner_id": peerOwner, "visibility": "public",
				}
				model = "gpt-6.3"
				dbfx.Exec(t, "UPDATE workspace SET settings=settings-'provider_limits' WHERE id=$1", testWorkspaceID)
			}
			peer := dbfx.Runtime(t, "review-peer", peerConfig)
			dbfx.Exec(t, "UPDATE agent_runtime SET daemon_id=$2 WHERE id=$1", f.claude, sourceDaemon)
			dbfx.InsertNoID(t, "agent_runtime_pool_member", testutil.Cols{
				"workspace_id": testWorkspaceID, "agent_id": f.reviewerID, "runtime_id": peer,
				"position": 3, "authorized_by": testUserID, "model": model,
			}, "agent_id=$1 AND runtime_id=$2", f.reviewerID, peer)
			boots := map[string]string{f.claude: randomID(), peer: randomID(), f.codex: randomID()}
			report := func(id string, limit, active int, pause protocol.ClaimPause, seconds int) {
				t.Helper()
				rt, err := h.Queries.GetAgentRuntime(t.Context(), parseUUID(id))
				if err != nil {
					t.Fatal(err)
				}
				boot := protocol.RestartInstance{
					ID: boots[id], Profile: "work", PID: 42, MaxTasks: limit, ActiveTasks: int64(active),
					ClaimPauseReported: true, Reason: pause, PausedSeconds: int64(seconds),
				}
				h.Restarts.heartbeat(t.Context(), newRestartBeat(restartKey(rt), &boot), id, nil)
			}
			report(peer, 2, tc.peerActive, "", 0)
			report(f.claude, tc.sourceMax, tc.sourceActive, tc.pause, tc.seconds)
			report(f.codex, 2, 0, "", 0)
			route := func(want string) {
				t.Helper()
				if err := h.routeQueuedReview(t.Context(), parseUUID(f.review)); err != nil {
					t.Fatal(err)
				}
				row, err := h.Queries.GetAgentTask(t.Context(), parseUUID(f.review))
				if err != nil {
					t.Fatal(err)
				}
				if row.RuntimeID != parseUUID(want) || !readReviewRuntimeState(row).Selected || readReviewRuntimeState(row).Clean != tc.sameDaemon {
					t.Fatalf("runtime = %s, state = %+v, want review on %s", uuidToString(row.RuntimeID), readReviewRuntimeState(row), want)
				}
			}
			if !tc.move {
				route(f.claude)
				return
			}
			if tc.alreadyMoved {
				dbfx.Exec(t, `UPDATE agent_task_queue SET runtime_id=$2, capacity_spill_from_runtime_id=$3,
					capacity_spilled_at=now(), context=COALESCE(context,'{}') || '{"capacity_spill_reason":""}'
					WHERE id=$1`, f.review, peer, f.claude)
			}
			route(peer)
			report(f.claude, 2, 0, "", 0)
			route(peer)
			req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+peer+"/tasks/claim", nil)
			var envelope struct {
				Task *AgentTaskResponse `json:"task"`
			}
			testutil.Call(t, h.ClaimTaskByRuntime, withURLParam(req, "runtimeId", peer)).Want(http.StatusOK).JSON(&envelope)
			if envelope.Task == nil || envelope.Task.ID != f.review || envelope.Task.RuntimeID != peer ||
				envelope.Task.CapacitySpillFromRuntimeID != f.claude {
				t.Fatalf("claim did not deliver the moved review with its source: %+v", envelope.Task)
			}
			report(peer, 2, 2, "", 0)
			start := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/tasks/"+f.review+"/start", nil)
			testutil.Call(t, h.StartTask, withURLParam(start, "taskId", f.review)).Want(http.StatusOK)
			route(peer)
			row, err := h.Queries.GetAgentTask(t.Context(), parseUUID(f.review))
			if err != nil || !row.StartedAt.Valid {
				t.Fatalf("review did not start on its backup: started=%v err=%v", row.StartedAt.Valid, err)
			}
		})
	}
}
