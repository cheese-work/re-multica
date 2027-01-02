package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func (f *fallbackFixture) watchdog(want int) {
	f.t.Helper()
	if err := f.svc.noticeRuntimeStalls(f.t.Context(), f.now, util.MustParseUUID(f.fx.WorkspaceID)); err != nil {
		f.t.Fatal(err)
	}
	var n int
	if err := f.pool.QueryRow(f.t.Context(), "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND details ? 'runtime_stall'", f.fx.WorkspaceID).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	if n != want {
		f.t.Fatalf("got %d notices, want %d", n, want)
	}
}

func TestRuntimeWatchdogQueue(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- f.svc.noticeRuntimeStalls(t.Context(), f.now, util.MustParseUUID(f.fx.WorkspaceID)) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	f.watchdog(1)
}
func (f *fallbackFixture) queueNotice(phase, title string) {
	f.t.Helper()
	var gotTitle, body string
	err := f.pool.QueryRow(f.t.Context(), `SELECT title, body FROM inbox_item
		WHERE workspace_id=$1 AND recipient_id=$2 AND type='runtime_queue_notice'
		  AND details->>'runtime_stall'=$3 ORDER BY id DESC LIMIT 1`,
		f.fx.WorkspaceID, f.fx.UserID, "queue/"+phase).Scan(&gotTitle, &body)
	if err != nil || gotTitle != title || body == "" {
		f.t.Fatalf("queue notice: title=%q body=%q err=%v", gotTitle, body, err)
	}
}

func TestRuntimeWatchdogDelayedReviewQueueLifecycle(t *testing.T) {
	f := newFallbackFixture(t, true)
	old := f.now.Add(-12 * time.Minute)
	review := f.fx.Issue(t, "delayed review", testutil.Cols{"status": "agent_review", "status_changed_at": old})
	task := f.queue("queued", testutil.Cols{
		"issue_id": review, "created_at": old, "not_before": f.now.Add(time.Minute),
		"context": `{"review_ci_delayed":true,"review_ci_unavailable":false}`,
	})
	admin := f.fx.User(t, "watchdog-admin", "watchdog-"+review+"@example.com")
	f.fx.Member(t, f.fx.WorkspaceID, admin, "admin")
	f.watchdog(0)
	// A retry that is due, or has an old source failure, is still waiting for CI.
	f.exec(`UPDATE agent_task_queue SET not_before=$2,
		context=context || '{"claim_source_failures":3}'::jsonb WHERE id=$1`, task, f.now)
	f.watchdog(0)
	f.exec(`UPDATE agent_task_queue SET not_before=$2,
		context=context || '{"review_ci_unavailable":true}'::jsonb WHERE id=$1`, task, f.now.Add(time.Minute))
	f.watchdog(1)
	f.queueNotice("stalled", "Queue stalled for fallback-agent")
	f.now = f.now.Add(time.Minute)
	f.exec("UPDATE agent_task_queue SET not_before=$2 WHERE id=$1", task, f.now.Add(time.Minute))
	f.watchdog(1)
	f.exec("UPDATE agent_task_queue SET status='cancelled', completed_at=$2 WHERE id=$1", task, f.now)
	f.watchdog(2)
	f.queueNotice("recovered", "Queue stall cleared for fallback-agent")
	f.watchdog(2)
	f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	f.watchdog(3)
	f.watchdog(3)
}

func TestRuntimeWatchdogQueueFullCapacity(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.exec("UPDATE agent SET max_concurrent_tasks=1 WHERE id=$1", f.agentID)
	f.exec("UPDATE agent_runtime SET max_concurrent_tasks=1 WHERE id=$1", f.runtimes[0])
	active := f.queue("dispatched", nil)
	overdue := f.queue("queued", testutil.Cols{
		"created_at": f.now.Add(-12 * time.Minute),
		"not_before": f.now.Add(5 * time.Minute),
		"context":    `{"claim_source_failures":3}`,
	})
	f.watchdog(0)
	f.exec("UPDATE agent SET max_concurrent_tasks=2 WHERE id=$1", f.agentID)
	f.watchdog(0)
	f.exec("UPDATE agent_runtime SET max_concurrent_tasks=2 WHERE id=$1", f.runtimes[0])
	f.watchdog(1)
	f.exec("UPDATE agent SET max_concurrent_tasks=1 WHERE id=$1", f.agentID)
	f.watchdog(1)
	f.exec("UPDATE agent_runtime SET max_concurrent_tasks=1 WHERE id=$1", f.runtimes[0])
	f.watchdog(1)
	f.exec("UPDATE agent_task_queue SET status='running', started_at=$2 WHERE id=$1", active, f.now)
	f.watchdog(1)
	f.exec("UPDATE agent_task_queue SET status='cancelled', completed_at=$2 WHERE id=$1", overdue, f.now)
	f.watchdog(2)
}

