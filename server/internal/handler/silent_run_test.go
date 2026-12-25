package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// A run with nothing to report declares it and leaves no comment, unless a
// member's comment is waiting for a reply.
func TestRunWithNothingToReportPostsNoComment(t *testing.T) {
	agent := seededReadyAgentID(t)
	for _, tc := range []struct {
		name    string
		author  string // who wrote the comment the run answers, if any
		from    string // which run carries it: itself, merged in, or an earlier attempt
		declare bool
		silent  bool
	}{
		{name: "status step run", declare: true, silent: true},
		{name: "undeclared run keeps the fallback"},
		{name: "agent comment", author: "agent", from: "trigger", declare: true, silent: true},
		{name: "member comment", author: "member", from: "trigger", declare: true},
		{name: "member comment merged into the run", author: "member", from: "coalesced", declare: true},
		{name: "retry of a member comment run", author: "member", from: "retry", declare: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := dbfx.Issue(t, "silent run: "+tc.name, testutil.Cols{"assignee_type": "agent", "assignee_id": agent})
			dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", issue)
			cols := testutil.Cols{"issue_id": issue, "runtime_id": testRuntimeID, "status": "running", "workflow_step": "todo"}
			if tc.author != "" {
				authorID := testUserID
				if tc.author == "agent" {
					authorID = agent
				}
				comment := dbfx.Insert(t, "comment", testutil.Cols{"issue_id": issue, "workspace_id": testWorkspaceID, "author_type": tc.author, "author_id": authorID, "content": "please check", "type": "comment"})
				switch tc.from {
				case "trigger":
					cols["trigger_comment_id"] = comment
				case "coalesced":
					cols["coalesced_comment_ids"] = []string{comment}
				case "retry":
					cols["retry_of_task_id"] = dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": testRuntimeID, "status": "failed", "trigger_comment_id": comment})
				}
			}
			run := dbfx.Task(t, agent, cols)
			dbfx.Exec(t, `UPDATE agent_task_queue SET started_at = now() WHERE id = $1`, run)

			if tc.declare {
				rec := httptest.NewRecorder()
				req := withURLParam(newRequest("POST", "/api/issues/"+issue+"/wakeups/checkin", map[string]any{"note": "nothing changed"}), "id", issue)
				testHandler.CheckInIssueWakeup(rec, actAsRun(req, agent, run))
				want := http.StatusBadRequest
				if tc.silent {
					want = http.StatusNoContent
				}
				if rec.Code != want {
					t.Fatalf("check-in: %d %s, want %d", rec.Code, rec.Body.String(), want)
				}
			}
			out, _ := json.Marshal(protocol.TaskCompletedPayload{Output: "Nothing changed, so I am not commenting."})
			if _, err := testHandler.TaskService.CompleteTask(context.Background(), parseUUID(run), out, "", "", "", false, "", ""); err != nil {
				t.Fatal(err)
			}
			want := 1
			if tc.silent {
				want = 0
			}
			if n := dbfx.Count(t, `SELECT count(*) FROM comment WHERE source_task_id = $1`, run); n != want {
				t.Fatalf("comments = %d, want %d", n, want)
			}
		})
	}
}
