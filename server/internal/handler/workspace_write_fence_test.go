package handler

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TestWorkspaceWriteFence_QueuedWriteWritesNothingAfterTeardown runs one
// write of each statement shape behind a workspace teardown: it parks on the
// workspace row, the teardown deletes the workspace and commits, and the write
// must then add no row. A write that came back with 23503 would mean the
// legacy foreign key refused it, not the fence, and the row would land once
// the key is gone.
func TestWorkspaceWriteFence_QueuedWriteWritesNothingAfterTeardown(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	user := parseUUID(testUserID)
	cases := []struct {
		name  string
		write func(ctx context.Context, q *db.Queries, ws, issue pgtype.UUID) error
	}{
		{"plain insert (CreateIssue)", func(ctx context.Context, q *db.Queries, ws, _ pgtype.UUID) error {
			_, err := q.CreateIssue(ctx, db.CreateIssueParams{
				WorkspaceID: ws, Title: "late issue", Status: "todo", Priority: "none",
				CreatorType: "member", CreatorID: user, Number: 2,
			})
			return err
		}},
		{"upsert (UpsertNotificationPreference)", func(ctx context.Context, q *db.Queries, ws, _ pgtype.UUID) error {
			_, err := q.UpsertNotificationPreference(ctx, db.UpsertNotificationPreferenceParams{
				WorkspaceID: ws, UserID: user, Preferences: []byte(`{}`),
			})
			return err
		}},
		{"insert in a CTE (AddIssueReaction)", func(ctx context.Context, q *db.Queries, ws, issue pgtype.UUID) error {
			_, err := q.AddIssueReaction(ctx, db.AddIssueReactionParams{
				IssueID: issue, WorkspaceID: ws, ActorType: "member", ActorID: user, Emoji: "+1",
			})
			return err
		}},
		{"fence beside other conditions (CreateInboxItem)", func(ctx context.Context, q *db.Queries, ws, issue pgtype.UUID) error {
			_, err := q.CreateInboxItem(ctx, db.CreateInboxItemParams{
				WorkspaceID: ws, RecipientType: "member", RecipientID: user,
				Type: "mentioned", Severity: "info", IssueID: issue, Title: "late inbox",
				Details: []byte(`{}`),
			})
			return err
		}},
		{"audit row (CreateActivity)", func(ctx context.Context, q *db.Queries, ws, issue pgtype.UUID) error {
			_, err := q.CreateActivity(ctx, db.CreateActivityParams{
				WorkspaceID: ws, IssueID: issue, Action: "created", Details: []byte(`{}`),
			})
			return err
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ws, issue := newFencedWorkspace(t, "write-fence-"+strconv.Itoa(i))
			err := raceWriteAgainstTeardown(t, ws, func(ctx context.Context, q *db.Queries) error {
				return tc.write(ctx, q, ws, issue)
			})
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23503" {
				t.Fatalf("the write was refused by a foreign key, not by the workspace fence: %v", err)
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("write error = %v, want pgx.ErrNoRows from the fence", err)
			}
		})
	}

	// Feedback outlives its workspace: the late write is kept, detached, the
	// way teardown leaves feedback written before it.
	t.Run("feedback is kept without the workspace", func(t *testing.T) {
		ws, _ := newFencedWorkspace(t, "write-fence-feedback")
		var feedbackID pgtype.UUID
		err := raceWriteAgainstTeardown(t, ws, func(ctx context.Context, q *db.Queries) error {
			fb, err := q.CreateFeedback(ctx, db.CreateFeedbackParams{
				UserID: user, Message: "late feedback", Metadata: []byte(`{}`), WorkspaceID: ws,
			})
			feedbackID = fb.ID
			return err
		})
		if err != nil {
			t.Fatalf("feedback write failed: %v", err)
		}
		t.Cleanup(func() {
			_, _ = testPool.Exec(context.Background(), `DELETE FROM feedback WHERE id = $1`, feedbackID)
		})
		var detached bool
		if err := testPool.QueryRow(context.Background(),
			`SELECT workspace_id IS NULL FROM feedback WHERE id = $1`, feedbackID).Scan(&detached); err != nil {
			t.Fatal(err)
		}
		if !detached {
			t.Fatal("feedback written after the teardown still names the deleted workspace")
		}
	})
}

// newFencedWorkspace creates a workspace with the test user as owner and one
// issue in it.
func newFencedWorkspace(t *testing.T, slug string) (ws, issue pgtype.UUID) {
	t.Helper()
	ctx := context.Background()
	_, _ = testPool.Exec(ctx, testutil.DeleteWorkspaceBySlug, slug)
	wsID := dbfx.Workspace(t, "Write fence "+slug, slug)
	dbfx.Exec(t, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, wsID, testUserID)
	var issueID string
	dbfx.QueryRow(t, `
INSERT INTO issue (workspace_id, title, creator_type, creator_id, number)
VALUES ($1, 'fenced', 'member', $2, 1) RETURNING id`, wsID, testUserID).Scan(&issueID)
	return parseUUID(wsID), parseUUID(issueID)
}

// raceWriteAgainstTeardown holds the workspace row the way teardown does, runs
// write on its own connection until it parks on that lock, then deletes the
// workspace, commits and returns the write's result.
func raceWriteAgainstTeardown(t *testing.T, ws pgtype.UUID, write func(context.Context, *db.Queries) error) error {
	t.Helper()
	ctx := context.Background()
	teardown, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer teardown.Rollback(ctx)
	if _, err := db.New(teardown).LockWorkspaceForDelete(ctx, ws); err != nil {
		t.Fatalf("lock workspace: %v", err)
	}

	conn, err := testPool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var pid int32
	if err := conn.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- write(ctx, db.New(conn)) }()

	waitForBlockedWriter(t, ctx, pid)
	if _, err := teardown.Exec(ctx, testutil.DeleteWorkspaceByID, ws); err != nil {
		t.Fatalf("delete workspace: %v", err)
	}
	if err := teardown.Commit(ctx); err != nil {
		t.Fatalf("commit teardown: %v", err)
	}
	select {
	case err := <-result:
		return err
	case <-time.After(time.Minute):
		t.Fatal("the write never returned after the teardown committed")
		return nil
	}
}