func TestRuntimeWatchdogReview(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.fx.Issue(t, "review", testutil.Cols{"status": "agent_review", "assignee_type": "agent", "assignee_id": f.agentID, "status_changed_at": f.now.Add(-12 * time.Minute)})
	f.watchdog(1)
	f.watchdog(1)
}

// Redacted Multica agent tasks, 30 Dec 2026 UTC. Only terminal times and states.
func TestRuntimeWatchdogReplay(t *testing.T) {
	f := newFallbackFixture(t, true)
	at := func(m, s int) time.Time { return time.Date(2026, 12, 30, 11, m, s, 0, time.UTC) }
	f.now = at(51, 27)
	f.run(0, "")
	f.now = at(56, 30)
	f.watchdog(0)
	for range 5 {
		f.queue("cancelled", testutil.Cols{"completed_at": at(56, 49)})
	}
	f.queue("cancelled", testutil.Cols{"completed_at": at(56, 50)})
	f.now = at(57, 0)
	f.watchdog(1)
	t.Logf("first inbox observation %s, delay %s", f.now, f.now.Sub(at(56, 49)))
	for range 2 {
		f.queue("cancelled", testutil.Cols{"completed_at": at(58, 5)})
	}
	f.now = at(58, 30)
	f.watchdog(1)
}

func TestRuntimeWatchdogQuiet(t *testing.T) {
	f := newFallbackFixture(t, true)
	old := f.now.Add(-20 * time.Minute)
	parked := f.fx.Issue(t, "parked", testutil.Cols{"status": "backlog"})
	f.queue("queued", testutil.Cols{"created_at": old, "issue_id": parked})
	f.queue("queued", testutil.Cols{"created_at": old, "not_before": f.now.Add(time.Hour)})
	review := func() string {
		return f.fx.Issue(t, "review", testutil.Cols{"status": "agent_review", "assignee_type": "agent", "assignee_id": f.agentID, "status_changed_at": old})
	}
	f.queue("queued", testutil.Cols{"issue_id": review()})
	f.exec(`INSERT INTO issue_status (workspace_id,key,name,description,category,color,position) VALUES ($1,'agent_review','Review','','started','#888888',60)`, f.fx.WorkspaceID)
	armed := review()
	f.fx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", armed)
	wakeCreate(t, principalFixture{Fixture: f.fx}, &IssueWakeupService{Tasks: f.svc}, parseTestUUID(t, armed), WakeupInput{AgentID: f.agentID, Kind: "event", EventTypes: []string{"comment.created"}, Instruction: "Wait"})
	f.watchdog(0)
	f.limit("claude", "saver", f.now.Add(time.Hour))
	f.queue("queued", testutil.Cols{"created_at": old})
	f.watchdog(0)
	f.limit("claude", "stop", f.now.Add(time.Hour))
	f.queue("queued", testutil.Cols{"issue_id": review(), "created_at": old})
	f.watchdog(0)
}

func TestRuntimeWatchdogConcurrent(t *testing.T) {
	f := newFallbackFixture(t, true)
	cancel := func() { f.queue("cancelled", testutil.Cols{"completed_at": f.now}) }
	cancel()
	cancel()
	f.now = f.now.Add(time.Second)
	f.run(0, "")
	f.now = f.now.Add(time.Second)
	cancel()
	cancel()
	f.watchdog(0)
	cancel()
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- f.svc.noticeRuntimeStalls(t.Context(), f.now, util.MustParseUUID(f.fx.WorkspaceID)) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	f.watchdog(1)
	f.now = f.now.Add(time.Minute)
	f.run(0, "")
	f.now = f.now.Add(time.Minute)
	cancel()
	cancel()
	cancel()
	f.watchdog(2)
	f.now = f.now.Add(31 * time.Minute)
	cancel()
	cancel()
	cancel()
	f.watchdog(3)
}

