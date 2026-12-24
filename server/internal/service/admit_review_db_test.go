package service

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/dispatch"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// Regression tests for the RC-329 review findings. Each test has a failing
// case and a passing control.

func (f admitFixture) linkPR(t *testing.T, headSHA string) {
	t.Helper()
	var prID string
	if err := f.pool.QueryRow(context.Background(), `INSERT INTO github_pull_request (workspace_id, installation_id, repo_owner, repo_name, pr_number,
		title, state, html_url, pr_created_at, pr_updated_at, head_sha)
		VALUES ($1, 1, 'o', 'r', 1, 'pr', 'open', 'https://example.test/pr', now(), now(), $2) RETURNING id`, f.workspaceID, headSHA).Scan(&prID); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO issue_pull_request (issue_id, pull_request_id) VALUES ($1, $2)`, f.issueID, prID)
	t.Cleanup(func() {
		f.pool.Exec(context.Background(), `DELETE FROM issue_pull_request WHERE issue_id = $1`, f.issueID)
		f.pool.Exec(context.Background(), `DELETE FROM github_pull_request WHERE id = $1`, prID)
	})
}

// newAgent adds another agent on the fixture agent's runtime.
func (f admitFixture) newAgent(t *testing.T, label string) string {
	t.Helper()
	var id string
	if err := f.pool.QueryRow(context.Background(), `INSERT INTO agent (workspace_id, name, description, runtime_mode, runtime_config, runtime_id, visibility, max_concurrent_tasks, owner_id)
		SELECT workspace_id, name || $2, '', runtime_mode, runtime_config, runtime_id, visibility, 1, owner_id FROM agent WHERE id = $1 RETURNING id`,
		f.agentID, label).Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		f.pool.Exec(context.Background(), `DELETE FROM comment WHERE author_id = $1`, id)
		f.pool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE agent_id = $1`, id)
		f.pool.Exec(context.Background(), `DELETE FROM agent WHERE id = $1`, id)
	})
	return id
}

func (f admitFixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// P1-1: no dispatch key and a completed run on the linked head must not fail.
func TestRunAdmissionUngatedWithAnsweredLinkedHead(t *testing.T) {
	for _, policy := range []string{"", `{}`} { // failing case, gated control
		t.Run("policy="+policy, func(t *testing.T) {
			f := newAdmitFixture(t, policy)
			f.linkPR(t, "head-1")
			f.completedTask(t, f.issueID, "head-1")
			_, err := f.svc.EnqueueTaskForIssue(context.Background(), f.issue(t, f.issueID))
			wantReason(t, err, "")
		})
	}
}

// P1-2: a paused workspace refuses a scheduled run-only autopilot.
func TestRunAdmissionPausedRefusesScheduledAutopilot(t *testing.T) {
	f, owner := newPrincipalFixture(t)
	agent := f.privateAgentOwnedBy(t, owner, "paused-ap")
	ap, trigger := f.autopilotWithTrigger(t, agent, owner, owner)
	f.Cleanup(t, "DELETE FROM agent_task_queue WHERE agent_id=$1", agent)
	f.Exec(t, `UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'), '{dispatch}', '{"paused": true}') WHERE id = $1`, f.WorkspaceID)
	run := f.dispatch(t, ap, trigger)
	if run.Status != "skipped" || f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE agent_id=$1", agent) != 0 {
		t.Fatalf("paused dispatch: status %q", run.Status)
	}
	f.Exec(t, `UPDATE workspace SET settings = settings - 'dispatch' WHERE id = $1`, f.WorkspaceID)
	f.dispatch(t, ap, trigger)
	if n := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE agent_id=$1", agent); n != 1 {
		t.Fatalf("unpaused dispatch queued %d runs, want 1", n)
	}
}

// P1-3: "wake now" is exempt only when a person asked, not an agent.
func TestRunAdmissionWakeNowExemptsOnlyAPerson(t *testing.T) {
	f, s, issue, agent := conditionFixture(t)
	f.Exec(t, `UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'), '{dispatch}', '{"paused": true}') WHERE id = $1`, f.WorkspaceID)
	w := wakeCreate(t, f, s, issue, WakeupInput{AgentID: agent, Kind: "every", IntervalSeconds: 3600, Instruction: "Check"})
	member := parseTestUUID(t, f.UserID)
	if err := s.Trigger(context.Background(), issue, w.ID, member, parseTestUUID(t, agent)); err != nil {
		t.Fatal(err)
	}
	if n := wakeRuns(t, f, w.ID); n != 0 {
		t.Fatalf("agent's wake now in a paused workspace started %d runs", n)
	}
	if err := s.Trigger(context.Background(), issue, w.ID, member, pgtype.UUID{}); err != nil {
		t.Fatal(err)
	}
	if n := wakeRuns(t, f, w.ID); n != 1 {
		t.Fatalf("person's wake now started %d runs, want 1", n)
	}
}

