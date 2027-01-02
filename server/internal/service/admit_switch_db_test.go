package service

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/multica-ai/multica/server/internal/dispatch"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// Each admission rule has its own setting, and a missing setting is off
// (RC-329). One set of facts triggers exactly one rule.
func TestAdmitEachSettingStartsOnlyItsOwnRule(t *testing.T) {
	facts := map[dispatch.ReasonCode]AdmitFacts{
		dispatch.ReasonDispatchPaused: {},
		dispatch.ReasonUnchanged:      {ClockWakeup: true, InputUnchanged: true},
		dispatch.ReasonHeadAnswered:   {ReviewRequest: true, HeadAnswered: true},
		dispatch.ReasonRunCap:         {Runs7d: 99},
		dispatch.ReasonWIPFull:        {Unstarted: true, OwnerStarted: 99},
	}
	for _, tc := range []struct {
		policy string
		rule   dispatch.ReasonCode
	}{
		{`{}`, ""},
		{`{"paused": true}`, dispatch.ReasonDispatchPaused},
		{`{"unchanged": true}`, dispatch.ReasonUnchanged},
		{`{"head_answered": true}`, dispatch.ReasonHeadAnswered},
		{`{"run_cap_7d": 1}`, dispatch.ReasonRunCap},
		{`{"wip_cap": 1}`, dispatch.ReasonWIPFull},
	} {
		t.Run(tc.policy, func(t *testing.T) {
			p, err := ParseDispatchPolicy([]byte(`{"dispatch":` + tc.policy + `}`))
			if err != nil {
				t.Fatal(err)
			}
			for trigger, f := range facts {
				f.Policy, f.Now = p, time.Now()
				want := dispatch.ReasonCode("")
				// The pause refuses every derived run, whatever its facts.
				if trigger == tc.rule || tc.rule == dispatch.ReasonDispatchPaused {
					want = tc.rule
				}
				if got := Admit(f); got != want {
					t.Errorf("facts for %s: Admit() = %q, want %q", trigger, got, want)
				}
			}
		})
	}
}

// waitCase is a one-time wait on a todo issue in a workspace of its own.
type waitCase struct {
	principalFixture
	s     *IssueWakeupService
	issue pgtype.UUID
	agent string
}

func newWaitCase(t *testing.T, policy string) waitCase {
	t.Helper()
	f, s, issue, agent := conditionFixture(t)
	c := waitCase{principalFixture: f, s: s, issue: issue, agent: agent}
	c.Exec(t, `UPDATE issue SET status = 'todo' WHERE id = $1`, issue)
	c.policy(t, policy)
	return c
}

func (c waitCase) policy(t *testing.T, policy string) {
	t.Helper()
	c.Exec(t, `UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'), '{dispatch}', $2::jsonb) WHERE id = $1`, c.WorkspaceID, policy)
}

// wait creates a rule of the given kind and makes its moment arrive.
func (c waitCase) wait(t *testing.T, kind string) pgtype.UUID {
	t.Helper()
	in := WakeupInput{AgentID: c.agent, Kind: "event", EventTypes: []string{"comment.created"}, Instruction: "Check"}
	switch kind {
	case "at":
		at := time.Now().Add(time.Hour)
		in = WakeupInput{AgentID: c.agent, Kind: "at", At: &at, Instruction: "Check"}
	case "timeout":
		in.EventTypes, in.ExpiresInSeconds, in.OnTimeout = []string{"issue.status_changed"}, 3600, "wake"
	}
	id := wakeCreate(t, c.principalFixture, c.s, c.issue, in).ID
	switch kind {
	case "at":
		c.Exec(t, `UPDATE issue_wakeup SET next_fire_at = now() - interval '1 second' WHERE id = $1`, id)
	case "timeout":
		c.Exec(t, `UPDATE issue_wakeup SET expires_at = now() - interval '1 second' WHERE id = $1`, id)
	case "event":
		c.Comment(t, util.UUIDToString(c.issue), "the awaited input")
	}
	return id
}

// pass is one scheduler pass, so a kept wait must be picked up by the scan.
func (c waitCase) pass(t *testing.T) {
	t.Helper()
	if err := c.s.TickWorkspaces(context.Background(), parseTestUUID(t, c.WorkspaceID)); err != nil {
		t.Fatal(err)
	}
}