func TestRuntimeWatchdogReviewReentry(t *testing.T) {
	f := newFallbackFixture(t, true)
	id := f.fx.Issue(t, "review", testutil.Cols{"status": "agent_review", "assignee_type": "agent", "assignee_id": f.agentID})
	f.watchdog(0)
	f.now = f.now.Add(11 * time.Minute)
	f.watchdog(1)
	f.exec("UPDATE issue SET title='edited' WHERE id=$1", id)
	f.watchdog(1)
	f.queue("failed", testutil.Cols{"issue_id": id, "completed_at": f.now})
	f.now = f.now.Add(11 * time.Minute)
	f.watchdog(1)
	f.exec("UPDATE issue SET status='in_progress' WHERE id=$1", id)
	f.watchdog(1)
	f.exec("UPDATE issue SET status='agent_review' WHERE id=$1", id)
	f.watchdog(2)
}

func TestRuntimeWatchdogPrivateIssue(t *testing.T) {
	f := newFallbackFixture(t, true)
	project := f.fx.Project(t, "Private", testutil.Cols{"visibility": "private"})
	admin := f.fx.User(t, "watchdog-admin", "watchdog-"+project+"@example.com")
	f.fx.Member(t, f.fx.WorkspaceID, admin, "admin")
	f.exec("INSERT INTO project_member (workspace_id, project_id, user_id) VALUES ($1,$2,$3)", f.fx.WorkspaceID, project, admin)
	old := f.now.Add(-12 * time.Minute)
	review := f.fx.Issue(t, "Review", testutil.Cols{"project_id": project, "status": "agent_review", "status_changed_at": old})
	queued := f.fx.Issue(t, "Queued", testutil.Cols{"project_id": project})
	f.queue("queued", testutil.Cols{"issue_id": queued, "created_at": old})
	if err := f.svc.noticeRuntimeStalls(t.Context(), f.now, util.MustParseUUID(f.fx.WorkspaceID)); err != nil {
		t.Fatal(err)
	}
	if n := f.fx.Count(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2 AND issue_id IS NOT NULL AND details ? 'runtime_stall'", f.fx.WorkspaceID, f.fx.UserID); n != 0 {
		t.Fatalf("private issue notices for non-member owner = %d, want 0", n)
	}
	f.queueNotice("stalled", "Queue stalled for fallback-agent")
	if n := f.fx.Count(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2 AND issue_id=$3 AND details ? 'runtime_stall'", f.fx.WorkspaceID, admin, review); n != 1 {
		t.Fatalf("issue-bound review notices for project member = %d, want 1", n)
	}
}

func TestRuntimeWatchdogQueueIncidentSurvivesTaskTurnover(t *testing.T) {
	f := newFallbackFixture(t, true)
	oldest := f.queue("queued", testutil.Cols{"created_at": f.now.Add(-14 * time.Minute)})
	f.queue("queued", testutil.Cols{"created_at": f.now.Add(-13 * time.Minute)})
	f.watchdog(1)
	f.exec("UPDATE agent_task_queue SET status='failed', completed_at=$2 WHERE id=$1", oldest, f.now)
	f.watchdog(1)
	f.run(0, "")
	f.watchdog(1)
	f.now = f.now.Add(11 * time.Minute)
	f.watchdog(1)
}

func TestRuntimeWatchdogQueueIncidentSurvivesReviewRetryDelay(t *testing.T) {
	f := newFallbackFixture(t, true)
	old := f.now.Add(-12 * time.Minute)
	review := f.fx.Issue(t, "review retry", testutil.Cols{"status": "agent_review", "status_changed_at": old})
	task := f.queue("queued", testutil.Cols{
		"issue_id": review, "created_at": old, "not_before": f.now.Add(time.Minute),
		"context": []byte(`{"review_unknown_author_lab":true}`),
	})
	f.watchdog(0)
	f.now = f.now.Add(time.Minute)
	f.watchdog(1)

	var body string
	if err := f.pool.QueryRow(t.Context(), `SELECT body FROM inbox_item
		WHERE workspace_id=$1 AND details->>'runtime_stall'='queue/stalled'`, f.fx.WorkspaceID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "Queued reviews with an unknown author lab: 1.") {
		t.Fatalf("stall notice body=%q", body)
	}

	for range 3 {
		// Review runtime retries can defer the run without marking a source failure.
		f.exec("UPDATE agent_task_queue SET not_before=$2 WHERE id=$1", task, f.now.Add(time.Minute))
		f.watchdog(1)
		f.now = f.now.Add(time.Minute)
		f.watchdog(1)
	}

	f.exec("UPDATE agent_task_queue SET status='completed', completed_at=$2 WHERE id=$1", task, f.now)
	f.watchdog(2)
	f.queueNotice("recovered", "Queue stall cleared for fallback-agent")
	f.watchdog(2)
}

