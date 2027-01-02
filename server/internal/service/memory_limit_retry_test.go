package service

import (
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestMemoryLimitIssueRetry(t *testing.T) {
	const raw = "claude exited with error: exit status 137\n" +
		"multica memory scope: multica-run-00000000-0000-4000-8000-000000000001.scope was killed (memory limit 1140850688 bytes)"
	for _, mode := range []string{"retry once", "published handoff", "delegated work"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := newAdmitFixture(t, "")
			parent := f.retryableTask(t, "running", f.issueID, nil)
			f.exec(t, "UPDATE agent_task_queue SET started_at = now() WHERE id = $1", parent.ID)
			switch mode {
			case "published handoff":
				if !f.svc.createAgentComment(ctx, parent.IssueID, parent.AgentID, "Work handed off", "comment", parent.TriggerCommentID, parent.ID) {
					t.Fatal("create handoff comment")
				}
			case "delegated work":
				child := f.retryableTask(t, "completed", f.issueID, nil)
				f.exec(t, "UPDATE agent_task_queue SET delegated_from_task_id = $1 WHERE id = $2", parent.ID, child.ID)
			}
			report := protocol.TaskFailRequest{Error: raw, FailureReason: "agent_error.process_failure"}
			failed, changed, err := f.svc.FailTaskWithTransition(ctx, parent.ID, report)
			if err != nil || !changed || failed.FailureReason.String != taskfailure.ReasonMemoryLimit.String() {
				t.Fatalf("fail report = %+v, changed=%v, error=%v", failed, changed, err)
			}
			if mode != "retry once" {
				if n := f.retries(t, parent.ID); n != 0 {
					t.Fatalf("handoff scheduled %d extra runs", n)
				}
				return
			}
			if _, changed, err = f.svc.FailTaskWithTransition(ctx, parent.ID, report); err != nil || changed {
				t.Fatalf("duplicate report changed=%v, error=%v", changed, err)
			}
			var retryID, note string
			var maxAttempts int
			if err := f.pool.QueryRow(ctx, "SELECT id, handoff_note, max_attempts FROM agent_task_queue WHERE retry_of_task_id = $1", parent.ID).Scan(&retryID, &note, &maxAttempts); err != nil {
				t.Fatal(err)
			}
			if maxAttempts != 2 || !strings.Contains(note, "one at a time") || f.retries(t, parent.ID) != 1 {
				t.Fatalf("unexpected retry budget or guidance: max=%d, note=%q", maxAttempts, note)
			}
			retry := util.MustParseUUID(retryID)
			f.exec(t, "UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1", retry)
			if _, changed, err = f.svc.FailTaskWithTransition(ctx, retry, report); err != nil || !changed {
				t.Fatalf("second kill changed=%v, error=%v", changed, err)
			}
			if n := f.retries(t, retry); n != 0 {
				t.Fatalf("second kill scheduled %d extra runs", n)
			}
			if n := f.count(t, "SELECT count(*) FROM comment WHERE source_task_id = $1 AND content LIKE '%Automatic retries stopped.%'", retry); n != 1 {
				t.Fatalf("second kill wrote %d issue notices", n)
			}
		})
	}
}
