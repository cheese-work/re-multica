package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// The sweep locks workspace, target runtime, agent, then the agent's tasks
// (MUL-9501). These tests cross that with the other paths that lock the same
// rows. Each stops the other path between two of its locks, lets the sweep run
// until it waits or finishes, then lets the other path go on. A lock taken in
// the wrong order is a 40P01 for one of them every time, not once in a while.

// TestRuntimeFallbackDoesNotDeadlockWithEnqueue: an enqueue holds the agent and
// still needs the runtime the sweep holds, because a person bound the agent to
// it after the sweep made its plan. The enqueue takes its locks in one
// statement, so holding the issue is what stops it between the two.
func TestRuntimeFallbackDoesNotDeadlockWithEnqueue(t *testing.T) {
	f := newFallbackFixture(t, true)
	ctx := t.Context()
	issueID := f.fx.Issue(t, "fallback deadlock", testutil.Cols{"assignee_type": "agent", "assignee_id": f.agentID})
	issue, err := f.svc.Queries.GetIssue(ctx, util.MustParseUUID(issueID))
	if err != nil {
		t.Fatal(err)
	}
	move := f.planMove()
	f.bind(1)

	holder, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `SELECT 1 FROM issue WHERE id = $1 FOR UPDATE`, issueID); err != nil {
		t.Fatal(err)
	}
	enqueued, swept := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := f.svc.EnqueueTaskForIssue(ctx, issue)
		enqueued <- err
	}()
	enqueuePID := f.waitBlockedBy(holder.Conn().PgConn().PID(), enqueued)
	go func() { swept <- move() }()
	if enqueuePID == 0 || f.waitBlockedBy(enqueuePID, swept) == 0 {
		t.Error("the sweep and the enqueue did not cross")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-enqueued; err != nil {
		t.Errorf("enqueue: %v", err)
	}
	if err := <-swept; !errors.Is(err, errFallbackStale) {
		t.Errorf("sweep = %v, want the stale plan dropped", err)
	}
	f.wantAt(1, "after the race")
}

func TestRuntimeFallbackDoesNotDeadlock(t *testing.T) {
	for name, tt := range map[string]struct {
		// bound is the entry the agent is on when the two paths meet. 1 is the
		// sweep's target: a person moved the agent there after the plan.
		bound  int
		before string // the other path stops before this query
		other  func(f *fallbackFixture, svc *TaskService, taskID pgtype.UUID) error
		waits  bool // the sweep has to wait for the other path
		want   error
		at     int
	}{
		"manual rebind to the same runtime": {
			before: "GetAgentForUpdate", waits: true, want: errFallbackStale, at: 1,
			other: func(f *fallbackFixture, svc *TaskService, _ pgtype.UUID) error {
				return svc.runInTx(f.t.Context(), func(q *db.Queries) error {
					agent := util.MustParseUUID(f.agentID)
					if _, err := PrepareRuntimeSwitch(f.t.Context(), q, util.MustParseUUID(f.fx.WorkspaceID), agent, util.MustParseUUID(f.runtimes[1]),
						func(db.AgentRuntime) error { return nil }); err != nil {
						return err
					}
					_, err := q.ApplyFallbackEntryToAgent(f.t.Context(), db.ApplyFallbackEntryToAgentParams{AgentID: agent, RuntimeID: util.MustParseUUID(f.runtimes[1])})
					return err
				})
			},
		},
		"claim delivery on the target": {
			bound: 1, before: "GetAgentForUpdate", waits: true, want: errFallbackStale, at: 1,
			other: func(f *fallbackFixture, svc *TaskService, taskID pgtype.UUID) error {
				ctx := f.t.Context()
				task, err := svc.Queries.GetAgentTask(ctx, taskID)
				if err != nil {
					return err
				}
				_, err = svc.FinalizeTaskClaim(ctx, task, db.CreateTaskTokenParams{
					TokenHash: f.agentID, TaskID: task.ID, AgentID: task.AgentID, WorkspaceID: util.MustParseUUID(f.fx.WorkspaceID),
					UserID: util.MustParseUUID(f.fx.UserID), ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
				}, CommentDeliveryReceipt{}, false, func(q *db.Queries, _ *db.CreateTaskTokenParams) error {
					// The two locks of the handler's delivery gate.
					if _, err := q.LockAgentRuntimeForClaimDelivery(ctx, task.RuntimeID); err != nil {
						return err
					}
					_, err := q.GetAgentForUpdate(ctx, task.AgentID)
					return err
				}, nil)
				return err
			},
		},
		"removal of the target": {
			bound: 1, before: "ListUserAgentsByRuntimeForUpdate", waits: true, want: ErrSwitchRuntimeInvalid, at: -1,
			other: func(f *fallbackFixture, svc *TaskService, _ pgtype.UUID) error { return f.removeRuntime(svc, 1) },
		},
		// The sweep holds no lock the removal needs, so it finishes first.
		"removal of the runtime being left": {
			before: "ListUserAgentsByRuntimeForUpdate", at: 1,
			other: func(f *fallbackFixture, svc *TaskService, _ pgtype.UUID) error { return f.removeRuntime(svc, 0) },
		},
		// Pause locks runtimes only, so it cannot deadlock with a sweep that
		// holds one. The sweep must still wait for it and see the pause.
		"pause of the target": {
			before: "GetAgentRuntime", waits: true, want: errFallbackStale, at: 0,
			other: func(f *fallbackFixture, svc *TaskService, _ pgtype.UUID) error {
				return svc.runInTx(f.t.Context(), func(q *db.Queries) error {
					id := util.MustParseUUID(f.runtimes[1])
					if _, err := q.SetAgentRuntimesPaused(f.t.Context(), db.SetAgentRuntimesPausedParams{ID: id, WorkspaceID: util.MustParseUUID(f.fx.WorkspaceID), Paused: true}); err != nil {
						return err
					}
					_, err := q.GetAgentRuntime(f.t.Context(), id)
					return err
				})
			},
		},
		// A failure report holds the task and then needs the agent for the
		// retry, so the sweep must not wait for the task.
		"late failure report of an undelivered task": {
			before: "LockAgentForTaskEnqueue", want: errFallbackBusy, at: 0,
			other: func(f *fallbackFixture, svc *TaskService, taskID pgtype.UUID) error {
				_, err := svc.FailTask(f.t.Context(), taskID, "connection lost", "", "", "", taskfailure.ReasonRuntimeOffline.String(), false, "", "")
				return err
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFallbackFixture(t, true)
			move := f.planMove()
			f.bind(tt.bound)
			task := util.MustParseUUID(f.queue("dispatched", testutil.Cols{
				"dispatched_at": time.Now().Add(-time.Minute), "prepare_lease_expires_at": time.Now().Add(-time.Second),
			}))

			gate := &queryGate{TxStarter: f.pool, before: "-- name: " + tt.before + " ", reached: make(chan uint32, 1), resume: make(chan struct{})}
			svc := &TaskService{Queries: f.svc.Queries, TxStarter: gate, Bus: f.svc.Bus}
			other, swept := make(chan error, 1), make(chan error, 1)
			go func() { other <- tt.other(f, svc, task) }()
			var pid uint32
			select {
			case pid = <-gate.reached:
			case err := <-other:
				t.Fatalf("the other path never reached %s: %v", tt.before, err)
			}
			go func() { swept <- move() }()
			if waits := f.waitBlockedBy(pid, swept) != 0; waits != tt.waits {
				t.Errorf("sweep waits for the other path = %t, want %t", waits, tt.waits)
			}
			close(gate.resume)

			if err := <-other; err != nil {
				t.Errorf("other path: %v", err)
			}
			// The code, too: a wrapped sentinel must not hide a deadlock.
			var pgErr *pgconn.PgError
			if err := <-swept; !errors.Is(err, tt.want) || errors.As(err, &pgErr) && pgErr.Code == "40P01" {
				t.Errorf("sweep = %v, want %v", err, tt.want)
			}
			f.wantAt(tt.at, "after the race")
		})
	}
}

