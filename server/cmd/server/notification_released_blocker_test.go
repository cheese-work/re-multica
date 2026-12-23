package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// RC-312: a blocker in a status that releases blockers no longer holds its
// dependent, so its own running task is not the dependent's active work, the
// same as a done blocker. An open blocker's task still counts.
func TestIssueHasActiveWorkSkipsReleasedBlockers(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	fx := newTurnSettlementFixture(t)
	releasing := fmt.Sprintf("released_%d", time.Now().UnixNano())
	if _, err := testPool.Exec(context.Background(), `
		INSERT INTO issue_status (workspace_id, key, name, description, category, color, position, releases_blockers)
		VALUES ($1, $2, 'Released', '', 'started', '#888888', 60, true)`, testWorkspaceID, releasing); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM issue_status WHERE workspace_id = $1 AND key = $2`, testWorkspaceID, releasing)
	})
	for _, tc := range []struct {
		status string
		active bool
	}{
		{"in_progress", true},
		{releasing, false},
		{"done", false},
	} {
		t.Run(tc.status, func(t *testing.T) {
			blockedID := fx.f.Issue(t, "released blocker: blocked")
			blockerID := fx.f.Issue(t, "released blocker: blocker", testutil.Cols{"status": "in_progress"})
			fx.f.InsertNoID(t, "issue_blocker", testutil.Cols{
				"workspace_id": testWorkspaceID, "issue_id": blockedID, "blocker_issue_id": blockerID,
				"created_by_type": "member", "created_by_id": testUserID,
			}, "issue_id = $1 AND blocker_issue_id = $2", blockedID, blockerID)
			// The edge arms blockers_done while the blocker is open; the
			// status move then leaves that rule enabled.
			fx.f.Cleanup(t, `DELETE FROM issue_wakeup WHERE issue_id = $1`, blockedID)
			if _, err := testPool.Exec(context.Background(), `UPDATE issue SET status = $2 WHERE id = $1`, blockerID, tc.status); err != nil {
				t.Fatal(err)
			}
			fx.f.Task(t, fx.workerA, testutil.Cols{"issue_id": blockerID, "status": "running", "runtime_id": fx.onlineRuntime})

			active, err := issueHasActiveWork(t.Context(), testPool, db.IssueHasActiveWorkParams{IssueID: parseUUID(blockedID)})
			if err != nil {
				t.Fatalf("issueHasActiveWork: %v", err)
			}
			if active != tc.active {
				t.Fatalf("blocker in %s: active = %v, want %v", tc.status, active, tc.active)
			}
		})
	}
}
