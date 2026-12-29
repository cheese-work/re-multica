package handler

import (
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestCreateComment_DefaultReportParent(t *testing.T) {
	const pr = "https://github.com/example/widgets/pull/7"
	runtimeID := dbfx.Runtime(t, "report runtime")
	agentID := dbfx.Agent(t, "report author", runtimeID)
	recipient := dbfx.Agent(t, "report recipient", runtimeID)

	for _, name := range []string{
		"clear PR match", "match in a reply", "hand-off without PR", "two roots", "unrelated PR",
		"explicit parent", "member comment", "agent mention", "squad fallback", "idempotent retry",
	} {
		t.Run(name, func(t *testing.T) {
			issueID := dbfx.Issue(t, "Original PR handoff")
			taskID := dbfx.Task(t, agentID, testutil.Cols{
				"issue_id": issueID, "runtime_id": runtimeID, "status": "running",
				"originator_user_id": testUserID, "accountable_user_id": testUserID,
			})
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), issueID)

			parent := dbfx.Comment(t, issueID, "Ready for review.")
			if name == "match in a reply" {
				dbfx.Comment(t, issueID, "PR: "+pr, testutil.Cols{"parent_id": parent})
			} else if name != "hand-off without PR" {
				dbfx.Exec(t, "UPDATE comment SET content = $2 WHERE id = $1", parent, "Ready for review. [PR]("+pr+")")
			}

			body := map[string]any{"content": "Review PASS for " + pr + "/files"}
			want := parent
			switch name {
			case "hand-off without PR":
				body["content"] = "Verified [handoff](https://example.test/team/issues/ISSUE-1#comment-" + parent + ")"
			case "two roots":
				dbfx.Comment(t, issueID, "Another thread about "+pr)
				want = ""
			case "unrelated PR":
				body["content"] = "Review PASS for https://github.com/example/other/pull/7"
				want = ""
			case "explicit parent":
				want = dbfx.Comment(t, issueID, "Explicit reply target")
				body["parent_id"] = want
			case "member comment":
				want = ""
			case "agent mention":
				body["content"] = "Review PASS for " + pr + "\n" + agentMention("Reviewer", recipient)
				want = ""
			case "squad fallback":
				squadID := dbfx.Squad(t, "Review squad", recipient)
				dbfx.Exec(t, "UPDATE issue SET assignee_type = 'squad', assignee_id = $2 WHERE id = $1", issueID, squadID)
				want = ""
			}

			post := func(status int) CommentResponse {
				t.Helper()
				r := withURLParam(newRequest(http.MethodPost, "/api/issues/"+issueID+"/comments", body), "id", issueID)
				if name != "member comment" {
					r.Header.Set("X-Agent-ID", agentID)
					r.Header.Set("X-Task-ID", taskID)
				}
				if name == "idempotent retry" {
					r.Header.Set(commentIdempotencyKeyHeader, "report-"+taskID)
				}
				var comment CommentResponse
				testutil.Call(t, testHandler.CreateComment, r).Want(status).JSON(&comment)
				var got string
				if comment.ParentID != nil {
					got = *comment.ParentID
				}
				if got != want {
					t.Fatalf("parent = %q, want %q", got, want)
				}
				return comment
			}
			comment := post(http.StatusCreated)
			if name == "idempotent retry" {
				dbfx.Comment(t, issueID, "Now this PR appears in two threads: "+pr)
				if replay := post(http.StatusOK); replay.ID != comment.ID {
					t.Fatalf("retry created %s, want saved comment %s", replay.ID, comment.ID)
				}
			}
			if name == "agent mention" || name == "squad fallback" {
				if n := dbfx.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2 AND trigger_comment_id = $3", issueID, recipient, comment.ID); n != 1 {
					t.Fatalf("routing created %d recipient runs, want 1", n)
				}
			} else if n := dbfx.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND trigger_comment_id = $2", issueID, comment.ID); n != 0 {
				t.Fatalf("report created %d recipient runs, want 0", n)
			}
		})
	}
}
