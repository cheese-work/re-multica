package service

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestStuckWorkReviewRegressions(t *testing.T) {
	for _, tc := range []struct{ name, kind, want string }{
		{"red PR is not a recovery path", "red", "1 blocked and 0 in progress"},
		{"idle assignee needs follow-up", "agent", "Owner action: follow up with the assignee"},
		{"parked blocker strands dependent", "backlog", "1 blocked and 0 in progress"},
		{"running blocker can release dependent", "running", ""},
		{"unanswered question needs attention", "question", "1 blocked and 0 in progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFallbackFixture(t, false)
			f.now = time.Now().UTC().Truncate(time.Hour)
			stale := f.now.Add(-48 * time.Hour)
			ws := util.MustParseUUID(f.fx.WorkspaceID)
			issue := f.fx.Issue(t, "blocked work", testutil.Cols{"status": "blocked", "updated_at": stale, "last_activity_at": stale})
			if tc.kind == "red" {
				f.exec(`WITH pr AS (
                    INSERT INTO github_pull_request(workspace_id, installation_id, repo_owner, repo_name, pr_number,
                        title,state,html_url,pr_created_at,pr_updated_at,checks_rollup_state)
                    VALUES ($1, 1,'fixture','fixture',42,'Red PR','open','https://example.test/pull/42',$3,$3,'FAILURE')
                    RETURNING id)
                    INSERT INTO issue_pull_request(issue_id,pull_request_id) SELECT $2,id FROM pr`, ws, issue, stale)
			} else if tc.kind == "question" {
				f.fx.Comment(t, issue, "Owner decision needed", testutil.Cols{"question": testutil.Raw("'{}'::jsonb")})
			} else {
				status := "backlog"
				if tc.kind == "agent" {
					status = "blocked"
				}
				if tc.kind == "running" {
					status = "in_progress"
				}
				blocker := f.fx.Issue(t, "blocker", testutil.Cols{"status": status, "assignee_type": "agent", "assignee_id": f.agentID, "updated_at": stale, "last_activity_at": stale})
				f.exec(`INSERT INTO issue_blocker(workspace_id,issue_id,blocker_issue_id,created_by_type,created_by_id)
                    VALUES ($1,$2,$3,'member',$4)`, ws, issue, blocker, f.fx.UserID)
				if tc.kind == "running" {
					f.fx.Task(t, f.agentID, testutil.Cols{"runtime_id": f.runtimes[0], "issue_id": blocker, "status": "running"})
					// A recoverable wait also needs an owner and a deadline to
					// stay out of the incomplete-wait count.
					f.exec(`UPDATE issue SET assignee_type='agent', assignee_id=$2, due_date=$3 WHERE id=$1`,
						issue, f.agentID, f.now.AddDate(0, 0, 1).Format("2006-01-02"))
				}
			}
			f.exec("UPDATE issue SET updated_at=$2,last_activity_at=$2 WHERE id=$1", issue, stale)
			svc := IssueWakeupService{Tasks: f.svc}
			if err := svc.noticeStuckWork(t.Context(), ws, f.now); err != nil {
				t.Fatal(err)
			}
			var body string
			if err := f.pool.QueryRow(t.Context(), `SELECT coalesce(max(body),'') FROM inbox_item WHERE workspace_id=$1 AND type='stuck_work_digest'`, ws).Scan(&body); err != nil {
				t.Fatal(err)
			}
			if (tc.want == "" && body != "") || (tc.want != "" && !strings.Contains(body, tc.want)) {
				t.Fatalf("digest %q, want %q", body, tc.want)
			}
		})
	}
}

func TestIncompleteIssueWaitEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, kind, timeout                           string
		card, answered, missingEvent, missingDeadline bool
	}{
		{name: "task terminal", kind: "task", timeout: "wake"},
		{name: "silent expiry", kind: "condition", timeout: "end", missingDeadline: true},
		{name: "step card", card: true},
		{name: "complete wakeup with step card", kind: "condition", timeout: "wake", card: true},
		{name: "answered step card", card: true, answered: true, missingEvent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFallbackFixture(t, false)
			id := f.fx.Issue(t, tc.name, testutil.Cols{
				"status": "in_progress", "assignee_type": "agent", "assignee_id": f.agentID,
			})
			if tc.card {
				card := f.fx.Comment(t, id, "Decision", testutil.Cols{
					"question": testutil.Raw(`'{"holds_step":"preview"}'::jsonb`),
				})
				if tc.kind == "" {
					f.exec("UPDATE issue SET due_date=CURRENT_DATE+1 WHERE id=$1", id)
				}
				f.exec(`INSERT INTO inbox_item(workspace_id, issue_id, type, recipient_type, recipient_id,
					severity, title, body, actor_type, actor_id, details)
					VALUES ($1,$2,'agent_question','member',$3,'action_required','Decision','Decision',
					'agent',$4,jsonb_build_object('comment_id',$5::text))`,
					f.fx.WorkspaceID, id, f.fx.UserID, f.agentID, card)
				if tc.answered {
					f.exec("UPDATE comment SET question_answered_at=now() WHERE id=$1", card)
				}
			}
			if tc.kind != "" {
				var task, condition any
				events := "{condition.met}"
				if tc.kind == "task" {
					task = f.fx.Task(t, f.agentID, testutil.Cols{
						"issue_id": id, "runtime_id": f.runtimes[0], "status": "completed",
					})
					events = "{task.completed,task.failed,task.cancelled}"
				} else {
					condition = `{"type":"issue_field","field":"status","value":"done"}`
				}
				f.exec(`INSERT INTO issue_wakeup
					(id,workspace_id,issue_id,agent_id,created_by,instruction,kind,mode,event_types,
					filter_task_id,condition,expires_at,on_timeout)
					VALUES (gen_random_uuid(),$1,$2,$3,$4,'follow up','event','once',$5::text[],$6,$7,now()+interval '1 day',$8)`,
					f.fx.WorkspaceID, id, f.agentID, f.fx.UserID, events, task, condition, tc.timeout)
			}
			rows, err := db.New(f.pool).ListIncompleteIssueWaits(t.Context(), db.ListIncompleteIssueWaitsParams{
				WorkspaceID: util.MustParseUUID(f.fx.WorkspaceID), IssueID: util.MustParseUUID(id),
			})
			if err != nil {
				t.Fatal(err)
			}
			if !tc.missingEvent && !tc.missingDeadline {
				if len(rows) != 0 {
					t.Fatalf("complete wait reported as incomplete: %+v", rows)
				}
			} else if len(rows) != 1 || rows[0].MissingEndEvent.Bool != tc.missingEvent ||
				rows[0].MissingDeadline.Bool != tc.missingDeadline || rows[0].MissingOwner.Bool {
				t.Fatalf("unexpected missing fields: %+v", rows)
			}
		})
	}
}