func declines(reason dispatch.ReasonCode) float64 {
	return promtest.ToFloat64(obsmetrics.RunAdmissionDeclined.WithLabelValues(string(reason)))
}

// A declined one-time wait stays, is asked again by later passes, and fires once
// when its rule no longer declines. The retries count as one decline.
func TestRunAdmissionKeepsOneTimeWaits(t *testing.T) {
	for _, tc := range []struct {
		name, kind, policy, lifted string
		reason                     dispatch.ReasonCode
	}{
		{"timer, pause ends", "at", `{"paused": true, "paused_until": "2999-01-01T00:00:00Z"}`, `{"paused": true, "paused_until": "2000-01-01T00:00:00Z"}`, dispatch.ReasonDispatchPaused},
		{"timeout, pause ends", "timeout", `{"paused": true}`, `{}`, dispatch.ReasonDispatchPaused},
		{"one-time event, pause ends", "event", `{"paused": true}`, `{}`, dispatch.ReasonDispatchPaused},
		{"timer, WIP full", "at", `{"wip_cap": 1}`, `{"wip_cap": 2}`, dispatch.ReasonWIPFull},
		{"timeout, WIP full", "timeout", `{"wip_cap": 1}`, `{"wip_cap": 2}`, dispatch.ReasonWIPFull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newWaitCase(t, tc.policy)
			if tc.reason == dispatch.ReasonWIPFull {
				c.Issue(t, "busy", testutil.Cols{"status": "in_progress", "assignee_type": "agent", "assignee_id": c.agent})
			}
			before := declines(tc.reason)
			id := c.wait(t, tc.kind)
			for range 3 {
				c.pass(t)
			}
			if n := wakeRuns(t, c.principalFixture, id); n != 0 {
				t.Fatalf("declined wait started %d runs", n)
			}
			if n := c.Count(t, `SELECT count(*) FROM issue_wakeup WHERE id = $1 AND enabled AND timed_out_at IS NULL AND last_error LIKE '%' || $2 || '%'`, id, string(tc.reason)); n != 1 {
				t.Fatal("declined wait ended, or does not say why it waits")
			}
			if got := declines(tc.reason) - before; got != 1 {
				t.Fatalf("declines counted = %v, want 1", got)
			}
			pending, err := c.s.pendingInputs(context.Background(), []pgtype.UUID{parseTestUUID(t, c.WorkspaceID)}, 100)
			if err != nil || pending.Held != 1 || pending.OldestReady.Valid {
				t.Fatalf("pending inputs = %+v, %v; want one held and no backlog", pending, err)
			}

			c.policy(t, tc.lifted)
			c.pass(t)
			c.pass(t)
			if n := wakeRuns(t, c.principalFixture, id); n != 1 {
				t.Fatalf("wait started %d runs after the decline was lifted, want 1", n)
			}
			if n := c.Count(t, `SELECT count(*) FROM issue_wakeup WHERE id = $1 AND NOT enabled AND last_error IS NULL`, id); n != 1 {
				t.Fatal("fired one-time wait did not end cleanly")
			}
		})
	}
}

// A person's "wake now" passes although a kept input sits beside it.
func TestRunAdmissionWakeNowRunsAKeptWait(t *testing.T) {
	c := newWaitCase(t, `{"paused": true}`)
	id := c.wait(t, "at")
	c.pass(t)
	if err := c.s.Trigger(context.Background(), c.issue, id, parseTestUUID(t, c.UserID), pgtype.UUID{}); err != nil {
		t.Fatal(err)
	}
	if n := wakeRuns(t, c.principalFixture, id); n != 1 {
		t.Fatalf("person's wake now started %d runs, want 1", n)
	}
}