// P1-4: a run cap reached by a wakeup moves the issue to Blocked.
func TestRunAdmissionRunCapBlocksOnWakeup(t *testing.T) {
	f, s, issue, agent := conditionFixture(t)
	f.Exec(t, `UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'), '{dispatch}', '{"run_cap_7d": 2}') WHERE id = $1`, f.WorkspaceID)
	f.Task(t, agent, testutil.Cols{"issue_id": util.UUIDToString(issue), "status": "completed", "completed_at": testutil.Raw("now()"),
		"runtime_id": testutil.Raw("(SELECT runtime_id FROM agent WHERE id='" + agent + "')")})
	w := wakeCreate(t, f, s, issue, WakeupInput{AgentID: agent, Kind: "every", IntervalSeconds: 3600, Instruction: "Check"})
	wakeTick(t, f, s, w.ID) // control: one slot left
	if n := wakeRuns(t, f, w.ID); n != 1 {
		t.Fatalf("wakeup under the cap started %d runs, want 1", n)
	}
	finishWakeupRuns(t, f, w.ID)
	f.Comment(t, util.UUIDToString(issue), "new input")
	wakeTick(t, f, s, w.ID)
	if n := wakeRuns(t, f, w.ID); n != 1 {
		t.Fatalf("wakeup at the cap started a run")
	}
	if n := f.Count(t, `SELECT count(*) FROM issue WHERE id=$1 AND status='blocked'`, issue); n != 1 {
		t.Fatal("issue not moved to blocked")
	}
	if n := f.Count(t, `SELECT count(*) FROM activity_log WHERE issue_id=$1 AND action='status_changed' AND details->>'reason'='run_cap'`, issue); n != 1 {
		t.Fatalf("run_cap status activities = %d, want 1", n)
	}
}

// P1-4: a run cap reached by an auto-retry moves the issue to Blocked, and a
// done issue stays done.
func TestRunAdmissionRunCapBlocksOnRetry(t *testing.T) {
	for _, tc := range []struct{ status, want string }{{"todo", "blocked"}, {"done", "done"}} {
		t.Run(tc.status, func(t *testing.T) {
			f := newAdmitFixture(t, `{"run_cap_7d": 2}`)
			f.exec(t, `UPDATE issue SET status = $2 WHERE id = $1`, f.issueID, tc.status)
			f.completedTask(t, f.issueID, "")
			var parentID string
			if err := f.pool.QueryRow(context.Background(), `INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, attempt, max_attempts, failure_reason, originator_user_id, accountable_user_id, originator_source)
				SELECT id, runtime_id, $2, 'failed', 1, 3, 'timeout', $3, $3, 'direct_human' FROM agent WHERE id = $1 RETURNING id`, f.agentID, f.issueID, f.userID).Scan(&parentID); err != nil {
				t.Fatal(err)
			}
			parent, err := f.svc.Queries.GetAgentTask(context.Background(), util.MustParseUUID(parentID))
			if err != nil {
				t.Fatal(err)
			}
			child, err := f.svc.MaybeRetryFailedTask(context.Background(), parent)
			if err != nil || child != nil {
				t.Fatalf("retry at the cap = %v, %v; want no child", child, err)
			}
			if got := f.issue(t, f.issueID).Status; got != tc.want {
				t.Fatalf("issue status = %q, want %q", got, tc.want)
			}
		})
	}
}