func TestStuckWorkPreviewsOverdueWakeOnce(t *testing.T) {
	f := newFallbackFixture(t, false)
	ws := util.MustParseUUID(f.fx.WorkspaceID)
	f.now = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	newIssue := func(name, status, date string) string {
		return f.fx.Issue(t, name, testutil.Cols{
			"status": status, "due_date": date, "assignee_id": f.agentID, "assignee_type": "agent",
		})
	}
	overdue := newIssue("Overdue", "in_progress", "2026-12-31")
	newIssue("Due on second scan", "in_progress", "2027-01-02")
	newIssue("Closed", "done", "2026-12-31")
	active := newIssue("Active", "in_progress", "2026-12-31")
	f.fx.Task(t, f.agentID, testutil.Cols{"issue_id": active, "runtime_id": f.runtimes[0], "status": "running"})
	human := newIssue("Decision", "in_progress", "2026-12-31")
	f.fx.Comment(t, human, "Decision", testutil.Cols{"question": testutil.Raw(`'{"holds_step":"preview"}'::jsonb`)})
	for _, kind := range []string{"at", "every", "cron"} {
		scheduled := newIssue("Has native "+kind+" wake", "in_progress", "2026-12-31")
		f.exec(`INSERT INTO issue_wakeup(id,workspace_id,issue_id,agent_id,created_by,instruction,
			kind,mode,event_types,next_fire_at,interval_seconds,cron_expression)
			VALUES (gen_random_uuid(),$1,$2,$3,$4,'follow up',$5,
			CASE WHEN $5='at' THEN 'once' ELSE 'continuous' END,'{}',$6,
			CASE WHEN $5='every' THEN 3600 END,
			CASE WHEN $5='cron' THEN '0 * * * *' END)`,
			ws, scheduled, f.agentID, f.fx.UserID, kind, f.now.Add(time.Hour))
	}
	// Two non-waking subscriptions must still yield one issue-date candidate.
	f.exec(`INSERT INTO issue_wakeup(id,workspace_id,issue_id,agent_id,created_by,instruction,kind,mode,event_types)
		SELECT gen_random_uuid(),$1,$2,$3,$4,'observe','event','once','{issue.updated}' FROM generate_series(1,2)`,
		ws, overdue, f.agentID, f.fx.UserID)
	// The digest runs for every owner, but the operational log is per workspace.
	owner := f.fx.User(t, "Second owner", "second-owner@example.test")
	f.fx.Member(t, f.fx.WorkspaceID, owner, "owner")

	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	svc := IssueWakeupService{Tasks: f.svc}
	if err := svc.noticeStuckWork(t.Context(), ws, f.now); err != nil {
		t.Fatal(err)
	}
	for _, scan := range []time.Time{f.now, f.now.AddDate(0, 0, 1)} {
		if err := svc.noticeStuckWork(t.Context(), ws, scan); err != nil {
			t.Fatal(err)
		}
	}
	const message = "overdue issue wait would wake assignee"
	if strings.Count(logs.String(), message) != 1 || !strings.Contains(logs.String(), "issue_id="+overdue) {
		t.Fatalf("want one overdue issue preview for %s, got %s", overdue, logs.String())
	}
	if got := f.fx.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", overdue); got != 0 {
		t.Fatalf("log-only audit queued %d runs", got)
	}
}

func overdueIssueWithDeadlineFollowup(t *testing.T, f *fallbackFixture, status string, completed time.Time) string {
	t.Helper()
	ws := util.MustParseUUID(f.fx.WorkspaceID)
	issue := f.fx.Issue(t, "Still overdue after deadline follow-up", testutil.Cols{
		"status": "in_progress", "assignee_type": "agent", "assignee_id": f.agentID,
		"due_date": "2026-12-31",
	})
	task := f.fx.Task(t, f.agentID, testutil.Cols{
		"issue_id": issue, "runtime_id": f.runtimes[0], "status": status, "completed_at": completed,
	})
	f.exec(`WITH timer AS (
		INSERT INTO issue_wakeup (id,workspace_id,issue_id,agent_id,created_by,instruction,kind,mode,enabled,last_task_id)
		VALUES (gen_random_uuid(),$1,$2,$3,$4,'deadline','at','once',false,$5) RETURNING id
	)
	INSERT INTO issue_deadline (workspace_id,issue_id,basis,member_set,wakeup_id)
	SELECT $1,$2,'',true,id FROM timer`, ws, issue, f.agentID, f.fx.UserID, task)
	return issue
}

