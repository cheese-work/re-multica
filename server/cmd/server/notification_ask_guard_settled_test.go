package main

import (
	"context"
	"testing"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

func setAskGuardMode(t *testing.T, mode string) {
	t.Helper()
	var previous []byte
	if err := testPool.QueryRow(context.Background(), `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&previous); err != nil {
		t.Fatalf("read workspace settings: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings = $2 WHERE id = $1`, testWorkspaceID, previous)
	})
	if _, err := testPool.Exec(context.Background(),
		`UPDATE workspace SET settings = jsonb_build_object('ask_guard_mode', $2::text) WHERE id = $1`, testWorkspaceID, mode); err != nil {
		t.Fatalf("set ask guard mode: %v", err)
	}
}

// Muting a mention must not widen who hears about an agent's comment: every
// case reaches in block at most the people it reaches in off.
func TestNotification_AskGuardNeverWidens(t *testing.T) {
	// me asked for the work, bob and carol follow the issue, dave does not.
	type people struct{ me, bob, carol, dave string }
	setup := func(t *testing.T, mode string) (*requestFixture, people, string) {
		t.Helper()
		setAskGuardMode(t, mode)
		fx := newRequestFixture(t, nil)
		p := people{
			me:    fx.member(t, "guard-me", "manual"),
			bob:   fx.member(t, "guard-bob", "manual"),
			carol: fx.member(t, "guard-carol", "manual"),
			dave:  fx.member(t, "guard-dave", "manual"),
		}
		fx.f.Exec(t, `DELETE FROM issue_subscriber WHERE issue_id = $1 AND user_id = $2`, fx.issueID, p.dave)
		_, runs := fx.ask(t, p.me, "", fx.workerA)
		return fx, p, runs[0]
	}
	want := func(t *testing.T, fx *requestFixture, when, name, id string, mentioned, comments int) {
		t.Helper()
		if got := countInboxRowsByType(t, id, fx.issueID, "mentioned"); got != mentioned {
			t.Errorf("%s: %s mentioned = %d, want %d", when, name, got, mentioned)
		}
		if got := countInboxRowsByType(t, id, fx.issueID, "new_comment"); got != comments {
			t.Errorf("%s: %s new_comment = %d, want %d", when, name, got, comments)
		}
	}

	for _, mode := range []string{"off", "block"} {
		// What the mention itself adds, which block takes away.
		tag, muted := 1, 0
		if mode == "block" {
			tag, muted = 0, 1
		}

		t.Run(mode+"/a report naming one person", func(t *testing.T) {
			fx, p, run := setup(t, mode)
			fx.say(t, fx.workerA, run, "", memberMention(p.bob)+" here is the answer.")
			want(t, fx, "when posted", "bob", p.bob, tag, 0)
			want(t, fx, "when posted", "carol", p.carol, 0, 0)
			fx.complete(t, fx.workerA, run)
			want(t, fx, "settled", "me", p.me, 0, 1)
			want(t, fx, "settled", "bob", p.bob, tag, 0)
			want(t, fx, "settled", "carol", p.carol, 0, 0)
			fx.wantUnread(t, "settled", p.me, p.bob)
		})

		t.Run(mode+"/a handoff naming one person", func(t *testing.T) {
			fx, p, run := setup(t, mode)
			fx.say(t, fx.workerA, run, "", agentMention(fx.workerB)+" "+memberMention(p.bob)+" over to you.")
			fx.complete(t, fx.workerA, run)
			want(t, fx, "completed", "bob", p.bob, tag, 0)
			want(t, fx, "completed", "carol", p.carol, 0, 0)
			fx.wantUnread(t, "completed", p.bob)
		})

		t.Run(mode+"/everyone", func(t *testing.T) {
			fx, p, run := setup(t, mode)
			fx.say(t, fx.workerA, run, "", "[@all](mention://all/all) merged.")
			want(t, fx, "when posted", "carol", p.carol, tag, muted)
			fx.complete(t, fx.workerA, run)
			want(t, fx, "completed", "carol", p.carol, tag, muted)
			fx.wantUnread(t, "completed", p.me, p.bob, p.carol)
		})

		// The sweep goes on where the server that wrote a final reply stopped.
		sweptReply := func(t *testing.T, fx *requestFixture, run, body string) (db.Comment, *service.TaskService) {
			t.Helper()
			id := fx.f.Comment(t, fx.issueID, body, testutil.Cols{"author_type": "agent", "author_id": fx.workerA, "source_task_id": run})
			q := db.New(testPool)
			reply, err := q.GetComment(t.Context(), parseUUID(id))
			if err != nil {
				t.Fatal(err)
			}
			return reply, service.NewTaskService(q, testPool, nil, fx.bus)
		}

		t.Run(mode+"/swept reply naming people", func(t *testing.T) {
			fx, p, run := setup(t, mode)
			reply, tasks := sweptReply(t, fx, run, memberMention(p.bob)+" "+memberMention(p.dave)+" done.")
			if err := announceOverdueReply(t.Context(), testPool, db.New(testPool), tasks, reply); err != nil {
				t.Fatal(err)
			}
			want(t, fx, "swept", "bob", p.bob, tag, 0)
			want(t, fx, "swept", "dave", p.dave, tag, 0)
			subscribed, err := db.New(testPool).IsIssueSubscriber(t.Context(), db.IsIssueSubscriberParams{
				IssueID: parseUUID(fx.issueID), UserType: "member", UserID: parseUUID(p.dave),
			})
			if err != nil || subscribed != (mode == "off") {
				t.Errorf("dave subscribed = %v, err %v", subscribed, err)
			}
		})

		t.Run(mode+"/swept reply naming everyone", func(t *testing.T) {
			fx, p, run := setup(t, mode)
			reply, tasks := sweptReply(t, fx, run, "[@all](mention://all/all) done.")
			if err := announceOverdueReply(t.Context(), testPool, db.New(testPool), tasks, reply); err != nil {
				t.Fatal(err)
			}
			want(t, fx, "swept", "carol", p.carol, tag, muted)
			if got := pendingReports(t, fx.issueID); len(got) != 0 {
				t.Errorf("pending reports = %v, want none", got)
			}
		})

		// A server from before issue_pending_report posts the reply under an id
		// of its own.
		t.Run(mode+"/unposted reply naming everyone", func(t *testing.T) {
			fx, _, run := setup(t, mode)
			_, tasks := sweptReply(t, fx, run, "[@all](mention://all/all) done.")
			owed := db.IssuePendingReport{
				IssueID: parseUUID(fx.issueID), CommentID: dbid.NewV7(), WorkspaceID: parseUUID(testWorkspaceID),
				RequestTaskID: parseUUID(run), OwedByTaskID: parseUUID(run),
			}
			fx.f.Exec(t, `
				INSERT INTO issue_pending_report (issue_id, comment_id, workspace_id, request_task_id, owed_by_task_id, created_at)
				VALUES ($1, $2, $3, $4, $4, now())`, fx.issueID, util.UUIDToString(owed.CommentID), testWorkspaceID, run)
			if err := postOverdueReply(t.Context(), testPool, db.New(testPool), tasks, owed); err != nil {
				t.Fatal(err)
			}
			if got := pendingReports(t, fx.issueID); len(got) != 0 {
				t.Errorf("pending reports = %v, want none", got)
			}
		})
	}
}
