package service

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

func TestStuckWorkDailyNotice(t *testing.T) {
	f := newFallbackFixture(t, false)
	ctx := t.Context()
	ws := util.MustParseUUID(f.fx.WorkspaceID)
	f.now = time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC)
	stale := f.now.Add(-48 * time.Hour)
	svc := IssueWakeupService{Tasks: f.svc}
	sweep := func(plan time.Time) {
		t.Helper()
		if err := svc.noticeStuckWork(ctx, ws, plan); err != nil {
			t.Fatal(err)
		}
	}
	sweep(f.now.AddDate(0, 0, -1)) // Quiet day contributes a zero baseline.
	f.fx.Issue(t, "blocked work", testutil.Cols{"status": "blocked", "updated_at": stale, "last_activity_at": stale})
	// A private blocker of a public issue may not appear in the owner's digest.
	project := f.fx.Project(t, "private", testutil.Cols{"visibility": "private"})
	private := f.fx.Issue(t, "private blocker", testutil.Cols{"status": "in_progress", "project_id": project, "updated_at": stale, "last_activity_at": stale})
	public := f.fx.Issue(t, "public blocker")
	for _, blocker := range []string{private, public} {
		dependent := f.fx.Issue(t, "dependent")
		f.exec("INSERT INTO issue_blocker (workspace_id,issue_id,blocker_issue_id,created_by_type,created_by_id) VALUES ($1,$2,$3,'member',$4)",
			ws, dependent, blocker, f.fx.UserID)
	}
	for range 2 {
		sweep(f.now)
	}
	var count int
	var body pgtype.Text
	var privateKey, publicKey string
	for _, target := range []struct {
		id  string
		key *string
	}{{private, &privateKey}, {public, &publicKey}} {
		if err := f.pool.QueryRow(ctx, "SELECT w.issue_prefix || '-' || i.number::text FROM issue i JOIN workspace w ON w.id=i.workspace_id WHERE i.id=$1", target.id).Scan(target.key); err != nil {
			t.Fatal(err)
		}
	}
	err := f.pool.QueryRow(ctx, "SELECT count(*), max(body) FROM inbox_item WHERE workspace_id=$1 AND type=$2", ws, "stuck_work_digest").Scan(&count, &body)
	if err != nil || count != 1 || !strings.Contains(body.String, "1 blocked and 0 in progress") ||
		!strings.Contains(body.String, "+1.") ||
		!strings.Contains(body.String, "1 idle issues without an end event, owner, or deadline.") || !strings.Contains(body.String, publicKey+" (") ||
		strings.Contains(body.String, privateKey+" (") {
		t.Fatalf("daily notices=%d, body=%q, error=%v", count, body.String, err)
	}
	t.Log(body.String)
	f.exec("UPDATE issue SET project_id=$2 WHERE id=$1", public, project)
	var visible bool
	err = f.pool.QueryRow(ctx, `SELECT stuck_work_notice_visible(workspace_id, recipient_id, details)
        FROM inbox_item WHERE workspace_id=$1 AND type='stuck_work_digest'`, ws).Scan(&visible)
	if err != nil || visible {
		t.Fatalf("old digest visible after its issue became private: %v, error=%v", visible, err)
	}
}