func TestStuckWorkPreviewsSecondDeadlineMiss(t *testing.T) {
	f := newFallbackFixture(t, false)
	ws := util.MustParseUUID(f.fx.WorkspaceID)
	completed := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	issue := overdueIssueWithDeadlineFollowup(t, f, "completed", completed)
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	svc := IssueWakeupService{Tasks: f.svc}
	scan := func(plan time.Time) {
		t.Helper()
		if err := svc.noticeStuckWork(t.Context(), ws, plan); err != nil {
			t.Fatal(err)
		}
	}
	const escalation = "overdue issue wait would notify Inbox"
	secondMiss := completed.Add(24 * time.Hour)
	scan(secondMiss.Add(-time.Second))
	if strings.Contains(logs.String(), escalation) {
		t.Fatalf("escalated before the second deadline: %s", logs.String())
	}
	scan(secondMiss)
	scan(secondMiss)
	if strings.Count(logs.String(), escalation) != 1 ||
		!strings.Contains(logs.String(), "cause=deadline_still_overdue_after_followup") ||
		!strings.Contains(logs.String(), "next_review_at=2027-01-03T12:00:00") {
		t.Fatalf("want one Inbox preview with cause and next review time: %s", logs.String())
	}
	if strings.Contains(logs.String(), "overdue issue wait would wake assignee") {
		t.Fatal("already delivered a deadline follow-up")
	}
	if got := f.fx.Count(t, "SELECT count(*) FROM inbox_item WHERE issue_id=$1", issue); got != 0 {
		t.Fatalf("log-only escalation created %d Inbox items", got)
	}
}

func TestStuckWorkPreviewsWakeAfterUnusableDeadlineFollowup(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		reassign     bool
	}{
		{name: "failed", status: "failed"},
		{name: "cancelled", status: "cancelled"},
		{name: "reassigned", status: "completed", reassign: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFallbackFixture(t, false)
			ws := util.MustParseUUID(f.fx.WorkspaceID)
			now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
			issue := overdueIssueWithDeadlineFollowup(t, f, tc.status, now.Add(-48*time.Hour))
			assignee := f.agentID
			if tc.reassign {
				assignee = f.fx.Agent(t, "New assignee", f.runtimes[0])
				f.exec("UPDATE issue SET assignee_id=$2 WHERE id=$1", issue, assignee)
			}
			var logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(old)
			svc := IssueWakeupService{Tasks: f.svc}
			for range 2 {
				if err := svc.noticeStuckWork(t.Context(), ws, now); err != nil {
					t.Fatal(err)
				}
			}
			if strings.Count(logs.String(), "overdue issue wait would wake assignee") != 1 ||
				!strings.Contains(logs.String(), "issue_id="+issue+" agent_id="+assignee) ||
				strings.Contains(logs.String(), "overdue issue wait would notify Inbox") {
				t.Fatalf("want one wake preview for current assignee %s, got %s", assignee, logs.String())
			}
		})
	}
}

func TestStuckWorkPreviewsMergedDependencyOnce(t *testing.T) {
	f := newFallbackFixture(t, false)
	ws := util.MustParseUUID(f.fx.WorkspaceID)
	f.exec(`INSERT INTO issue_status(workspace_id,key,name,category,color,position)
		VALUES ($1,'merged','Merged','started','#888888',60)`, ws)
	target := f.fx.Issue(t, "Merged target", testutil.Cols{"status": "merged"})
	done := f.fx.Issue(t, "Accepted target", testutil.Cols{"status": "done"})
	for _, dependency := range []string{target, target, done} {
		waiter := f.fx.Issue(t, "Wait for acceptance", testutil.Cols{"status": "blocked"})
		f.exec(`INSERT INTO issue_wakeup(id,workspace_id,issue_id,agent_id,created_by,instruction,
			kind,mode,event_types,condition)
			VALUES (gen_random_uuid(),$1,$2,$3,$4,'wait for acceptance','event','once','{condition.met}',
			jsonb_build_object('type','other_issue','state','done','issue_id',$5::text))`,
			ws, waiter, f.agentID, f.fx.UserID, dependency)
	}
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	svc := IssueWakeupService{Tasks: f.svc}
	for _, scan := range []time.Time{f.now, f.now, f.now.AddDate(0, 0, 1)} {
		if err := svc.noticeStuckWork(t.Context(), ws, scan); err != nil {
			t.Fatal(err)
		}
	}
	const message = "merged issue is still awaited for done"
	if strings.Count(logs.String(), message) != 1 || !strings.Contains(logs.String(), "issue_id="+target) {
		t.Fatalf("want one preview for merged issue %s, got %s", target, logs.String())
	}
	if got := f.fx.Count(t, "SELECT count(*) FROM issue_wakeup WHERE workspace_id=$1 AND enabled", ws); got != 3 {
		t.Fatalf("preview changed the active waits: got %d, want 3", got)
	}
}