func TestRuntimeWatchdogQueueIncidentReplayJanuary1(t *testing.T) {
	f := newFallbackFixture(t, true)
	ict := time.FixedZone("ICT", 7*60*60)
	at := func(h, m, s int) time.Time { return time.Date(2027, 1, 1, h, m, s, 0, ict) }
	f.now = at(14, 59, 0)
	oldest := f.queue("queued", testutil.Cols{"created_at": at(0, 7, 0)})
	older := f.queue("queued", testutil.Cols{"created_at": at(0, 8, 0)})
	f.watchdog(1)
	var body, agentID string
	if err := f.pool.QueryRow(t.Context(), `SELECT body, details->>'agent_id' FROM inbox_item
		WHERE workspace_id=$1 AND details->>'runtime_stall'='queue/stalled'`, f.fx.WorkspaceID).Scan(&body, &agentID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "Waiting runs: 2. Oldest queued since 2026-12-31T17:07:00Z.") || agentID != f.agentID {
		t.Fatalf("stall notice body=%q agent_id=%q", body, agentID)
	}

	for _, step := range []struct{ start, check, next time.Time }{
		{at(16, 10, 49), at(16, 10, 51), at(16, 21, 21)},
		{at(16, 37, 23), at(16, 37, 51), at(16, 47, 51)},
		{at(17, 8, 46), at(17, 8, 51), at(17, 16, 0)},
		{at(17, 16, 0), at(17, 16, 1), at(17, 27, 21)},
	} {
		f.now = step.check
		run := f.queue("running", testutil.Cols{"created_at": step.start, "started_at": step.start})
		if err := f.svc.noticeRuntimeStalls(t.Context(), f.now, util.MustParseUUID(f.fx.WorkspaceID)); err != nil {
			t.Fatal(err)
		}
		f.exec("UPDATE agent_task_queue SET status='completed', completed_at=$2 WHERE id=$1", run, step.next.Add(-time.Second))
		f.now = step.next
		if err := f.svc.noticeRuntimeStalls(t.Context(), f.now, util.MustParseUUID(f.fx.WorkspaceID)); err != nil {
			t.Fatal(err)
		}
	}
	f.watchdog(1)
	f.exec("UPDATE agent_task_queue SET status='completed', completed_at=$2 WHERE id=$1", oldest, f.now)
	f.watchdog(1)
	f.queue("queued", testutil.Cols{"created_at": f.now})
	f.exec("UPDATE agent_task_queue SET status='cancelled', completed_at=$2 WHERE id=$1", older, f.now)
	f.watchdog(2)
	f.watchdog(2)
}

