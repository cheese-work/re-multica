package service

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestWorkspaceStop(t *testing.T) {
	t.Run("refuses a named run", func(t *testing.T) {
		f := newAdmitFixture(t, "")
		ctx := t.Context()
		f.exec(t, `UPDATE workspace SET stopped = true WHERE id = $1`, f.workspaceID)
		var commentID string
		if err := f.pool.QueryRow(ctx, `INSERT INTO comment (issue_id, author_type, author_id, content, workspace_id)
			VALUES ($1, 'member', $2, 'please look', $3) RETURNING id`, f.issueID, f.userID, f.workspaceID).Scan(&commentID); err != nil {
			t.Fatal(err)
		}
		enqueue := func() error {
			_, err := f.svc.EnqueueTaskForMention(ctx, f.issue(t, f.issueID), util.MustParseUUID(f.agentID), util.MustParseUUID(commentID), OriginNamed)
			return err
		}
		if err := enqueue(); err == nil {
			t.Fatal("named run was admitted with Stop on")
		}
		f.exec(t, `UPDATE workspace SET stopped = false WHERE id = $1`, f.workspaceID)
		if err := enqueue(); err != nil {
			t.Fatalf("after Stop turned off: %v", err)
		}
	})

	t.Run("holds queued work", func(t *testing.T) {
		f := newAdmitFixture(t, "")
		ctx := t.Context()
		task, err := f.svc.EnqueueTaskForIssue(ctx, f.issue(t, f.issueID))
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE workspace SET stopped = true WHERE id = $1`, f.workspaceID)
		claim := db.ClaimAgentTaskParams{AgentID: task.AgentID, RuntimeID: task.RuntimeID, PrepareLeaseSecs: 60}
		if _, err := f.svc.Queries.ClaimAgentTask(ctx, claim); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("claim with Stop on = %v, want no rows", err)
		}
		f.exec(t, `UPDATE workspace SET stopped = false WHERE id = $1`, f.workspaceID)
		got, err := f.svc.Queries.ClaimAgentTask(ctx, claim)
		if err != nil || got.ID != task.ID {
			t.Fatalf("claim after Stop turned off: got %v, want %v, error %v", got.ID, task.ID, err)
		}
	})
}
