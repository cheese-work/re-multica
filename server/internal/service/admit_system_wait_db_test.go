package service

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/dispatch"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// systemWait is a parent whose platform rule is waiting for its last sub-issue
// or blocker to close, in a workspace with the given settings.dispatch.
type systemWait struct {
	waitCase
	rule      pgtype.UUID
	other     string // the sub-issue or blocker the parent waits on
	blockedBy bool
}

func newSystemWait(t *testing.T, rule, policy string) systemWait {
	t.Helper()
	c := systemWait{waitCase: newWaitCase(t, policy), blockedBy: rule == SystemRuleBlockersDone}
	ctx := context.Background()
	c.Exec(t, `UPDATE issue SET assignee_type = 'agent', assignee_id = $2 WHERE id = $1`, c.issue, c.agent)
	if c.blockedBy {
		c.other = c.Issue(t, "blocker")
		if err := AddIssueBlocker(ctx, c.q, parseTestUUID(t, c.WorkspaceID), c.issue, parseTestUUID(t, c.other), "member", parseTestUUID(t, c.UserID)); err != nil {
			t.Fatal(err)
		}
		c.Cleanup(t, `DELETE FROM issue_blocker WHERE issue_id = $1`, c.issue)
	} else {
		c.other = c.Issue(t, "child", testutil.Cols{"parent_issue_id": util.UUIDToString(c.issue)})
		c.process(t)
	}
	w, err := c.q.GetSystemWakeup(ctx, db.GetSystemWakeupParams{IssueID: c.issue, SystemRule: systemRuleText(rule)})
	if err != nil {
		t.Fatal(err)
	}
	c.rule = w.ID
	return c
}

func (c systemWait) process(t *testing.T) {
	t.Helper()
	if err := c.s.ProcessChildEvents(context.Background(), c.issue); err != nil {
		t.Fatal(err)
	}
}

// setOther closes or reopens what the parent waits on, then runs three
// scheduler passes.
func (c systemWait) setOther(t *testing.T, status string) {
	t.Helper()
	c.Exec(t, `UPDATE issue SET status = $2 WHERE id = $1`, c.other, status)
	if !c.blockedBy {
		c.process(t)
	}
	for range 3 {
		c.pass(t)
	}
}

// lift replaces settings.dispatch the way a settings write does ("" removes it).
func (c systemWait) lift(t *testing.T, policy string) {
	t.Helper()
	if policy == "" {
		c.Exec(t, `UPDATE workspace SET settings = settings - 'dispatch' WHERE id = $1`, c.WorkspaceID)
	} else {
		c.policy(t, policy)
	}
	c.pass(t)
	c.pass(t)
}

func (c systemWait) waited(t *testing.T, reason dispatch.ReasonCode) int {
	t.Helper()
	return c.Count(t, `SELECT count(*) FROM activity_log WHERE issue_id = $1 AND details->>'reason' = $2`, c.issue, string(reason))
}

// A platform signal fires only once, so a pause or a full WIP cap keeps it: it
// runs once when the decline lifts, and counts as one decline until then.
func TestRunAdmissionKeepsSystemSignals(t *testing.T) {
	const paused = `{"paused": true}`
	for _, rule := range []string{SystemRuleChildDone, SystemRuleBlockersDone} {
		for _, tc := range []struct {
			name, policy, lifted string
			reason               dispatch.ReasonCode
		}{
			// Resume in the app and CLI deletes the pause keys.
			{"resume", paused, `{}`, dispatch.ReasonDispatchPaused},
			{"dispatch removed", paused, "", dispatch.ReasonDispatchPaused},
			{"pause expires", `{"paused": true, "paused_until": "2999-01-01T00:00:00Z"}`, `{"paused": true, "paused_until": "2000-01-01T00:00:00Z"}`, dispatch.ReasonDispatchPaused},
			{"WIP full", `{"wip_cap": 1}`, `{"wip_cap": 2}`, dispatch.ReasonWIPFull},
		} {
			t.Run(rule+"/"+tc.name, func(t *testing.T) {
				c := newSystemWait(t, rule, tc.policy)
				if tc.reason == dispatch.ReasonWIPFull {
					c.Issue(t, "busy", testutil.Cols{"status": "in_progress", "assignee_type": "agent", "assignee_id": c.agent})
				}
				before := declines(tc.reason)
				c.setOther(t, "done")
				if n := wakeRuns(t, c.principalFixture, c.rule); n != 0 {
					t.Fatalf("declined signal started %d runs", n)
				}
				if got := declines(tc.reason) - before; got != 1 {
					t.Fatalf("declines counted = %v, want 1", got)
				}
				if n := c.waited(t, tc.reason); n != 1 {
					t.Fatalf("timeline entries saying why = %d, want 1", n)
				}
				pending, err := c.s.pendingInputs(context.Background(), []pgtype.UUID{parseTestUUID(t, c.WorkspaceID)}, 100)
				if err != nil || pending.Held == 0 || pending.OldestReady.Valid {
					t.Fatalf("pending inputs = %+v, %v; want held and no backlog", pending, err)
				}

				c.lift(t, tc.lifted)
				if n := wakeRuns(t, c.principalFixture, c.rule); n != 1 {
					t.Fatalf("signal started %d runs after the decline lifted, want 1", n)
				}
				if n := c.Count(t, `SELECT count(*) FROM issue_wakeup WHERE id = $1 AND last_error IS NULL`, c.rule); n != 1 {
					t.Fatal("rule still says it waits")
				}
			})
		}

		t.Run(rule+"/undone during the pause", func(t *testing.T) {
			c := newSystemWait(t, rule, paused)
			c.setOther(t, "done")
			c.setOther(t, "todo")
			c.lift(t, `{}`)
			if n := wakeRuns(t, c.principalFixture, c.rule); n != 0 {
				t.Fatalf("withdrawn signal started %d runs", n)
			}
		})
	}
}

func TestProviderSafetyHoldKeepsSystemSignals(t *testing.T) {
	for _, rule := range []string{SystemRuleChildDone, SystemRuleBlockersDone} {
		t.Run(rule, func(t *testing.T) {
			c := newSystemWait(t, rule, `{}`)
			c.Cleanup(t, "DELETE FROM issue_provider_refusal WHERE issue_id=$1", c.issue)
			run := wakeWaitingRun(t, c.principalFixture, c.issue, c.agent, c.UserID)
			wakeStart(t, c.principalFixture, run)
			taskID := parseTestUUID(t, run)
			if _, err := c.s.Tasks.FailTask(t.Context(), taskID, taskfailure.ClaudeModelRefusalMarker, "", "", "", "", false, "", ""); err != nil {
				t.Fatal(err)
			}

			c.setOther(t, "done")
			if n := wakeRuns(t, c.principalFixture, c.rule); n != 0 {
				t.Fatalf("held signal queued %d runs", n)
			}
			if n := c.waited(t, dispatch.ReasonProviderSafetyHold); n != 1 {
				t.Fatalf("hold timeline entries = %d, want 1", n)
			}

			n, err := c.q.ReleaseIssueProviderRefusal(t.Context(), db.ReleaseIssueProviderRefusalParams{IssueID: c.issue, TaskID: taskID})
			if err != nil || n != 1 {
				t.Fatalf("release: rows=%d, err=%v", n, err)
			}
			c.pass(t)
			c.pass(t)
			if n := wakeRuns(t, c.principalFixture, c.rule); n != 1 {
				t.Fatalf("signal queued %d runs after release, want 1", n)
			}
		})
	}
}
