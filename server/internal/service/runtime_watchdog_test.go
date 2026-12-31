package service

import (
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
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
	f.watchdog(1)
	f.watchdog(1)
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
	if n := f.fx.Count(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2 AND details ? 'runtime_stall'", f.fx.WorkspaceID, f.fx.UserID); n != 0 {
		t.Fatalf("private notices for non-member manager = %d, want 0", n)
	}
	if n := f.fx.Count(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2 AND issue_id IN ($3,$4) AND details ? 'runtime_stall'", f.fx.WorkspaceID, admin, review, queued); n != 2 {
		t.Fatalf("issue-bound notices for project member = %d, want 2", n)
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
	f.watchdog(2)
}