// P1-5: parallel enqueues for one remaining slot queue exactly one run.
func TestRunAdmissionRunCapSerializesParallelMentions(t *testing.T) {
	f := newAdmitFixture(t, `{"run_cap_7d": 2}`)
	f.completedTask(t, f.issueID, "")
	agents := make([]string, 12)
	for i := range agents {
		agents[i] = f.newAgent(t, fmt.Sprintf(" parallel %d", i))
	}
	issue := f.issue(t, f.issueID)
	var wg sync.WaitGroup
	errs := make([]error, len(agents))
	for i, a := range agents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = f.svc.EnqueueTaskForMention(context.Background(), issue, util.MustParseUUID(a), pgtype.UUID{}, OriginDerived)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if reason, _ := AdmissionReason(err); err != nil && reason != dispatch.ReasonRunCap {
			t.Fatalf("parallel mention failed for another reason: %v", err)
		}
	}
	if n := f.count(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND status = 'queued'`, f.issueID); n != 1 {
		t.Fatalf("queued runs = %d, want 1 (one slot left)", n)
	}
}

// P1-6: a comment posted while a run worked is new input for the next clock
// firing; with nothing new the firing is declined.
func TestRunAdmissionUnchangedComparesInputAcrossARun(t *testing.T) {
	f, s, issue, agent := conditionFixture(t)
	f.Exec(t, `UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'), '{dispatch}', '{"unchanged": true}') WHERE id = $1`, f.WorkspaceID)
	w := wakeCreate(t, f, s, issue, WakeupInput{AgentID: agent, Kind: "every", IntervalSeconds: 3600, Instruction: "Check"})
	wakeTick(t, f, s, w.ID)
	f.Comment(t, util.UUIDToString(issue), "posted during the run")
	finishWakeupRuns(t, f, w.ID)
	wakeTick(t, f, s, w.ID)
	if n := wakeRuns(t, f, w.ID); n != 2 {
		t.Fatalf("firing after a comment during the run: %d runs, want 2", n)
	}
	finishWakeupRuns(t, f, w.ID)
	wakeTick(t, f, s, w.ID) // control: nothing new
	if n := wakeRuns(t, f, w.ID); n != 2 {
		t.Fatalf("firing with nothing new started a run")
	}
}

// P1-7: head_answered declines only another agent's request on a head this
// agent already answered with a comment.
func TestRunAdmissionHeadAnsweredNeedsReviewRequestAndAnswer(t *testing.T) {
	f := newAdmitFixture(t, `{"head_answered": true}`)
	ctx := context.Background()
	f.linkPR(t, "head-1")
	f.completedTask(t, f.issueID, "head-1")
	requester := f.newAgent(t, " requester")
	var commentID string
	if err := f.pool.QueryRow(ctx, `INSERT INTO comment (issue_id, author_type, author_id, content, workspace_id)
		VALUES ($1, 'agent', $2, 'please review', $3) RETURNING id`, f.issueID, requester, f.workspaceID).Scan(&commentID); err != nil {
		t.Fatal(err)
	}
	mention := func() error {
		f.exec(t, `UPDATE agent_task_queue SET status = 'cancelled' WHERE issue_id = $1 AND status = 'queued'`, f.issueID)
		_, err := f.svc.EnqueueTaskForMention(ctx, f.issue(t, f.issueID), util.MustParseUUID(f.agentID), util.MustParseUUID(commentID), OriginNamed)
		return err
	}
	wantReason(t, mention(), "") // a completed run that posted nothing
	f.exec(t, `INSERT INTO comment (issue_id, author_type, author_id, content, workspace_id, source_task_id)
		SELECT $1, 'agent', $2, 'reviewed', $3, id FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2 AND status = 'completed'`, f.issueID, f.agentID, f.workspaceID)
	wantReason(t, mention(), dispatch.ReasonHeadAnswered)

	f.exec(t, `UPDATE agent_task_queue SET status = 'cancelled' WHERE issue_id = $1 AND status = 'queued'`, f.issueID)
	_, err := f.svc.EnqueueTaskForIssue(ctx, f.issue(t, f.issueID)) // assignment, not a review request
	wantReason(t, err, "")
}

// P1-8: closing an issue does not pull a todo issue that has a deferred run,
// and pulls nothing when the WIP cap is off.
func TestRunAdmissionPullNextTodoSkipsPendingAndWIPOff(t *testing.T) {
	for _, tc := range []struct {
		name, policy string
		deferred     bool
		want         int
	}{
		{"deferred run", `{"wip_cap": 1}`, true, 0},
		{"wip off", `{"wip_cap": 0}`, false, 0},
		{"wip unset", `{}`, false, 0},
		{"control", `{"wip_cap": 1}`, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdmitFixture(t, tc.policy)
			ctx := context.Background()
			closed := f.newIssue(t, "done")
			if tc.deferred {
				f.exec(t, `INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, fire_at)
					SELECT id, runtime_id, $2, 'deferred', now() + interval '1 hour' FROM agent WHERE id = $1`, f.agentID, f.issueID)
			}
			f.svc.PullNextTodo(ctx, util.MustParseUUID(closed))
			if n := f.count(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND status = 'queued'`, f.issueID); n != tc.want {
				t.Fatalf("queued runs = %d, want %d", n, tc.want)
			}
		})
	}
}
