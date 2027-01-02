package service

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/events"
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
	f.queueIncident(true)
}
func (f *fallbackFixture) queueIncident(open bool) {
	f.t.Helper()
	f.watchdog(0)
	got, err := f.svc.Queries.AgentQueueStalled(f.t.Context(), db.AgentQueueStalledParams{
		WorkspaceID: util.MustParseUUID(f.fx.WorkspaceID), AgentID: util.MustParseUUID(f.agentID),
	})
	if err != nil || got != open {
		f.t.Fatalf("queue incident open = %v, want %v (err: %v)", got, open, err)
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
	f.queueIncident(false)
	// A retry that is due, or has an old source failure, is still waiting for CI.
	f.exec(`UPDATE agent_task_queue SET not_before=$2,
		context=context || '{"claim_source_failures":3}'::jsonb WHERE id=$1`, task, f.now)
	f.queueIncident(false)
	f.exec(`UPDATE agent_task_queue SET not_before=$2,
		context=context || '{"review_ci_unavailable":true}'::jsonb WHERE id=$1`, task, f.now.Add(time.Minute))
	f.queueIncident(true)

	f.now = f.now.Add(time.Minute)
	f.exec("UPDATE agent_task_queue SET not_before=$2 WHERE id=$1", task, f.now.Add(time.Minute))
	f.queueIncident(true)
	f.exec("UPDATE agent_task_queue SET status='cancelled', completed_at=$2 WHERE id=$1", task, f.now)
	f.queueIncident(false)

	f.queueIncident(false)
	f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	f.queueIncident(true)
	f.queueIncident(true)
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
	f.queueIncident(false)
	f.exec("UPDATE agent SET max_concurrent_tasks=2 WHERE id=$1", f.agentID)
	f.queueIncident(false)
	f.exec("UPDATE agent_runtime SET max_concurrent_tasks=2 WHERE id=$1", f.runtimes[0])
	f.queueIncident(true)
	f.exec("UPDATE agent SET max_concurrent_tasks=1 WHERE id=$1", f.agentID)
	f.queueIncident(true)
	f.exec("UPDATE agent_runtime SET max_concurrent_tasks=1 WHERE id=$1", f.runtimes[0])
	f.queueIncident(true)
	f.exec("UPDATE agent_task_queue SET status='running', started_at=$2 WHERE id=$1", active, f.now)
	f.queueIncident(true)
	f.exec("UPDATE agent_task_queue SET status='cancelled', completed_at=$2 WHERE id=$1", overdue, f.now)
	f.queueIncident(false)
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
	if n := f.fx.Count(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND type='runtime_queue_notice'", f.fx.WorkspaceID); n != 0 {
		t.Fatalf("automatic queue notices = %d, want 0", n)
	}
	if n := f.fx.Count(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2 AND issue_id=$3 AND details ? 'runtime_stall'", f.fx.WorkspaceID, admin, review); n != 1 {
		t.Fatalf("issue-bound review notices for project member = %d, want 1", n)
	}
}

func TestRuntimeWatchdogQueueIncidentSurvivesTaskTurnover(t *testing.T) {
	f := newFallbackFixture(t, true)
	oldest := f.queue("queued", testutil.Cols{"created_at": f.now.Add(-14 * time.Minute)})
	f.queue("queued", testutil.Cols{"created_at": f.now.Add(-13 * time.Minute)})
	f.queueIncident(true)
	f.exec("UPDATE agent_task_queue SET status='failed', completed_at=$2 WHERE id=$1", oldest, f.now)
	f.queueIncident(true)
	f.run(0, "")
	f.queueIncident(true)
	f.now = f.now.Add(11 * time.Minute)
	f.queueIncident(true)
}

func TestRuntimeWatchdogQueueIncidentSurvivesReviewRetryDelay(t *testing.T) {
	f := newFallbackFixture(t, true)
	old := f.now.Add(-12 * time.Minute)
	review := f.fx.Issue(t, "review retry", testutil.Cols{"status": "agent_review", "status_changed_at": old})
	task := f.queue("queued", testutil.Cols{
		"issue_id": review, "created_at": old, "not_before": f.now.Add(time.Minute),
	})
	f.queueIncident(false)
	f.now = f.now.Add(time.Minute)
	f.queueIncident(true)

	// A normal CI wait also keeps an existing overdue incident open.
	f.exec(`UPDATE agent_task_queue SET context=context || '{"review_ci_delayed":true,"review_ci_unavailable":false}'::jsonb WHERE id=$1`, task)
	f.queueIncident(true)
	f.exec(`UPDATE agent_task_queue SET context=context - 'review_ci_delayed' - 'review_ci_unavailable' WHERE id=$1`, task)

	for range 3 {
		// Review runtime retries can defer the run without marking a source failure.
		f.exec("UPDATE agent_task_queue SET not_before=$2 WHERE id=$1", task, f.now.Add(time.Minute))
		f.queueIncident(true)
		f.now = f.now.Add(time.Minute)
		f.queueIncident(true)
	}

	f.exec("UPDATE agent_task_queue SET status='completed', completed_at=$2 WHERE id=$1", task, f.now)
	f.queueIncident(false)

	f.queueIncident(false)
}

func TestRuntimeWatchdogActionIncludesUnknownAuthorReviewCount(t *testing.T) {
	f := newFallbackFixture(t, false)
	old := f.now.Add(-12 * time.Minute)
	review := f.fx.Issue(t, "review needs a runtime", testutil.Cols{"status": "agent_review", "status_changed_at": old})
	f.queue("queued", testutil.Cols{
		"issue_id": review, "created_at": old,
		"context": []byte(`{"review_unknown_author_lab":true}`),
	})
	f.setOnline(0, false)
	f.watchdog(1)
	var body string
	if err := f.pool.QueryRow(t.Context(), `SELECT body FROM inbox_item
		WHERE workspace_id=$1 AND details->>'runtime_stall'='queue/stalled'`, f.fx.WorkspaceID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "Queued reviews with an unknown author lab: 1.") {
		t.Fatalf("stall notice body=%q", body)
	}
}

func TestRuntimeWatchdogOfflineRuntimeAction(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		offline, backup, busy         bool
		backupOffline, differentOwner bool
		want                          int
	}{
		{name: "offline only", offline: true, want: 1},
		{name: "both offline", offline: true, backup: true, backupOffline: true, want: 1},
		{name: "backup inaccessible to agent owner", offline: true, backup: true, differentOwner: true, want: 1},
		{name: "online busy", busy: true},
		{name: "offline with usable backup", offline: true, backup: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFallbackFixture(t, true)
			if !tc.backup {
				f.exec("UPDATE agent_runtime_pool_member SET position=NULL WHERE agent_id=$1 AND runtime_id<>$2",
					f.agentID, f.runtimes[0])
			}
			if tc.backupOffline {
				f.setOnline(1, false)
				f.setOnline(2, false)
			}
			if tc.differentOwner {
				owner := f.fx.User(t, "other-owner", "other-"+f.agentID+"@example.com")
				f.exec("UPDATE agent SET owner_id=$2 WHERE id=$1", f.agentID, owner)
			}
			f.setOnline(0, !tc.offline)
			task := f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
			if tc.busy {
				f.queue("running", testutil.Cols{"started_at": f.now})
			}
			f.watchdog(tc.want)
			f.watchdog(tc.want)
			if tc.want == 0 {
				return
			}
			if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND NOT read
				AND body LIKE 'Reconnect%' AND details->>'runtime_id'=$2`, f.fx.WorkspaceID, f.runtimes[0]); n != 1 {
				t.Fatalf("reconnect notices = %d, want 1", n)
			}
			var original string
			if err := f.pool.QueryRow(t.Context(), "SELECT id FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2", f.fx.WorkspaceID, f.fx.UserID).Scan(&original); err != nil {
				t.Fatal(err)
			}
			f.setOnline(0, true)
			f.watchdog(1)
			if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND read
				AND body NOT LIKE 'Reconnect%'`, f.fx.WorkspaceID); n != 1 {
				t.Fatalf("settled reconnect notices = %d, want 1", n)
			}
			f.exec("UPDATE inbox_item SET archived=true WHERE id=$1", original)
			f.setOnline(0, false)
			f.watchdog(1)
			if n := f.fx.Count(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND id=$2 AND NOT archived AND NOT read AND body LIKE 'Reconnect%'", f.fx.WorkspaceID, original); n != 1 {
				t.Fatal("repeated outage did not restore the original unread action notice")
			}
			f.exec("UPDATE agent_task_queue SET status='completed', completed_at=$2 WHERE id=$1", task, f.now)
			f.watchdog(1)
		})
	}
}