// planMove plans the move from entry 0 to entry 1 and returns the step that
// makes it, so a test can change the world in between.
func (f *fallbackFixture) planMove() func() error {
	f.t.Helper()
	f.setOnline(0, false)
	entries, err := f.svc.Queries.ListRuntimeFallbackEntries(f.t.Context(), db.ListRuntimeFallbackEntriesParams{
		AgentID: util.MustParseUUID(f.agentID), Now: pgtype.Timestamptz{Time: f.now, Valid: true}})
	if err != nil {
		f.t.Fatal(err)
	}
	from, to := entries[0], entries[1]
	return func() error {
		return f.svc.applyRuntimeFallback(f.t.Context(), to, db.InsertRuntimeMoveParams{
			AgentID: from.AgentID, WorkspaceID: from.WorkspaceID, CreatedAt: pgtype.Timestamptz{Time: f.now, Valid: true},
			FromRuntimeID: from.RuntimeID, ToRuntimeID: to.RuntimeID, Reason: RuntimeMoveOffline, Applied: true,
		})
	}
}

func (f *fallbackFixture) bind(i int) {
	f.exec(`UPDATE agent SET runtime_id = $2 WHERE id = $1`, f.agentID, f.runtimes[i])
}

func (f *fallbackFixture) removeRuntime(svc *TaskService, i int) error {
	return svc.runInTx(f.t.Context(), func(q *db.Queries) error {
		id := util.MustParseUUID(f.runtimes[i])
		target, err := LockRuntimeTeardown(f.t.Context(), q, id)
		if err != nil {
			return err
		}
		if _, err := TeardownRuntime(f.t.Context(), q, target, RuntimeTeardownOptions{CancelNonTerminalTasks: true}); err != nil {
			return err
		}
		return DeleteAgentRuntime(f.t.Context(), q, id)
	})
}

// waitBlockedBy returns the backend that waits for a lock pid holds, or 0 when
// the path under test finished without waiting.
func (f *fallbackFixture) waitBlockedBy(pid uint32, done <-chan error) uint32 {
	f.t.Helper()
	for {
		var waiter uint32
		if err := f.pool.QueryRow(f.t.Context(),
			`SELECT COALESCE((SELECT pid FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid)) LIMIT 1), 0)::int8`, int32(pid),
		).Scan(&waiter); err != nil {
			f.t.Fatal(err)
		}
		if waiter != 0 || len(done) > 0 {
			return waiter
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// queryGate stops a transaction right before one named query, with the locks of
// everything before it held.
type queryGate struct {
	TxStarter
	before  string
	reached chan uint32
	resume  chan struct{}
}

func (g *queryGate) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := g.TxStarter.Begin(ctx)
	return &gatedTx{Tx: tx, gate: g}, err
}

type gatedTx struct {
	pgx.Tx
	gate *queryGate
}

func (tx *gatedTx) stop(sql string) {
	if strings.HasPrefix(sql, tx.gate.before) {
		select {
		case <-tx.gate.resume:
		case tx.gate.reached <- tx.Conn().PgConn().PID():
			<-tx.gate.resume
		}
	}
}

func (tx *gatedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.stop(sql)
	return tx.Tx.Exec(ctx, sql, args...)
}

func (tx *gatedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.stop(sql)
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *gatedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.stop(sql)
	return tx.Tx.QueryRow(ctx, sql, args...)
}
