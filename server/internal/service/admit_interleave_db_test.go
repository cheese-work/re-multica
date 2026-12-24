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
	keys := f.raceLockKeys(t, name, issueID, agentID)
	waitFor := func(waiters int, done <-chan struct{}) (finished bool) {
		for {
			select {
			case <-done:
				return true
			case <-ctx.Done():
				t.Fatalf("no %d runs queued behind the gate: %v", waiters, ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
			if f.advisoryWaiters(t, keys...) >= waiters {
				return false
			}
		}
	}
	if waitFor(1, start(holder)) {
		t.Fatal("holder finished without reaching its insert")
	}
	waitFor(2, start(contender))
}

// raceLockKeys returns the advisory locks a raced run can wait for: the gate in
// the fixture's trigger, and the issue's and the agent's admission locks.
func (f admitFixture) raceLockKeys(t *testing.T, gate, issueID, agentID string) (keys []int64) {
	t.Helper()
	if err := f.pool.QueryRow(context.Background(), `SELECT ARRAY[hashtext($1)::bigint,
		hashtextextended('run-admission:issue:' || $2::text, 0), hashtextextended('run-admission:agent:' || $3::text, 0)]`,
		gate, issueID, agentID).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	return keys
}

// advisoryWaiters counts the sessions waiting for one of the given advisory
// locks. The test database is shared: another package's schema change can queue
// behind the raced insert itself, so being blocked by the race proves nothing.
func (f admitFixture) advisoryWaiters(t *testing.T, keys ...int64) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM pg_locks
		WHERE NOT granted AND locktype = 'advisory' AND objsubid = 1
		  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		  AND (classid::bigint << 32) | objid::bigint = ANY($1::bigint[])`, keys)
}

// rowWaiters counts the sessions waiting for transaction xid to end, as a
// writer of a row it holds does. A schema change waits for the table instead.
func (f admitFixture) rowWaiters(t *testing.T, xid string) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM pg_locks WHERE NOT granted AND locktype = 'transactionid' AND transactionid::text = $1`, xid)
}

// Sessions that wait on the raced insert for another reason, like a parallel
// package's schema change, are not the contender reaching admission.
func TestRaceBarrierIgnoresUnrelatedLockWaiters(t *testing.T) {
	f := newAdmitFixture(t, "")
	var conns [5]*pgxpool.Conn
	// The shared pool can be as small as four connections. This test holds one
	// per session and counts waiters on one more.
	config := f.pool.Config()
	config.MaxConns = int32(len(conns)) + 1
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f.pool = pool
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
		for _, c := range conns { // closing drops the session locks
			if c != nil {
				c.Hijack().Close(context.Background())
			}
		}
	}()
	for i := range conns {
		c, err := f.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c
	}
	gate, holder, contender, stranger, rowWriter := conns[0], conns[1], conns[2], conns[3], conns[4]
	keys := f.raceLockKeys(t, "rc329_barrier_"+f.agentID, f.issueID, f.agentID)
	other := f.raceLockKeys(t, "rc329_unrelated_"+f.agentID, f.issueID, f.agentID)[0]
	const lock = `SELECT pg_advisory_lock($1)`
	mustExec := func(c *pgxpool.Conn, sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	queue := func(c *pgxpool.Conn, sql string, arg any, waiting func() int) {
		t.Helper()
		done := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(done)
			c.Exec(ctx, sql, arg)
		}()
		for waiting() == 0 {
			select {
			case <-done:
				t.Fatalf("%s did not wait", sql)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}

	mustExec(gate, lock, keys[0])
	mustExec(holder, `BEGIN`)
	mustExec(holder, `UPDATE issue SET title = title WHERE id = $1`, f.issueID)
	mustExec(holder, lock, keys[1])
	mustExec(holder, lock, other)
	var xid string
	if err := holder.QueryRow(ctx, `SELECT pg_current_xact_id()::xid::text`).Scan(&xid); err != nil {
		t.Fatal(err)
	}
	queue(holder, lock, keys[0], func() int { return f.advisoryWaiters(t, keys[0]) })
	queue(stranger, lock, other, func() int { return f.advisoryWaiters(t, other) })
	if n := f.advisoryWaiters(t, keys...); n != 1 {
		t.Fatalf("raced runs waiting = %d, want 1 (the holder at its gate)", n)
	}
	if n := f.rowWaiters(t, xid); n != 0 {
		t.Fatalf("row waiters = %d, want 0", n)
	}
	queue(contender, lock, keys[1], func() int { return f.advisoryWaiters(t, keys[1]) })
	if n := f.advisoryWaiters(t, keys...); n != 2 {
		t.Fatalf("raced runs waiting = %d, want 2 (holder and contender)", n)
	}
	queue(rowWriter, `UPDATE issue SET title = title WHERE id = $1`, f.issueID, func() int { return f.rowWaiters(t, xid) })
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