func TestRuntimeWatchdogOldDaemon(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.exec(`UPDATE agent_runtime SET name='Example machine', runtime_mode='local', metadata='{"cli_version":"0.18.0-20261229-1553","host_id":"shared-host"}'
		WHERE id IN ($1,$2)`, f.runtimes[0], f.runtimes[1])
	f.queue("completed", testutil.Cols{"started_at": f.now.Add(-30 * time.Minute)})
	f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	other := f.fx.Agent(t, "second agent", f.runtimes[1], testutil.Cols{"max_concurrent_tasks": 3})
	f.fx.Task(t, other, testutil.Cols{"runtime_id": f.runtimes[1], "status": "queued", "created_at": f.now.Add(-11 * time.Minute)})
	f.watchdog(1)
	var body string
	if err := f.pool.QueryRow(t.Context(), `SELECT body FROM inbox_item
		WHERE workspace_id=$1 AND details->>'runtime_stall'='queue/stalled'`, f.fx.WorkspaceID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Example machine", "0.18.0-20261229-1553", "Update it to a version that reports queue pauses", "second agent", "Waiting runs: 2", "Last run taken at"} {
		if !strings.Contains(body, want) {
			t.Errorf("notice missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "capacity is available") || strings.Contains(body, "Low disk") {
		t.Fatalf("notice guesses the cause: %s", body)
	}
}

func TestRuntimeQueueWaitKnownReasonsOnSharedMachine(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.exec(`UPDATE agent_runtime SET status='online', runtime_mode='local', metadata='{"cli_version":"0.18.1","host_id":"shared-host"}'
		WHERE id IN ($1,$2)`, f.runtimes[0], f.runtimes[1])
	f.exec("UPDATE agent_runtime SET paused_at=$2 WHERE id=$1", f.runtimes[1], f.now)
	f.exec("UPDATE agent SET max_concurrent_tasks=1 WHERE id=$1", f.agentID)
	f.queue("running", testutil.Cols{"started_at": f.now.Add(-15 * time.Minute)})
	f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	other := f.fx.Agent(t, "second agent", f.runtimes[1])
	f.fx.Task(t, other, testutil.Cols{"runtime_id": f.runtimes[1], "status": "queued", "created_at": f.now.Add(-11 * time.Minute)})
	ids := []pgtype.UUID{util.MustParseUUID(f.runtimes[0]), util.MustParseUUID(f.runtimes[1])}
	runtimes, err := f.svc.Queries.GetAgentRuntimes(t.Context(), ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		active int64
		reason string
	}{{1, "busy"}, {0, "agent_busy"}} {
		waits, err := RuntimeQueueWaits(t.Context(), f.svc.Queries, runtimes, func(db.AgentRuntime) RuntimeQueueReport {
			return RuntimeQueueReport{Reported: true, Active: test.active, Max: 1}
		})
		if err != nil {
			t.Fatal(err)
		}
		for i, reason := range []string{test.reason, "paused"} {
			if wait := waits[ids[i]]; wait == nil || wait.Reason != reason || wait.Waiting != 2 || wait.OverFive != 0 || wait.LastClaim == nil {
				t.Fatalf("runtime %d: wait = %+v, want %s, two queued, no unexplained waits and a last claim", i, wait, reason)
			}
		}
	}
}

func TestRuntimeWatchdogQueueSubjectWithoutRuntimeAccess(t *testing.T) {
	f := newFallbackFixture(t, true)
	runtimeOwner := f.fx.User(t, "runtime-owner", "runtime-owner-"+f.fx.WorkspaceID+"@example.com")
	f.fx.Member(t, f.fx.WorkspaceID, runtimeOwner, "member")
	f.exec("UPDATE agent_runtime SET owner_id=$2 WHERE id=$1", f.runtimes[0], runtimeOwner)
	first := f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	secondAgent := f.fx.Agent(t, "second agent", f.runtimes[0], nil)
	second := f.fx.Task(t, secondAgent, testutil.Cols{"runtime_id": f.runtimes[0], "status": "queued", "created_at": f.now.Add(-11 * time.Minute)})
	f.watchdog(1)
	f.queueNotice("stalled", "Queue stalled for fallback-agent, second agent")
	f.exec("UPDATE agent_task_queue SET status='cancelled', completed_at=$3 WHERE id IN ($1,$2)", first, second, f.now)
	f.watchdog(2)
	f.queueNotice("recovered", "Queue stall cleared for fallback-agent, second agent")
	if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2
		AND details->>'affected_agents'='fallback-agent, second agent' AND NOT (details ? 'machine_queue_wait')`,
		f.fx.WorkspaceID, f.fx.UserID); n != 2 {
		t.Fatalf("got %d queue notices with the agent subject and no private runtime facts, want 2", n)
	}
}

func TestRuntimeWatchdogReportedPause(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	since := f.now.Add(-9 * time.Minute)
	f.svc.ReadRuntimeQueueReport = func(context.Context, db.AgentRuntime) RuntimeQueueReport {
		return RuntimeQueueReport{Reported: true, Reason: protocol.LowDisk, Since: &since}
	}
	f.watchdog(1)
	var body, wait string
	if err := f.pool.QueryRow(t.Context(), `SELECT body, details->>'machine_queue_wait' FROM inbox_item
		WHERE workspace_id=$1 AND details->>'runtime_stall'='queue/stalled'`, f.fx.WorkspaceID).Scan(&body, &wait); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "capacity is available") || !strings.Contains(body, "Resumes when disk space recovers") ||
		!strings.Contains(wait, `"reason":"low_disk"`) || !strings.Contains(wait, `"since":`) {
		t.Fatalf("body=%q wait=%s", body, wait)
	}
}
