package service

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/dispatch"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestProviderRefusalStopsIssueRerun(t *testing.T) {
	for _, marker := range []string{"code: cyber_policy", taskfailure.ClaudeModelRefusalMarker} {
		t.Run(marker, func(t *testing.T) {
			f, _, issueID, agent := wakeFixture(t)
			f.Cleanup(t, "DELETE FROM issue_provider_refusal WHERE issue_id=$1", issueID)
			ctx := t.Context()
			f.Exec(t, "UPDATE issue SET assignee_id=$2, assignee_type='agent' WHERE id=$1", issueID, agent)
			runID := wakeWaitingRun(t, f, issueID, agent, f.UserID)
			f.Exec(t, "UPDATE agent_task_queue SET status='running', started_at=now() WHERE id=$1", runID)
			s := f.svc.TaskSvc
			if _, err := s.FailTask(ctx, parseTestUUID(t, runID), marker, "", "", "", taskfailure.ReasonAgentProviderNetwork.String(), false, "", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := s.RerunIssue(ctx, issueID, pgtype.UUID{}, pgtype.UUID{}, parseTestUUID(t, f.UserID), true, nil); !errors.Is(err, ErrProviderPolicyReplay) {
				t.Fatalf("issue rerun after refusal = %v, want provider policy refusal", err)
			}
			if n := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE parent_task_id=$1", runID); n != 0 {
				t.Fatalf("refusal spawned %d automatic retries", n)
			}
			issue, err := f.q.GetIssue(ctx, issueID)
			if err != nil {
				t.Fatal(err)
			}
			taskID := parseTestUUID(t, runID)
			old := wakeWaitingRun(t, f, issueID, agent, f.UserID)
			f.Exec(t, "UPDATE agent_task_queue SET status='dispatched', dispatched_at=now() WHERE id=$1", old)
			if _, err := s.StartTask(ctx, parseTestUUID(t, old)); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("pre-existing claim started while held: %v", err)
			}
			otherAgent := f.privateAgentOwnedBy(t, f.UserID, "different agent")
			if _, err := s.EnqueueTaskForMention(ctx, issue, parseTestUUID(t, otherAgent), pgtype.UUID{}, OriginDerived); err == nil {
				t.Fatal("agent mention enqueued on a held issue")
			} else if reason, _ := AdmissionReason(err); reason != dispatch.ReasonProviderSafetyHold {
				t.Fatalf("agent mention declined for another reason: %v", err)
			}
			otherID := parseTestUUID(t, f.Issue(t, "Unrelated", testutil.Cols{"assignee_id": agent, "assignee_type": "agent"}))
			if _, err := s.RerunIssue(ctx, otherID, pgtype.UUID{}, pgtype.UUID{}, parseTestUUID(t, f.UserID), true, nil); err != nil {
				t.Fatalf("unrelated issue rerun: %v", err)
			}
			n, err := f.q.ReleaseIssueProviderRefusal(ctx, db.ReleaseIssueProviderRefusalParams{IssueID: issueID, TaskID: taskID})
			if err != nil || n != 1 {
				t.Fatalf("release: rows=%d, err=%v", n, err)
			}
			if _, err := f.q.GetIssueProviderRefusal(ctx, issueID); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("release left an active hold: %v", err)
			}
			if _, err := s.StartTask(ctx, parseTestUUID(t, old)); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("pre-existing claim started after release: %v", err)
			}
			if _, err := s.RerunIssue(ctx, issueID, taskID, pgtype.UUID{}, parseTestUUID(t, f.UserID), true, nil); !errors.Is(err, ErrProviderPolicyReplay) {
				t.Fatalf("refused source rerun after release = %v, want provider policy refusal", err)
			}
			if _, err := s.RerunIssue(ctx, issueID, pgtype.UUID{}, pgtype.UUID{}, parseTestUUID(t, f.UserID), true, nil); err != nil {
				t.Fatalf("new issue run after release: %v", err)
			}
		})
	}
}

func TestProviderRefusalOwnerAlert(t *testing.T) {
	for _, tc := range []struct {
		name, settings string
		threshold      int
	}{
		{"default", "{}", 3},
		{"workspace setting", `{"dispatch":{"provider_refusal_alert_count":2}}`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _, _, agent := wakeFixture(t)
			worker, err := f.q.GetAgent(t.Context(), parseTestUUID(t, agent))
			if err != nil {
				t.Fatal(err)
			}
			f.Exec(t, "UPDATE workspace SET settings=$2::jsonb WHERE id=$1", f.WorkspaceID, tc.settings)
			f.Cleanup(t, "DELETE FROM inbox_item WHERE workspace_id=$1", f.WorkspaceID)
			f.Task(t, agent, testutil.Cols{
				"status": "failed", "started_at": testutil.Raw("now()-interval '26 hours'"),
				"completed_at":   testutil.Raw("now()-interval '25 hours'"),
				"failure_reason": taskfailure.ReasonAgentProviderContentFilter.String(),
				"error":          taskfailure.ClaudeModelRefusalMarker,
			})
			for i := 1; i <= tc.threshold+1; i++ {
				taskID := f.Task(t, agent, testutil.Cols{"status": "running", "started_at": testutil.Raw("now()"), "runtime_id": worker.RuntimeID})
				for range 2 {
					if _, err := f.svc.TaskSvc.FailTask(t.Context(), parseTestUUID(t, taskID), taskfailure.ClaudeModelRefusalMarker, "", "", "", "", false, "", ""); err != nil {
						t.Fatal(err)
					}
				}
				want := 0
				if i >= tc.threshold {
					want = 1
				}
				if n := f.Count(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2 AND details ? 'provider_safety_refusal'", f.WorkspaceID, f.UserID); n != want {
					t.Fatalf("after %d refusal(s), owner alerts = %d, want %d", i, n, want)
				}
			}
		})
	}
}
