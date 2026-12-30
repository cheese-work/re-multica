package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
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

func TestWorkspaceStopClaimAndChannelIssueCreate(t *testing.T) {
	f := newAdmitFixture(t, "")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	task, err := f.svc.EnqueueTaskForIssue(ctx, f.issue(t, f.issueID))
	if err != nil {
		t.Fatal(err)
	}
	claimTx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer claimTx.Rollback(context.Background())
	q := f.svc.Queries.WithTx(claimTx)
	if _, err := q.GetAgentForClaimUpdate(ctx, task.AgentID); err != nil {
		t.Fatal(err)
	}
	var claimXID string
	if err := claimTx.QueryRow(ctx, "SELECT pg_current_xact_id()::xid::text").Scan(&claimXID); err != nil {
		t.Fatal(err)
	}

	issues := &IssueService{Queries: f.svc.Queries, TxStarter: f.pool, TaskService: f.svc, Bus: f.svc.Bus}
	create := func(title string) (IssueCreateResult, error) {
		return issues.Create(ctx, IssueCreateParams{
			WorkspaceID: util.MustParseUUID(f.workspaceID), Title: title,
			Status: "todo", Priority: "medium", CreatorType: "member", CreatorID: util.MustParseUUID(f.userID),
			AssigneeType: pgtype.Text{String: "agent", Valid: true}, AssigneeID: task.AgentID,
		}, IssueCreateOpts{AssignedAgentRunFireAt: time.Now().Add(time.Minute)})
	}
	done := make(chan error, 1)
	go func() {
		result, err := create("Channel follow-up")
		if err == nil && !result.AssignedTaskID.Valid {
			err = errors.New("channel issue has no deferred task")
		}
		done <- err
	}()

	// The issue create has incremented the workspace counter before it
	// reaches the claim transaction's agent lock to insert the deferred run.
	for f.rowWaiters(t, claimXID) == 0 {
		select {
		case err := <-done:
			t.Fatalf("issue creation finished before reaching the agent lock: %v", err)
		case <-ctx.Done():
			t.Fatal("issue creation never reached the agent lock")
		case <-time.After(10 * time.Millisecond):
		}
	}
	got, claimErr := q.ClaimAgentTask(ctx, db.ClaimAgentTaskParams{
		AgentID: task.AgentID, RuntimeID: task.RuntimeID, PrepareLeaseSecs: 60,
	})
	if claimErr == nil {
		claimErr = claimTx.Commit(ctx)
	} else {
		_ = claimTx.Rollback(context.Background())
	}
	if createErr := <-done; createErr != nil {
		t.Errorf("channel issue create: %v", createErr)
	}
	if claimErr != nil || got.ID != task.ID {
		t.Fatalf("claim got %v, want %v: %v", got.ID, task.ID, claimErr)
	}

	if _, err := f.svc.Queries.SetWorkspaceStop(ctx, db.SetWorkspaceStopParams{
		ID: util.MustParseUUID(f.workspaceID), Stopped: true,
	}); err != nil {
		t.Fatal(err)
	}
	result, err := create("Channel issue during Stop")
	if err != nil || !result.Issue.ID.Valid || result.AssignedTaskID.Valid {
		t.Fatalf("Stop on: want an issue without a task, got issue %v task %v: %v",
			result.Issue.ID, result.AssignedTaskID, err)
	}
}

func TestWorkspaceStopClaimReadsCommittedToggle(t *testing.T) {
	f := newAdmitFixture(t, "")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	task, err := f.svc.EnqueueTaskForIssue(ctx, f.issue(t, f.issueID))
	if err != nil {
		t.Fatal(err)
	}
	stopTx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stopTx.Rollback(context.Background())
	if _, err := f.svc.Queries.WithTx(stopTx).SetWorkspaceStop(ctx, db.SetWorkspaceStopParams{
		ID: util.MustParseUUID(f.workspaceID), Stopped: true,
	}); err != nil {
		t.Fatal(err)
	}
	var stopPID int
	if err := stopTx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&stopPID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.svc.Queries.ClaimAgentTask(ctx, db.ClaimAgentTaskParams{
			AgentID: task.AgentID, RuntimeID: task.RuntimeID, PrepareLeaseSecs: 60,
		})
		done <- err
	}()
	for f.count(t, `SELECT count(*) FROM pg_stat_activity
		WHERE wait_event = 'advisory' AND $1::int = ANY(pg_blocking_pids(pid))`, stopPID) == 0 {
		select {
		case err := <-done:
			t.Fatalf("claim finished before Stop committed: %v", err)
		case <-ctx.Done():
			t.Fatal("claim never waited on the Stop lock")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := stopTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("claim after concurrent Stop committed: %v, want no rows", err)
	}
}
