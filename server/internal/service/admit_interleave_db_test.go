package service

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// raceOpenInsert runs holder, waits until holder's insert of agentID's run on
// issueID is open, then runs contender. The insert stays open until contender
// has finished or is waiting on a lock, so scheduling cannot reorder the two.
func (f admitFixture) raceOpenInsert(t *testing.T, issueID, agentID string, holder, contender func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	name := "rc329_hold_" + strings.ReplaceAll(agentID, "-", "")[:16]
	if err := testutil.ExecDDL(ctx, f.pool, fmt.Sprintf(`
		CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $f$
		BEGIN
			IF NEW.issue_id = '%[2]s' AND NEW.agent_id = '%[3]s' THEN PERFORM pg_advisory_xact_lock(hashtext('%[1]s')); END IF;
			RETURN NEW;
		END $f$;
		CREATE TRIGGER %[1]s BEFORE INSERT ON agent_task_queue FOR EACH ROW EXECUTE FUNCTION %[1]s()`, name, issueID, agentID)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testutil.ExecDDL(context.Background(), f.pool, fmt.Sprintf(`DROP TRIGGER IF EXISTS %[1]s ON agent_task_queue; DROP FUNCTION IF EXISTS %[1]s()`, name))
	})
	gate, err := f.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	// Releasing the lock first lets both goroutines end on every exit path.
	defer wg.Wait()
	defer gate.Release()
	defer gate.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtext($1))`, name)
	if _, err := gate.Exec(ctx, `SELECT pg_advisory_lock(hashtext($1))`, name); err != nil {
		t.Fatal(err)
	}
	start := func(run func()) <-chan struct{} {
		done := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(done)
			run()
		}()
		return done
	}
	gatePID := gate.Conn().PgConn().PID()
	waitFor := func(waiters int, done <-chan struct{}) (finished bool) {
		for {
			select {
			case <-done:
				return true
			case <-ctx.Done():
				t.Fatalf("no %d runs queued behind the gate: %v", waiters, ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
			if f.queuedBehind(t, gatePID) >= waiters {
				return false
			}
		}
	}
	if waitFor(1, start(holder)) {
		t.Fatal("holder finished without reaching its insert")
	}
	waitFor(2, start(contender))
}

// queuedBehind counts the backends waiting for a lock of pid's, directly or
// through each other. The test database is shared, so a count of every lock
// waiter would include other packages' tests.
func (f admitFixture) queuedBehind(t *testing.T, pid uint32) int {
	t.Helper()
	return f.count(t, `WITH RECURSIVE w(pid) AS (
		SELECT $1::int
		UNION SELECT a.pid FROM pg_stat_activity a, w WHERE w.pid = ANY(pg_blocking_pids(a.pid))
	) SELECT count(*) - 1 FROM w`, int(pid))
}

func TestRaceBarrierIgnoresUnrelatedLockWaiters(t *testing.T) {
	f := newAdmitFixture(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	var conns [3]*pgxpool.Conn // gate, another test's holder, its waiter
	for i := range conns {
		c, err := f.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c
	}
	gate, holder, waiter := conns[0], conns[1], conns[2]
	key := "rc329_unrelated_" + f.agentID
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_lock(hashtext($1))`, key); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		waiter.Exec(ctx, `SELECT pg_advisory_lock(hashtext($1))`, key)
	}()
	defer func() {
		cancel()
		<-done
		for _, c := range conns { // closing drops the session locks
			c.Hijack().Close(context.Background())
		}
	}()
	for f.queuedBehind(t, holder.Conn().PgConn().PID()) != 1 {
		time.Sleep(10 * time.Millisecond)
	}
	if n := f.queuedBehind(t, gate.Conn().PgConn().PID()); n != 0 {
		t.Fatalf("runs queued behind an idle gate = %d, want 0", n)
	}
}

// P1-5 (second review): the cap check of a workflow handoff must hold its lock
// until the handoff's own insert commits. A mention that starts while that
// insert is open takes the last slot only if the handoff is already counted.
func TestRunAdmissionRunCapHoldsThroughWorkflowHandoffInsert(t *testing.T) {
	f := newAdmitFixture(t, `{"run_cap_7d": 2}`)
	f.completedTask(t, f.issueID, "")
	other := f.newAgent(t, " mention")
	issue := f.issue(t, f.issueID)
	var handoffErr, mentionErr error
	f.raceOpenInsert(t, f.issueID, f.agentID, func() {
		_, handoffErr = f.svc.EnqueueTaskForWorkflowHandoff(context.Background(), issue, "", pgtype.UUID{})
	}, func() {
		_, mentionErr = f.svc.EnqueueTaskForMention(context.Background(), issue, util.MustParseUUID(other), pgtype.UUID{}, OriginDerived)
	})
	if handoffErr != nil {
		t.Fatalf("handoff: %v", handoffErr)
	}
	if reason, _ := AdmissionReason(mentionErr); reason != "run_cap" {
		t.Fatalf("mention = %v, want run_cap (the handoff holds the last slot)", mentionErr)
	}
	if n := f.count(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND status IN ('queued', 'deferred')`, f.issueID); n != 1 {
		t.Fatalf("open runs = %d, want 1 (cap 2, one completed)", n)
	}
}

// The same rule for delegated failure recovery.
func TestRunAdmissionRunCapHoldsThroughDelegatedRecoveryInsert(t *testing.T) {
	f, svc := seedDelegatedFailureFixture(t)
	ctx := context.Background()
	a := admitFixture{pool: f.pool, svc: svc, workspaceID: f.workspaceID, userID: f.userID, agentID: f.coordinator, issueID: f.issueID}
	a.exec(t, `UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'::jsonb), '{dispatch}', '{"run_cap_7d": 2}') WHERE id = $1`, f.workspaceID)
	failedID := f.insertWorkerTask(t, "failed", "comment", 1, 2)
	target, created, err := svc.ensureDelegatedFailureRecoveryComment(ctx, failedID)
	if err != nil || target == nil || !created {
		t.Fatalf("seed recovery: created=%v err=%v", created, err)
	}
	other := a.newAgent(t, " mention")
	issue := a.issue(t, f.issueID)
	var mentionErr error
	a.raceOpenInsert(t, f.issueID, f.coordinator, func() {
		_ = svc.DispatchDelegatedFailureRecoveryComment(ctx, target.comment, pgtype.UUID{})
	}, func() {
		_, mentionErr = svc.EnqueueTaskForMention(ctx, issue, util.MustParseUUID(other), pgtype.UUID{}, OriginDerived)
	})
	if reason, _ := AdmissionReason(mentionErr); reason != "run_cap" {
		t.Fatalf("mention = %v, want run_cap (the recovery holds the last slot)", mentionErr)
	}
	if n := f.recoveryTasks(t, failedID); n != 1 {
		t.Fatalf("recovery tasks = %d, want 1", n)
	}
}