func TestRuntimeWatchdogActionUsesFallbackEligibility(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		paused  bool
		body    string
	}{
		{name: "fallback disabled with offline primary", body: "Reconnect%"},
		{name: "fallback disabled with paused primary", paused: true, body: "Resume%"},
		{name: "fallback enabled with usable backup", enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFallbackFixture(t, tc.enabled)
			if tc.paused {
				f.exec("UPDATE agent_runtime SET paused_at=$2 WHERE id=$1", f.runtimes[0], f.now)
			} else {
				f.setOnline(0, false)
			}
			f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
			if tc.body == "" {
				f.watchdog(0)
				return
			}
			f.watchdog(1)
			if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND NOT read
				AND type='runtime_queue_notice' AND body LIKE $2 AND details->>'runtime_id'=$3`,
				f.fx.WorkspaceID, tc.body, f.runtimes[0]); n != 1 {
				t.Fatalf("notices matching %q = %d, want 1", tc.body, n)
			}
		})
	}
}

func TestRuntimeWatchdogActionWaitsForOwner(t *testing.T) {
	f := newFallbackFixture(t, false)
	f.setOnline(0, false)
	f.exec("UPDATE agent_runtime SET owner_id=NULL WHERE id=$1", f.runtimes[0])
	f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	f.queueIncident(true)
	f.exec("UPDATE agent_runtime SET owner_id=$2 WHERE id=$1", f.runtimes[0], f.fx.UserID)
	f.watchdog(1)
}

func TestRuntimeWatchdogQueueInboxRequiresAction(t *testing.T) {
	for _, action := range []bool{false, true} {
		name := "automatic"
		if action {
			name = "resume paused runtime"
		}
		t.Run(name, func(t *testing.T) {
			f := newFallbackFixture(t, true)
			ict := time.FixedZone("ICT", 7*60*60)
			at := func(h, m, s int) time.Time { return time.Date(2027, 1, 1, h, m, s, 0, ict) }
			f.now = at(14, 59, 0)
			task := f.queue("queued", testutil.Cols{"created_at": at(0, 7, 0)})
			want := 0
			var incidentID string
			if action {
				f.exec("UPDATE agent_runtime_pool_member SET position=NULL WHERE agent_id=$1 AND runtime_id<>$2", f.agentID, f.runtimes[0])
				f.setOnline(0, true)
				f.queueIncident(true)
				if err := f.pool.QueryRow(t.Context(), `SELECT incident_id::text FROM agent_queue_stall
					WHERE workspace_id=$1 AND agent_id=$2`, f.fx.WorkspaceID, f.agentID).Scan(&incidentID); err != nil {
					t.Fatal(err)
				}
				f.exec("UPDATE agent_runtime SET paused_at=$2 WHERE id=$1", f.runtimes[0], f.now)
				want = 1
			}
			// Known checkpoints from the incident, with synthetic ticks filling the gaps.
			for _, tick := range []time.Time{
				at(14, 59, 0), at(15, 10, 0), at(15, 25, 0), at(15, 40, 0), at(15, 55, 0),
				at(16, 10, 51), at(16, 21, 21), at(16, 37, 51), at(16, 47, 51), at(17, 8, 51),
				at(17, 16, 1), at(17, 27, 21), at(17, 39, 0), at(17, 55, 0), at(18, 10, 0),
				at(18, 25, 0), at(18, 40, 0), at(18, 45, 0), at(19, 12, 0), at(19, 18, 0),
			} {
				f.now = tick
				f.watchdog(want)
			}
			var id string
			if action {
				var body string
				if err := f.pool.QueryRow(t.Context(), `SELECT notice.id, notice.body FROM inbox_item notice
					JOIN agent_queue_stall stall ON stall.workspace_id=notice.workspace_id AND stall.agent_id=$2
					WHERE notice.workspace_id=$1 AND notice.type='runtime_queue_notice' AND NOT notice.read
					AND stall.incident_id::text=$4 AND notice.details->>'incident_id'=stall.incident_id::text
					AND notice.details->>'runtime_stall'='queue/stalled'
					AND notice.details->>'runtime_id'=$3`, f.fx.WorkspaceID, f.agentID, f.runtimes[0], incidentID).Scan(&id, &body); err != nil || !strings.Contains(body, `Resume "machine-0"`) {
					t.Fatalf("open paused incident: notice=%q body=%q err=%v", id, body, err)
				}
				f.exec("UPDATE agent_runtime SET paused_at=NULL WHERE id=$1", f.runtimes[0])
				f.watchdog(1)
				if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND id=$2
					AND read AND details->>'runtime_stall'='queue/action_done'`, f.fx.WorkspaceID, id); n != 1 {
					t.Fatal("resuming the runtime did not settle its notice while work still waited")
				}
			}
			f.exec("UPDATE agent_task_queue SET status='completed', completed_at=$2 WHERE id=$1", task, f.now)
			f.watchdog(want)
			f.watchdog(want)
			if action && f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1
				AND id=$2 AND read AND details->>'runtime_stall'='queue/recovered'`, f.fx.WorkspaceID, id) != 1 {
				t.Fatal("recovery did not mark the original action notice read")
			}
		})
	}
}

func TestRuntimeWatchdogLegacyIncidentNeedsAction(t *testing.T) {
	for _, legacyNotice := range []bool{false, true} {
		name := "without legacy notice"
		if legacyNotice {
			name = "with legacy notice"
		}
		t.Run(name, func(t *testing.T) {
			f := newFallbackFixture(t, true)
			f.exec("INSERT INTO agent_queue_stall (workspace_id, agent_id) VALUES ($1,$2)", f.fx.WorkspaceID, f.agentID)
			f.exec("UPDATE agent_runtime_pool_member SET position=NULL WHERE agent_id=$1 AND runtime_id<>$2",
				f.agentID, f.runtimes[0])
			f.exec("UPDATE agent_runtime SET paused_at=$2 WHERE id=$1", f.runtimes[0], f.now)
			var original string
			if legacyNotice {
				original = f.fx.Insert(t, "inbox_item", testutil.Cols{
					"workspace_id": f.fx.WorkspaceID, "recipient_id": f.fx.UserID, "recipient_type": "member",
					"type": "runtime_queue_notice", "title": "old notice",
					"details": `{"runtime_stall":"queue/stalled","agent_id":"` + f.agentID + `"}`,
				})
			}
			task := f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
			f.watchdog(1)
			f.watchdog(1)
			var itemID string
			err := f.pool.QueryRow(t.Context(), `SELECT id FROM inbox_item WHERE workspace_id=$1
				AND body LIKE 'Resume%' AND details->>'runtime_id'=$2 AND details ? 'incident_id'`,
				f.fx.WorkspaceID, f.runtimes[0]).Scan(&itemID)
			if err != nil || (legacyNotice && itemID != original) {
				t.Fatalf("action ID = %q, original %q, err = %v", itemID, original, err)
			}
			f.exec("UPDATE agent_task_queue SET status='completed', completed_at=$2 WHERE id=$1", task, f.now)
			f.watchdog(1)
		})
	}
}

func TestRuntimeWatchdogRecoversExistingQueueNotice(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.exec("INSERT INTO agent_queue_stall (workspace_id, agent_id) VALUES ($1,$2)", f.fx.WorkspaceID, f.agentID)
	insert := func(phase string, at time.Time) string {
		return f.fx.Insert(t, "inbox_item", testutil.Cols{
			"workspace_id": f.fx.WorkspaceID, "recipient_id": f.fx.UserID, "recipient_type": "member",
			"type": "runtime_queue_notice", "title": phase, "created_at": at,
			"details": `{"runtime_stall":"queue/` + phase + `","agent_id":"` + f.agentID + `"}`,
		})
	}
	historical := insert("stalled", f.now.Add(-time.Hour))
	insert("recovered", f.now.Add(-40*time.Minute))
	current := insert("stalled", f.now.Add(-20*time.Minute))

	f.watchdog(3)
	f.watchdog(3)
	if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND id=$2
		AND read AND details->>'runtime_stall'='queue/recovered'`, f.fx.WorkspaceID, current); n != 1 {
		t.Fatal("legacy open incident did not update its current Inbox row")
	}
	if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND id=$2
		AND NOT read AND details->>'runtime_stall'='queue/stalled'`, f.fx.WorkspaceID, historical); n != 1 {
		t.Fatal("legacy recovery changed a historical incident")
	}
}

func TestRuntimeWatchdogQueueIncidentReplayJanuary1(t *testing.T) {
	f := newFallbackFixture(t, true)
	ict := time.FixedZone("ICT", 7*60*60)
	at := func(h, m, s int) time.Time { return time.Date(2027, 1, 1, h, m, s, 0, ict) }
	f.now = at(14, 59, 0)
	oldest := f.queue("queued", testutil.Cols{"created_at": at(0, 7, 0)})
	older := f.queue("queued", testutil.Cols{"created_at": at(0, 8, 0)})
	f.queueIncident(true)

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
	f.queueIncident(true)
	f.exec("UPDATE agent_task_queue SET status='completed', completed_at=$2 WHERE id=$1", oldest, f.now)
	f.queueIncident(true)
	f.queue("queued", testutil.Cols{"created_at": f.now})
	f.exec("UPDATE agent_task_queue SET status='cancelled', completed_at=$2 WHERE id=$1", older, f.now)
	f.queueIncident(false)
	f.queueIncident(false)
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

// The scheduler does not count a run on a lost machine against the agent's
// limit, so the queue must not blame that limit either.
func TestRuntimeQueueWaitSkipsRunsOnLostRuntimes(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.exec("UPDATE agent SET max_concurrent_tasks=1, runtime_id=$2 WHERE id=$1", f.agentID, f.runtimes[1])
	f.queue("running", testutil.Cols{"runtime_id": f.runtimes[0], "started_at": f.now.Add(-15 * time.Minute)})
	f.queue("queued", testutil.Cols{"runtime_id": f.runtimes[1], "created_at": f.now.Add(-12 * time.Minute)})
	id := util.MustParseUUID(f.runtimes[1])
	for _, test := range []struct{ oldRuntime, reason string }{{"online", "agent_busy"}, {"offline", ""}} {
		f.exec("UPDATE agent_runtime SET status=$2 WHERE id=$1", f.runtimes[0], test.oldRuntime)
		facts, err := f.svc.Queries.ListRuntimeQueueFacts(t.Context(), []pgtype.UUID{id})
		if err != nil || len(facts) != 1 {
			t.Fatalf("queue facts = %+v, %v", facts, err)
		}
		if facts[0].KnownReason != test.reason || facts[0].Total != 1 {
			t.Errorf("old runtime %s: reason = %q of %d queued, want %q of 1", test.oldRuntime, facts[0].KnownReason, facts[0].Total, test.reason)
		}
	}
}

func TestRuntimeWatchdogGroupsDeliveryUntilLastAgentClears(t *testing.T) {
	f := newFallbackFixture(t, false)
	f.exec(`UPDATE agent_runtime SET runtime_mode='local', metadata='{"host_id":"shared-machine"}'
		WHERE id IN ($1,$2)`, f.runtimes[0], f.runtimes[1])
	f.setOnline(0, false)
	f.setOnline(1, false)
	first := f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	f.watchdog(1)
	var notice string
	if err := f.pool.QueryRow(t.Context(), `SELECT id FROM inbox_item WHERE workspace_id=$1
		AND details->>'runtime_stall'='queue/stalled' AND NOT read`, f.fx.WorkspaceID).Scan(&notice); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE inbox_item SET read=true WHERE id=$1", notice)

	secondAgent := f.fx.Agent(t, "second agent", f.runtimes[1])
	second := f.fx.Task(t, secondAgent, testutil.Cols{
		"runtime_id": f.runtimes[1], "status": "queued", "created_at": f.now.Add(-11 * time.Minute),
	})
	f.watchdog(1)
	if unread := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND NOT read`, f.fx.WorkspaceID); unread != 0 {
		t.Fatalf("joining an existing notice marked %d notices unread", unread)
	}
	if incidents := f.fx.Count(t, `SELECT count(*) FROM agent_queue_stall WHERE workspace_id=$1`, f.fx.WorkspaceID); incidents != 2 {
		t.Fatalf("agent incidents = %d, want 2", incidents)
	}

	f.exec("UPDATE agent_task_queue SET status='completed', completed_at=$2 WHERE id=$1", first, f.now)
	f.watchdog(1)
	if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND id=$2
		AND title='Machine queue is stalled' AND details->>'runtime_stall'='queue/stalled'`, f.fx.WorkspaceID, notice); n != 1 {
		t.Fatal("recovering the first agent must leave the machine notice stalled")
	}
	if n := f.fx.Count(t, `SELECT count(*) FROM agent_queue_stall WHERE workspace_id=$1 AND agent_id=$2`, f.fx.WorkspaceID, secondAgent); n != 1 {
		t.Fatal("recovering the first agent must leave the second incident open")
	}

	f.exec("UPDATE agent_task_queue SET status='completed', completed_at=$2 WHERE id=$1", second, f.now)
	f.watchdog(1)
	f.watchdog(1)
	if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND id=$2 AND read
		AND title='Machine queue stall cleared' AND details->>'runtime_stall'='queue/recovered'`, f.fx.WorkspaceID, notice); n != 1 {
		t.Fatal("recovering the last agent must clear the original machine notice")
	}

	f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	f.watchdog(2)
	if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND id<>$2 AND NOT read
		AND details->>'runtime_stall'='queue/stalled'`, f.fx.WorkspaceID, notice); n != 1 {
		t.Fatal("a new machine incident must create a new unread notice")
	}
}

func TestRuntimeWatchdogNewAgentReopensActionDoneMachineNotice(t *testing.T) {
	f := newFallbackFixture(t, false)
	f.setOnline(0, true)
	f.setOnline(1, true)
	f.exec(`UPDATE agent_runtime SET runtime_mode='local', metadata='{"host_id":"shared-machine"}'
		WHERE id IN ($1,$2)`, f.runtimes[0], f.runtimes[1])
	f.exec("UPDATE agent_runtime SET paused_at=$2 WHERE id=$1", f.runtimes[0], f.now)
	f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	f.watchdog(1)
	f.exec("UPDATE agent_runtime SET paused_at=NULL WHERE id=$1", f.runtimes[0])
	f.watchdog(1)

	var notice string
	if err := f.pool.QueryRow(t.Context(), `UPDATE inbox_item SET archived=true WHERE workspace_id=$1
		AND details->>'runtime_stall'='queue/action_done' AND read RETURNING id`, f.fx.WorkspaceID).Scan(&notice); err != nil {
		t.Fatalf("archive settled notice: %v", err)
	}
	var unread int
	f.svc.Bus.Subscribe(protocol.EventInboxUnread, func(e events.Event) {
		payload, _ := e.Payload.(map[string]any)
		if e.WorkspaceID == f.fx.WorkspaceID && payload["item_id"] == notice && payload["recipient_id"] == f.fx.UserID {
			unread++
		}
	})
	f.exec("UPDATE agent_runtime SET paused_at=$2 WHERE id=$1", f.runtimes[1], f.now)
	secondAgent := f.fx.Agent(t, "second agent", f.runtimes[1])
	f.fx.Task(t, secondAgent, testutil.Cols{
		"runtime_id": f.runtimes[1], "status": "queued", "created_at": f.now.Add(-11 * time.Minute),
	})
	f.watchdog(1)
	f.watchdog(1)
	if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE id=$1 AND NOT read AND NOT archived
		AND details->>'runtime_stall'='queue/stalled'`, notice); n != 1 || unread != 1 {
		t.Fatalf("reopened notice rows = %d, unread events = %d, want one each", n, unread)
	}
}

