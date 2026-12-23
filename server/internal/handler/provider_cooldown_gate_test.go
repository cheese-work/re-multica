package handler

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// The server clock decides fire_at; a transaction's frozen now() decides
// eligibility. Pinning one to the other puts fire_at exactly before, at and
// after the boundary without sleeping or rewriting the row.
func TestProviderCooldown_EligibilityBoundaries(t *testing.T) {
	ctx := context.Background()
	for i, delay := range []time.Duration{30 * time.Second, 2 * time.Minute, 5 * time.Minute} {
		for _, tc := range []struct {
			name     string
			offset   time.Duration // fire_at minus the scheduler's now()
			promoted int
		}{
			{"before", time.Microsecond, 0},
			{"at", 0, 1},
			{"after", -time.Microsecond, 1},
		} {
			t.Run(fmt.Sprintf("%s/%s", delay, tc.name), func(t *testing.T) {
				f := newCooldownFixture(t, fmt.Sprintf("edge-%d-%s", i, tc.name))
				parentID := f.running(t, 4)
				if _, err := testPool.Exec(ctx, `UPDATE agent_task_queue SET attempt = $2 WHERE id = $1`, parentID, i+1); err != nil {
					t.Fatalf("set attempt: %v", err)
				}

				tx, err := testPool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer tx.Rollback(ctx)
				var now time.Time
				if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
					t.Fatalf("now: %v", err)
				}

				svc := restartedTaskService()
				svc.Now = func() time.Time { return now.Add(tc.offset - delay) }
				if _, err := svc.FailTask(ctx, parseUUID(parentID), "API Error: 529 Overloaded",
					"", "", "", "", false, "", ""); err != nil {
					t.Fatalf("fail: %v", err)
				}
				children := cooldownChildren(t, parentID)
				if len(children) != 1 || children[0].fireAt == nil || !children[0].fireAt.Equal(now.Add(tc.offset)) {
					t.Fatalf("children = %+v, want one with fire_at %v", children, now.Add(tc.offset))
				}

				promoted, err := db.New(testPool).WithTx(tx).PromoteDueDeferredTasksForRuntime(ctx, parseUUID(f.runtimeID))
				if err != nil {
					t.Fatalf("promote: %v", err)
				}
				if len(promoted) != tc.promoted {
					t.Fatalf("promoted = %d, want %d", len(promoted), tc.promoted)
				}
			})
		}
	}
}

// A scheduler that already selected a due row must not overwrite what another
// transaction commits to it first: a cancellation, or a competing claim.
func TestProviderCooldown_SchedulerRaces(t *testing.T) {
	ctx := context.Background()
	q := db.New(testPool)
	for name, promote := range map[string]func(pgtype.UUID) ([]db.AgentTaskQueue, error){
		"claim-path": func(id pgtype.UUID) ([]db.AgentTaskQueue, error) {
			return q.PromoteDueDeferredTasksForRuntime(ctx, id)
		},
		"batch-path": func(id pgtype.UUID) ([]db.AgentTaskQueue, error) {
			return q.PromoteDueDeferredTasksForRuntimes(ctx, []pgtype.UUID{id})
		},
	} {
		for _, winner := range []string{"cancelled", "dispatched"} {
			t.Run(name+"/"+winner, func(t *testing.T) {
				f := newCooldownFixture(t, "race-"+name+"-"+winner)
				childID := dbfx.Task(t, f.agentID, testutil.Cols{
					"issue_id":   f.issueID,
					"runtime_id": f.runtimeID,
					"status":     "deferred",
					"fire_at":    time.Now().Add(-time.Hour),
				})

				tx, err := testPool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer tx.Rollback(ctx)
				var pid int32
				if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
					t.Fatalf("pid: %v", err)
				}
				if _, err := tx.Exec(ctx, `UPDATE agent_task_queue SET status = $2 WHERE id = $1`, childID, winner); err != nil {
					t.Fatalf("competing update: %v", err)
				}

				var (
					promoted   []db.AgentTaskQueue
					promoteErr error
					done       = make(chan struct{})
				)
				go func() {
					defer close(done)
					promoted, promoteErr = promote(parseUUID(f.runtimeID))
				}()
				// Commit only once the scheduler is waiting on our row lock.
				for blocked := 0; blocked == 0; {
					select {
					case <-done:
						t.Fatalf("scheduler did not reach the row: %v, %v", promoted, promoteErr)
					case <-time.After(10 * time.Millisecond):
					}
					if err := testPool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
						WHERE $1::int = ANY(pg_blocking_pids(pid))`, pid).Scan(&blocked); err != nil {
						t.Fatalf("blocked probe: %v", err)
					}
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit: %v", err)
				}
				<-done

				var status string
				if err := testPool.QueryRow(ctx, `SELECT status FROM agent_task_queue WHERE id = $1`, childID).Scan(&status); err != nil {
					t.Fatalf("status: %v", err)
				}
				if promoteErr != nil || len(promoted) != 0 || status != winner {
					t.Fatalf("status = %q, promoted = %d, err = %v; want %q left alone", status, len(promoted), promoteErr, winner)
				}
			})
		}
	}
}