func TestStuckWorkPreviewsWaitingAndIdleLoad(t *testing.T) {
	f := newFallbackFixture(t, false)
	ws := util.MustParseUUID(f.fx.WorkspaceID)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	cols := testutil.Cols{"status": "in_progress", "assignee_type": "agent", "assignee_id": f.agentID,
		"last_activity_at": now.Add(-24 * time.Hour), "updated_at": now.Add(-24 * time.Hour)}
	parent := f.fx.Issue(t, "Parent", cols)
	timer := f.fx.Issue(t, "Dated check", cols)
	deadlineOnly := f.fx.Issue(t, "Issue deadline only", cols)
	child := f.fx.Issue(t, "Open child", testutil.Cols{"parent_issue_id": parent, "status": "todo"})
	f.exec(`INSERT INTO issue_wakeup(id,workspace_id,issue_id,agent_id,created_by,instruction,kind,mode,event_types,system_rule)
		VALUES (gen_random_uuid(),$1,$2,$3,$4,'children','event','continuous','{condition.met}','child_done')
		ON CONFLICT DO NOTHING`, ws, parent, f.agentID, f.fx.UserID)
	f.exec(`INSERT INTO issue_wakeup(id,workspace_id,issue_id,agent_id,created_by,instruction,kind,mode,event_types,next_fire_at)
		VALUES (gen_random_uuid(),$1,$2,$3,$4,'dated check','at','once','{}',$5)`, ws, timer, f.agentID, f.fx.UserID, now.Add(time.Hour))
	for _, issueID := range []string{deadlineOnly, timer} {
		f.exec(`WITH deadline_wakeup AS (
			INSERT INTO issue_wakeup (id,workspace_id,issue_id,agent_id,created_by,instruction,kind,mode,next_fire_at)
			VALUES (gen_random_uuid(),$1,$2,$3,$4,'issue deadline','at','once',$5) RETURNING id
		)
		INSERT INTO issue_deadline (workspace_id,issue_id,basis,member_set,wakeup_id)
		SELECT $1,$2,'',true,id FROM deadline_wakeup`, ws, issueID, f.agentID, f.fx.UserID, now.Add(time.Hour))
	}
	for range 17 {
		f.fx.Issue(t, "Idle", cols)
	}
	urgent := f.fx.Issue(t, "Urgent", cols)
	f.exec("UPDATE issue SET priority='urgent' WHERE id=$1", urgent)
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	svc := IssueWakeupService{Tasks: f.svc}
	scan := func() {
		t.Helper()
		if err := svc.noticeStuckWork(t.Context(), ws, now); err != nil {
			t.Fatal(err)
		}
	}
	scan()
	const waiting = "issue would appear in Waiting"
	const load = "agent idle issue count above intake threshold"
	if strings.Count(logs.String(), waiting) != 2 || !strings.Contains(logs.String(), "reason=children") ||
		!strings.Contains(logs.String(), "reason=dated_check") || strings.Contains(logs.String(), load) {
		t.Fatalf("expected two Waiting candidates and no load warning at 20: %s", logs.String())
	}
	f.fx.Issue(t, "One more idle issue", cols)
	scan()
	if strings.Count(logs.String(), waiting) != 2 || !strings.Contains(logs.String(), load) ||
		!strings.Contains(logs.String(), "idle_count=21") {
		t.Fatalf("expected no duplicate Waiting candidates and a warning at 21: %s", logs.String())
	}
	if got := f.fx.Count(t, `SELECT count(*) FROM issue WHERE id IN ($1,$2) AND status='in_progress'`, parent, timer); got != 2 {
		t.Fatalf("preview moved an issue out of In progress")
	}
	if got := f.fx.Count(t, `SELECT count(*) FROM issue WHERE id=$1 AND status='todo'`, child); got != 1 {
		t.Fatalf("preview moved the child")
	}
}