func TestStuckWorkDigestCountsIncompleteWaits(t *testing.T) {
	f := newFallbackFixture(t, false)
	f.now = time.Date(2027, 1, 1, 2, 0, 0, 0, time.UTC)
	stale := f.now.Add(-48 * time.Hour)
	ws := util.MustParseUUID(f.fx.WorkspaceID)
	newIssue := func(status string) string {
		return f.fx.Issue(t, "wait audit "+status, testutil.Cols{
			"status": status, "assignee_type": "agent", "assignee_id": f.agentID,
			"updated_at": stale, "last_activity_at": stale,
		})
	}
	wake := func(issue string, deadline any) {
		f.exec(`INSERT INTO issue_wakeup
			(id, workspace_id, issue_id, agent_id, created_by, instruction, kind, mode, event_types, condition, expires_at, on_timeout)
			VALUES (gen_random_uuid(), $1, $2, $3, $4, 'follow up', 'event', 'once', '{condition.met}',
			        '{"type":"issue_field","field":"status","value":"done"}', $5, 'wake')`,
			ws, issue, f.agentID, f.fx.UserID, deadline)
	}
	blocked := newIssue("blocked")
	inReview := newIssue("in_review")
	wake(inReview, nil)
	wake(inReview, nil)
	wake(newIssue("in_progress"), f.now.Add(time.Hour))
	newIssue("done")
	newIssue("backlog")
	active := newIssue("in_progress")
	f.fx.Task(t, f.agentID, testutil.Cols{"issue_id": active, "runtime_id": f.runtimes[0], "status": "running"})
	svc := IssueWakeupService{Tasks: f.svc}
	if err := svc.noticeStuckWork(t.Context(), ws, f.now); err != nil {
		t.Fatal(err)
	}
	var body string
	err := f.pool.QueryRow(t.Context(), "SELECT body FROM inbox_item WHERE workspace_id=$1 AND type='stuck_work_digest'", ws).Scan(&body)
	if err != nil || !strings.Contains(body, "2 idle issues without an end event, owner, or deadline.") {
		t.Fatalf("digest body=%q, error=%v", body, err)
	}
	f.exec("UPDATE issue SET status='done' WHERE id=$1", blocked)
	if err := svc.noticeStuckWork(t.Context(), ws, f.now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	err = f.pool.QueryRow(t.Context(), "SELECT body FROM inbox_item WHERE workspace_id=$1 AND type='stuck_work_digest' ORDER BY created_at DESC LIMIT 1", ws).Scan(&body)
	if err != nil || !strings.Contains(body, "1 idle issues without an end event, owner, or deadline.") {
		t.Fatalf("digest for incomplete waits alone body=%q, error=%v", body, err)
	}
}

func TestStuckWorkAutopilotFailureReplay(t *testing.T) {
	f := newFallbackFixture(t, false)
	ctx := t.Context()
	ws := util.MustParseUUID(f.fx.WorkspaceID)
	var autopilot pgtype.UUID
	if err := f.pool.QueryRow(ctx, `INSERT INTO autopilot(workspace_id,title,assignee_id,created_by_type,created_by_id)
        VALUES ($1,'Stuck-work watchdog',$2,'member',$3) RETURNING id`, ws, f.agentID, f.fx.UserID).Scan(&autopilot); err != nil {
		t.Fatal(err)
	}
	add := func(status string, at time.Time) {
		f.now = at
		t.Helper()
		f.exec("INSERT INTO autopilot_run(autopilot_id,source,status,triggered_at,completed_at) VALUES ($1,'schedule',$2,$3,$3)", autopilot, status, at)
	}
	verify := func(want int) {
		t.Helper()
		if err := f.svc.noticeScheduledAutopilotFailures(ctx, ws, autopilot); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND type='scheduled_autopilot_failed'", ws).Scan(&count); err != nil || count != want {
			t.Fatalf("notices=%d, want %d, error=%v", count, want, err)
		}
	}
	// Actual terminal times from the watchdog's run history, UTC.
	date := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	add("completed", date.Add(11*time.Hour+9*time.Minute+37*time.Second))
	for i, elapsed := range []time.Duration{14*time.Hour + 59*time.Second, 17*time.Hour + time.Minute,
		20*time.Hour + time.Minute, 23*time.Hour + time.Minute, 26*time.Hour + 2*time.Minute + 32*time.Second, 29*time.Hour + 32*time.Second} {
		add("failed", date.Add(elapsed))
		verify(min(i, 1))
	}
	verify(1)
	var body string
	if err := f.pool.QueryRow(ctx, "SELECT body FROM inbox_item WHERE workspace_id=$1 AND type='scheduled_autopilot_failed'", ws).Scan(&body); err != nil {
		t.Fatal(err)
	}
	t.Log(body)
	add("completed", date.Add(30*time.Hour))
	add("failed", date.Add(31*time.Hour))
	verify(1)
	f.exec("UPDATE autopilot SET status='paused' WHERE id=$1", autopilot)
	add("failed", date.Add(32*time.Hour))
	verify(1)
	f.exec("UPDATE autopilot SET status='active' WHERE id=$1", autopilot)
	f.now = date.Add(57 * time.Hour)
	verify(1)
	add("failed", date.Add(58*time.Hour))
	verify(2)
}
