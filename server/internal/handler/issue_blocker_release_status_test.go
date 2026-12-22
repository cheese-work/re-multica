package handler

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/dispatch"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// blockerReleaseStatus makes key a started status listed in the default
// workflow. releases is the stored releases_blockers value; nil keeps the
// column unset so the key decides.
func blockerReleaseStatus(t *testing.T, key string, releases *bool) {
	t.Helper()
	ctx := context.Background()
	var inserted bool
	if err := testPool.QueryRow(ctx, `
		INSERT INTO issue_status (workspace_id, key, name, description, category, color, position)
		VALUES ($1, $2, $2, '', 'started', '#888888', 50)
		ON CONFLICT DO NOTHING RETURNING true`, testWorkspaceID, key).Scan(&inserted); err != nil {
		t.Fatalf("status %s already exists in the test workspace: %v", key, err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM issue_status WHERE workspace_id = $1 AND key = $2`, testWorkspaceID, key)
	})
	if releases != nil {
		if _, err := testPool.Exec(ctx, `UPDATE issue_status SET releases_blockers = $3 WHERE workspace_id = $1 AND key = $2`, testWorkspaceID, key, *releases); err != nil {
			t.Fatal(err)
		}
	}
	listInTestDefault(t, key)
}

// RC-312: a blocker that enters merged, or any status marked
// releases_blockers, releases its dependents the way done does. Other started
// statuses keep them waiting.
func TestIssueBlockerReleasingStatusStartsDependent(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	yes := true
	cases := []struct {
		name     string
		key      string
		releases *bool
	}{
		{"merged by default", "merged", nil},
		{"custom status marked releasing", fmt.Sprintf("shipped_%d", time.Now().UnixNano()), &yes},
	}
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			blockerReleaseStatus(t, tc.key, tc.releases)
			prerequisite := blockerTestIssue(t, map[string]any{"status": "todo"})
			waiting := blockerTestIssue(t, map[string]any{"status": "todo", "blocked_by": []string{prerequisite.ID}, "assignee_type": "agent", "assignee_id": handlerTestAgentID(t)})
			tick := func() {
				t.Helper()
				if err := svc.TickWorkspaces(context.Background(), parseUUID(testWorkspaceID)); err != nil {
					t.Fatal(err)
				}
			}
			releases := func() int {
				return dbfx.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND context->>'wakeup_system'='blockers_done'", waiting.ID)
			}
			detail := func() IssueResponse {
				var out IssueResponse
				req := withURLParam(newRequest("GET", "/api/issues/"+waiting.ID, nil), "id", waiting.ID)
				testutil.Call(t, testHandler.GetIssue, req).Want(http.StatusOK).JSON(&out)
				return out
			}

			updateIssueForTest(t, prerequisite.ID, map[string]any{"status": "in_review"}).Want(http.StatusOK)
			tick()
			if n := releases(); n != 0 {
				t.Fatalf("blocker in in_review released the dependent: %d runs", n)
			}
			if got := detail(); got.BlockedCount != 1 {
				t.Fatalf("blocker in in_review: blocked_count = %d, want 1", got.BlockedCount)
			}

			updateIssueForTest(t, prerequisite.ID, map[string]any{"status": tc.key}).Want(http.StatusOK)
			tick()
			if n := releases(); n != 1 {
				t.Fatalf("blocker in %s released the dependent %d times, want 1", tc.key, n)
			}
			got := detail()
			if got.BlockedCount != 0 || len(got.BlockedBy) != 1 || !got.BlockedBy[0].Closed {
				t.Fatalf("blocker in %s still counts as open: %+v", tc.key, got.BlockedBy)
			}
		})
	}
}

// Setting releases_blockers to false opts merged out of the default.
func TestIssueBlockerMergedOptOutKeepsDependentWaiting(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	no := false
	blockerReleaseStatus(t, "merged", &no)
	prerequisite := blockerTestIssue(t, map[string]any{"status": "todo"})
	waiting := blockerTestIssue(t, map[string]any{"status": "todo", "blocked_by": []string{prerequisite.ID}, "assignee_type": "agent", "assignee_id": handlerTestAgentID(t)})
	updateIssueForTest(t, prerequisite.ID, map[string]any{"status": "merged"}).Want(http.StatusOK)
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	if err := svc.TickWorkspaces(context.Background(), parseUUID(testWorkspaceID)); err != nil {
		t.Fatal(err)
	}
	if n := dbfx.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", waiting.ID); n != 0 {
		t.Fatalf("opted-out merged released the dependent: %d runs", n)
	}
}

// RC-312: while any blocker is open, the run the dependent's write could have
// started is declined with open_blockers, not dropped silently. Merging the
// last blocker then fires blockers_done exactly once.
func TestIssueBlockerOpenBlockersDeclineUntilLastBlockerMerges(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	const openBlockers = dispatch.ReasonCode("open_blockers")
	ctx := context.Background()
	blockerReleaseStatus(t, "merged", nil)
	agent := handlerTestAgentID(t)
	first := blockerTestIssue(t, map[string]any{"status": "todo"})
	last := blockerTestIssue(t, map[string]any{"status": "todo"})
	waiting := blockerTestIssue(t, map[string]any{"status": "todo", "blocked_by": []string{first.ID, last.ID}, "assignee_type": "agent", "assignee_id": agent})
	wantRunOutcome(t, waiting.RunOutcome, "agent", agent, DispatchDeferred, openBlockers)

	declineReason := func() dispatch.ReasonCode {
		t.Helper()
		issue, err := testHandler.Queries.GetIssue(ctx, parseUUID(waiting.ID))
		if err != nil {
			t.Fatal(err)
		}
		trigger, ok := testHandler.IssueService.WillEnqueueRun(ctx, service.IssueTriggerInput{Issue: issue, AssigneeChanged: true}, service.IssueTriggerProbe{})
		if ok {
			t.Fatalf("blocked issue would start a run: %+v", trigger)
		}
		return trigger.DeclineReason
	}
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	tick := func() {
		t.Helper()
		if err := svc.TickWorkspaces(ctx, parseUUID(testWorkspaceID)); err != nil {
			t.Fatal(err)
		}
	}
	releases := func() int {
		return dbfx.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND context->>'wakeup_system'='blockers_done'", waiting.ID)
	}

	if got := declineReason(); got != openBlockers {
		t.Fatalf("DeclineReason with two open blockers = %q, want %q", got, openBlockers)
	}
	updateIssueForTest(t, first.ID, map[string]any{"status": "merged"}).Want(http.StatusOK)
	tick()
	if got := declineReason(); got != openBlockers {
		t.Fatalf("DeclineReason with one open blocker = %q, want %q", got, openBlockers)
	}
	if n := releases(); n != 0 {
		t.Fatalf("released with a blocker still open: %d runs", n)
	}

	updateIssueForTest(t, last.ID, map[string]any{"status": "merged"}).Want(http.StatusOK)
	tick()
	tick()
	if n := releases(); n != 1 {
		t.Fatalf("merging the last blocker fired blockers_done %d times, want 1", n)
	}
}