// The retries of a kept wait do not move an issue a person unblocked back to
// Blocked.
func TestRunAdmissionKeptWaitBlocksOnRunCapOnce(t *testing.T) {
	c := newWaitCase(t, `{"run_cap_7d": 1}`)
	c.Task(t, c.agent, testutil.Cols{"issue_id": util.UUIDToString(c.issue), "status": "completed", "completed_at": testutil.Raw("now()"),
		"runtime_id": testutil.Raw("(SELECT runtime_id FROM agent WHERE id='" + c.agent + "')")})
	id := c.wait(t, "at")
	c.pass(t)
	if n := c.Count(t, `SELECT count(*) FROM issue WHERE id = $1 AND status = 'blocked'`, c.issue); n != 1 {
		t.Fatal("issue not moved to blocked")
	}
	c.Exec(t, `UPDATE issue SET status = 'in_progress' WHERE id = $1`, c.issue)
	c.pass(t)
	if n := c.Count(t, `SELECT count(*) FROM issue WHERE id = $1 AND status = 'in_progress'`, c.issue); n != 1 {
		t.Fatal("retry moved the unblocked issue back to blocked")
	}
	c.policy(t, `{}`)
	c.pass(t)
	if n := wakeRuns(t, c.principalFixture, id); n != 1 {
		t.Fatalf("wait started %d runs after the cap was lifted, want 1", n)
	}
}

// A person's "wake now" passes when a repeating timer is due in the same pass.
func TestRunAdmissionWakeNowBesideADueTimer(t *testing.T) {
	c := newWaitCase(t, `{"paused": true}`)
	id := wakeCreate(t, c.principalFixture, c.s, c.issue, WakeupInput{AgentID: c.agent, Kind: "every", IntervalSeconds: 3600, Instruction: "Check"}).ID
	c.Exec(t, `UPDATE issue_wakeup SET next_fire_at = now() - interval '1 second' WHERE id = $1`, id)
	if err := c.s.Trigger(context.Background(), c.issue, id, parseTestUUID(t, c.UserID), pgtype.UUID{}); err != nil {
		t.Fatal(err)
	}
	if n := wakeRuns(t, c.principalFixture, id); n != 1 {
		t.Fatalf("person's wake now started %d runs, want 1", n)
	}
}

// A queued run on a todo issue holds its WIP slot before the issue starts.
func TestRunAdmissionWIPCountsQueuedRuns(t *testing.T) {
	c := newWaitCase(t, `{"wip_cap": 1}`)
	second := c.Issue(t, "second", testutil.Cols{"status": "todo", "assignee_type": "agent", "assignee_id": c.agent})
	c.Exec(t, `UPDATE issue SET assignee_type = 'agent', assignee_id = $2 WHERE id = $1`, c.issue, c.agent)
	enqueue := func(id pgtype.UUID) error {
		issue, err := c.s.Tasks.Queries.GetIssue(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.s.Tasks.EnqueueTaskForIssue(context.Background(), issue)
		return err
	}
	if err := enqueue(c.issue); err != nil {
		t.Fatal(err)
	}
	if reason, ok := AdmissionReason(enqueue(parseTestUUID(t, second))); !ok || reason != dispatch.ReasonWIPFull {
		t.Fatalf("second enqueue reason = %q, %v; want %q", reason, ok, dispatch.ReasonWIPFull)
	}
}

// An enqueue holds the admission locks and then locks the issue row, so wakeup
// dispatch must not hold that row while it waits for them.
func TestRunAdmissionDispatchLocksAdmissionBeforeIssue(t *testing.T) {
	c := newWaitCase(t, `{"run_cap_7d": 9}`)
	c.wait(t, "at")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Hold the competing lock on a separate pool so dispatch can obtain
	// its fixture's single connection and reach the admission lock.
	tx, err := c.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	key := "run-admission:issue:" + util.UUIDToString(c.issue)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
		t.Fatal(err)
	}
	workspace := parseTestUUID(t, c.WorkspaceID)
	done := make(chan struct{})
	var dispatchErr error
	go func() {
		dispatchErr = c.s.TickWorkspaces(ctx, workspace)
		close(done)
	}()
	defer func() {
		_ = tx.Rollback(context.Background())
		cancel()
		<-done
	}()
	for waiting := false; !waiting; {
		select {
		case <-done:
			t.Fatalf("dispatch ended without waiting for the admission lock: %v", dispatchErr)
		default:
		}
		if err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND ((classid::bigint << 32) | objid::bigint) = hashtextextended($1, 0))`, key).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(ctx, `SELECT 1 FROM issue WHERE id = $1 FOR NO KEY UPDATE NOWAIT`, c.issue); err != nil {
		t.Fatalf("dispatch holds the issue row while it waits: %v", err)
	}
}
