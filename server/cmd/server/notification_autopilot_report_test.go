package main

import (
	"testing"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestNotification_ScheduledAutopilotReport(t *testing.T) {
	for _, tc := range []struct {
		name                                                     string
		source, body, prefs, want                                string
		unsubscribed, private, departed, sweepFirst, createIssue bool
	}{
		{name: "muted explicit mention", body: "mention", prefs: `{"comments":"muted"}`, want: "autopilot_report"},
		{name: "muted follower with missed event", body: "Daily brief", prefs: `{"comments":"muted"}`, want: "autopilot_report", sweepFirst: true},
		{name: "unmuted follower", body: "Daily brief", prefs: `{"comments":"all"}`, want: "autopilot_report"},
		{name: "live follower already notified", body: "Daily brief", prefs: `{"comments":"all","squad_handoffs":"all"}`, want: "new_comment"},
		{name: "no subscribers", body: "Daily brief", prefs: `{"comments":"muted"}`, unsubscribed: true},
		{name: "private issue", body: "Daily brief", prefs: `{"comments":"muted"}`, private: true},
		{name: "departed subscriber", body: "Daily brief", prefs: `{"comments":"muted"}`, departed: true},
		{name: "no comment", prefs: `{"comments":"muted"}`},
		{name: "manual trigger", source: "manual", body: "Daily brief", prefs: `{"comments":"muted"}`},
		{name: "create issue", body: "Daily brief", prefs: `{"comments":"all"}`, want: "new_comment", createIssue: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setAskGuardMode(t, "block")
			fx := newRequestFixture(t, nil)
			recipient := fx.member(t, "report-subscriber", "manual")
			q := db.New(testPool)
			ap := seedAutopilot(t, q, "Daily brief", "agent", parseUUID(fx.workerA), parseUUID(fx.workerA))
			if tc.createIssue {
				fx.f.Exec(t, `UPDATE autopilot SET execution_mode = 'create_issue' WHERE id = $1`, ap.ID)
			}
			if tc.private {
				project := fx.f.Project(t, "Private reports", testutil.Cols{"visibility": "private"})
				t.Cleanup(func() {
					fx.f.Exec(t, `UPDATE issue SET project_id = NULL WHERE id = $1`, fx.issueID)
				})
				fx.f.Exec(t, `UPDATE issue SET project_id = $1 WHERE id = $2`, project, fx.issueID)
			}
			apID := util.UUIDToString(ap.ID)
			if !tc.unsubscribed {
				fx.f.Exec(t, `INSERT INTO autopilot_subscriber (autopilot_id, user_id, user_type) VALUES ($1, $2, 'member')`, apID, recipient)
			}
			fx.f.Exec(t, `INSERT INTO notification_preference (workspace_id, user_id, preferences) VALUES ($1, $2, $3)`, testWorkspaceID, recipient, tc.prefs)
			if tc.departed {
				fx.f.Exec(t, `DELETE FROM member WHERE workspace_id = $1 AND user_id = $2`, testWorkspaceID, recipient)
			}
			source := tc.source
			if source == "" {
				source = "schedule"
			}
			run := fx.f.Insert(t, "autopilot_run", testutil.Cols{"autopilot_id": apID, "source": source, "status": "running"})
			task := fx.f.Task(t, fx.workerA, testutil.Cols{"autopilot_run_id": run, "runtime_id": fx.onlineRuntime})
			comment := ""
			if tc.body != "" {
				body := tc.body
				if body == "mention" {
					body = "Daily brief. " + memberMention(recipient)
				}
				comment = fx.f.Comment(t, fx.issueID, body, testutil.Cols{"author_type": "agent", "author_id": fx.workerA, "source_task_id": task})
				publishAgentCommentEvent(fx.bus, fx.issueID, comment, fx.workerA, body, "", &task)
				if got := countInboxRowsByType(t, recipient, fx.issueID, "autopilot_report"); got != 0 {
					t.Fatalf("before completion: got %d reports", got)
				}
			}
			if tc.want == "autopilot_report" {
				sweepReports(t, fx.bus)
				if got := pendingReports(t, fx.issueID); len(got) != 1 || got[0] != comment {
					t.Fatalf("before completion: pending comments = %v, want [%s]", got, comment)
				}
			}
			fx.f.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, task)
			if tc.sweepFirst {
				// Simulate a persisted success whose event was lost in a restart.
				fx.f.Exec(t, `UPDATE autopilot_run SET status = 'completed', completed_at = now() WHERE id = $1`, run)
				sweepReports(t, fx.bus)
			}
			registerAutopilotListeners(fx.bus, service.NewAutopilotService(q, testPool, fx.bus, nil))
			publishTaskCompletedEvent(fx.bus, "", fx.workerA, task)
			if tc.want == "autopilot_report" && countInboxRowsByType(t, recipient, fx.issueID, "autopilot_report") != 1 {
				t.Fatal("expected the completion or recovery sweep to deliver one report")
			}
			sweepReports(t, fx.bus)
			publishTaskCompletedEvent(fx.bus, "", fx.workerA, task)
			sweepReports(t, fx.bus)
			if got := pendingReports(t, fx.issueID); len(got) != 0 {
				t.Fatalf("sweep did not settle pending comments: %v", got)
			}
			var types, comments []string
			if err := testPool.QueryRow(t.Context(), `
				SELECT COALESCE(array_agg(type), '{}'), COALESCE(array_agg(details->>'comment_id'), '{}')
				FROM inbox_item WHERE recipient_id = $1 AND issue_id = $2
			`, recipient, fx.issueID).Scan(&types, &comments); err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if len(types) > 0 {
					t.Errorf("recipient inbox = %v, want empty", types)
				}
			} else if len(types) != 1 || types[0] != tc.want || comments[0] != comment {
				t.Errorf("recipient inbox = %v, comment links = %v, want one %s linking to %q", types, comments, tc.want, comment)
			}
		})
	}
}
