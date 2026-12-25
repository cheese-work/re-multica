package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/handler"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// A blocking ask guard: an agent reaches a person only with a question card.
func TestNotification_AskGuard(t *testing.T) {
	queries := db.New(testPool)
	bus := newNotificationBus(t, queries)

	email := "notif-ask-guard-owner@multica.ai"
	ownerID := createNotificationMember(t, email)
	t.Cleanup(func() { cleanupTestUser(t, email) })

	var previous []byte
	if err := testPool.QueryRow(context.Background(), `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&previous); err != nil {
		t.Fatalf("read workspace settings: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings = $2 WHERE id = $1`, testWorkspaceID, previous)
	})

	const agentID = "00000000-0000-4000-8000-0000000000a2"
	mention := "[@Owner](mention://member/" + ownerID + ")"
	// An agent asking a person to merge work it may merge itself.
	needless := "**" + mention + " please merge the pull request.** It is ready, the review passed and checks are green."
	const card = `{"gate":"production_deploy","questions":[{"id":"deploy","type":"single","title":"Deploy to production?","options":[{"id":"a","label":"Deploy"},{"id":"b","label":"Wait"}]}]}`

	for _, tc := range []struct {
		name, mode, author, content, question string
		mentioned, asked                      int
	}{
		{name: "off keeps the tag", mode: "off", author: "agent", content: needless, mentioned: 1},
		{name: "warn keeps the tag", mode: "warn", author: "agent", content: needless, mentioned: 1},
		{name: "block drops the tag", mode: "block", author: "agent", content: needless},
		{name: "block drops @all", mode: "block", author: "agent", content: "[@all](mention://all/all) merged."},
		{name: "block delivers a real question", mode: "block", author: "agent", content: mention + " deploy?", question: card, asked: 1},
		{name: "block leaves people alone", mode: "block", author: "member", content: needless, mentioned: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := testPool.Exec(context.Background(),
				`UPDATE workspace SET settings = jsonb_build_object('ask_guard_mode', $2::text) WHERE id = $1`, testWorkspaceID, tc.mode); err != nil {
				t.Fatalf("set ask guard mode: %v", err)
			}
			issueID := createTestIssue(t, testWorkspaceID, testUserID)
			t.Cleanup(func() {
				cleanupInboxForIssue(t, issueID)
				cleanupTestIssue(t, issueID)
			})
			authorID := agentID
			if tc.author == "member" {
				authorID = testUserID
			}
			var commentID string
			if err := testPool.QueryRow(context.Background(), `
				INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type, question)
				VALUES ($1, $2, $3, $4, $5, 'comment', NULLIF($6, '')::jsonb)
				RETURNING id
			`, issueID, testWorkspaceID, tc.author, authorID, tc.content, tc.question).Scan(&commentID); err != nil {
				t.Fatalf("create comment: %v", err)
			}
			comment := handler.CommentResponse{
				ID: commentID, IssueID: issueID, AuthorType: tc.author, AuthorID: authorID,
				Content: tc.content, Type: "comment",
			}
			if tc.question != "" {
				comment.Question = json.RawMessage(tc.question)
			}
			// The inbox counts are per recipient, so start each case empty.
			if _, err := testPool.Exec(context.Background(), `DELETE FROM inbox_item WHERE recipient_id = $1`, ownerID); err != nil {
				t.Fatalf("clear inbox: %v", err)
			}
			bus.Publish(events.Event{
				Type: protocol.EventCommentCreated, WorkspaceID: testWorkspaceID, ActorType: tc.author, ActorID: authorID,
				Payload: map[string]any{"comment": comment, "issue_title": "ask guard", "issue_status": "in_progress"},
			})

			if got, _ := countInboxByTypeForRecipient(t, ownerID, "mentioned"); got != tc.mentioned {
				t.Errorf("mentioned = %d, want %d", got, tc.mentioned)
			}
			if got, _ := countInboxByTypeForRecipient(t, ownerID, "agent_question"); got != tc.asked {
				t.Errorf("agent_question = %d, want %d", got, tc.asked)
			}
			var subscribed bool
			if err := testPool.QueryRow(context.Background(),
				`SELECT EXISTS (SELECT 1 FROM issue_subscriber WHERE issue_id = $1 AND user_id = $2)`, issueID, ownerID).Scan(&subscribed); err != nil {
				t.Fatalf("read subscription: %v", err)
			}
			if want := tc.mentioned+tc.asked > 0; subscribed != want {
				t.Errorf("subscribed = %v, want %v", subscribed, want)
			}
		})
	}
}