func TestRuntimeWatchdogDiscardedBuilderSettlesMachineNotice(t *testing.T) {
	f := newFallbackFixture(t, false)
	f.exec(`UPDATE agent_runtime SET runtime_mode='local', metadata='{"host_id":"shared-machine"}'
		WHERE id IN ($1,$2)`, f.runtimes[0], f.runtimes[1])
	f.setOnline(0, false)
	f.setOnline(1, false)
	first := f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	f.watchdog(1)
	var notice string
	if err := f.pool.QueryRow(t.Context(), `UPDATE inbox_item SET read=true, archived=true
		WHERE workspace_id=$1 AND details->>'runtime_stall'='queue/stalled' RETURNING id`, f.fx.WorkspaceID).Scan(&notice); err != nil {
		t.Fatal(err)
	}

	builder := f.fx.Agent(t, "builder", f.runtimes[1], testutil.Cols{
		"kind": "system", "system_key": "agent_builder:" + f.fx.UserID,
	})
	chatID := f.fx.ChatSession(t, builder)
	f.fx.Task(t, builder, testutil.Cols{
		"runtime_id": f.runtimes[1], "chat_session_id": chatID, "status": "queued", "created_at": f.now.Add(-11 * time.Minute),
	})
	f.watchdog(1)
	if n := f.fx.Count(t, `SELECT count(*) FROM agent_queue_stall WHERE workspace_id=$1 AND agent_id=$2`, f.fx.WorkspaceID, builder); n != 1 {
		t.Fatal("the Builder must join the machine incident before discard")
	}
	if err := f.svc.runInTx(t.Context(), func(q *db.Queries) error {
		chat, err := q.GetChatSession(t.Context(), util.MustParseUUID(chatID))
		if err != nil {
			return err
		}
		_, err = DeleteChatSessionRows(t.Context(), q, chat)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.watchdog(1)
	if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE id=$1 AND details->>'runtime_stall'='queue/stalled'`, notice); n != 1 {
		t.Fatal("discarding the Builder must keep the remaining agent's notice stalled")
	}

	f.exec("UPDATE agent_task_queue SET status='completed', completed_at=$2 WHERE id=$1", first, f.now)
	f.watchdog(1)
	if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE id=$1 AND details->>'runtime_stall'='queue/recovered'`, notice); n != 1 {
		t.Fatal("finishing the last run must clear the notice after the Builder was discarded")
	}
	f.queue("queued", testutil.Cols{"created_at": f.now.Add(-12 * time.Minute)})
	f.watchdog(2)
	if n := f.fx.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND id<>$2 AND NOT read AND NOT archived
		AND details->>'runtime_stall'='queue/stalled'`, f.fx.WorkspaceID, notice); n != 1 {
		t.Fatal("the next stall on the machine must produce a new unread notice")
	}
}
