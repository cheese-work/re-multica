package service

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// The production sweep queries are global, including their writes. Filtering
// returned rows cannot isolate them from another package's fixtures.
func requireIsolatedFallbackDB(t *testing.T) {
	t.Helper()
	if os.Getenv("RUNTIME_FALLBACK_ISOLATED_DB") != "1" {
		t.Skip("run scripts/runtime-fallback-harness.sh with a dedicated migrated database")
	}
}

type startedRecoveryResult struct {
	completed, failed, stuck, twice int
	restarts                        []time.Duration
}

func (r *startedRecoveryResult) add(other startedRecoveryResult) {
	r.completed += other.completed
	r.failed += other.failed
	r.stuck += other.stuck
	r.twice += other.twice
	r.restarts = append(r.restarts, other.restarts...)
}

func (r startedRecoveryResult) report(t *testing.T, scenario string) {
	t.Helper()
	median, worst := "n/a", "n/a"
	if len(r.restarts) > 0 {
		slices.Sort(r.restarts)
		median = r.restarts[len(r.restarts)/2].String()
		worst = r.restarts[len(r.restarts)-1].String()
	}
	t.Logf("started-recovery %s completed_elsewhere=%d failed_no_retry=%d stuck=%d run_twice=%d restart(median/worst)=%s/%s",
		scenario, r.completed, r.failed, r.stuck, r.twice, median, worst)
}

// recoverStarted continues the exact unfinished rows from the hour simulation.
// SQL uses database now(), so translate only this fixture's timestamps rather
// than changing the server clock or reducing the production grace. These are
// the same service calls used by sweepOfflineRuntimeTasks/HandleFailedTasks.
func (s *simServer) recoverStarted(runs []*simClaim, staleBackstop bool) startedRecoveryResult {
	requireIsolatedFallbackDB(s.f.t)
	f, result := s.f, startedRecoveryResult{}
	ctx := f.t.Context()
	const grace = 3 * time.Hour
	sweep := func(age time.Duration) []db.AgentTaskQueue {
		for _, r := range runs {
			f.exec(`UPDATE agent_runtime SET last_seen_at = now() - $2 * interval '1 second' WHERE id = $1`, f.runtimes[r.machine], age.Seconds())
			f.exec(`UPDATE agent_task_queue SET started_at = now() - $2 * interval '1 second' WHERE id = $1`, r.task, (age + simRun).Seconds())
		}
		var failed []db.AgentTaskQueue
		var err error
		if staleBackstop {
			failed, err = f.svc.FailStaleTasks(ctx, db.FailStaleTasksParams{
				DispatchTimeoutSecs: 300, RunningTimeoutSecs: 9000, RuntimeReconnectGraceSecs: grace.Seconds(),
			})
		} else {
			failed, err = f.svc.FailTasksForOfflineRuntimes(ctx, db.FailTasksForOfflineRuntimesParams{
				ReconnectGraceSecs: grace.Seconds(), MaxPerTick: 500,
			})
		}
		if err != nil {
			f.t.Fatal(err)
		}
		var own []db.AgentTaskQueue
		for _, task := range failed {
			if util.UUIDToString(task.AgentID) == f.agentID {
				own = append(own, task)
			}
		}
		return own
	}
	if len(runs) == 0 {
		return result
	}
	if early := sweep(grace - simSweep); len(early) != 0 {
		f.t.Fatalf("terminated %d started runs inside reconnect grace", len(early))
	}
	// Park every generated retry ahead of database now so only the selected
	// child's translated fire_at becomes due, independent of test wall time.
	f.now = time.Now().Add(24 * time.Hour)
	failed := sweep(grace + simSweep)
	f.svc.HandleFailedTasks(ctx, failed)
	// A second real sweep must not fail/retry the terminal parents again.
	if again := sweep(grace + simSweep); len(again) != 0 {
		f.t.Fatalf("sweep repeated %d terminal failures", len(again))
	}
	for _, r := range runs {
		parent, err := f.svc.Queries.GetAgentTask(ctx, util.MustParseUUID(r.task))
		if err != nil {
			f.t.Fatal(err)
		}
		var children int
		var childID string
		if err := f.pool.QueryRow(ctx, `SELECT count(*), COALESCE(min(id::text), '') FROM agent_task_queue WHERE parent_task_id = $1`, r.task).Scan(&children, &childID); err != nil {
			f.t.Fatal(err)
		}
		if children > 1 {
			result.twice++
			f.t.Logf("started-run parent=%s outcome=run_twice children=%d", r.task, children)
			continue
		}
		if children == 0 {
			if parent.Status == "failed" {
				result.failed++
				f.t.Logf("started-run parent=%s outcome=failed_no_retry", r.task)
			} else {
				result.stuck++
				f.t.Logf("started-run parent=%s outcome=stuck status=%s", r.task, parent.Status)
			}
			continue
		}
		child, err := f.svc.Queries.GetAgentTask(ctx, util.MustParseUUID(childID))
		if err != nil {
			f.t.Fatal(err)
		}
		// Preserve the real retry delay in the measured simulated latency, then
		// advance only this retry's eligibility for the real promotion query.
		var delay time.Duration
		if child.FireAt.Valid {
			delay = child.FireAt.Time.Sub(f.now).Round(time.Millisecond)
			f.exec(`UPDATE agent_task_queue SET fire_at = now() - interval '1 second' WHERE id = $1`, childID)
		}
		if !staleBackstop && delay <= 0 {
			f.t.Fatal("runtime-offline retry must have a positive health-gated delay")
		}
		if err := f.svc.PromoteDueDeferredTasksForRuntime(ctx, child.RuntimeID); err != nil {
			f.t.Fatal(err)
		}
		claimed, err := f.svc.ClaimTaskForRuntime(ctx, child.RuntimeID)
		if err != nil {
			f.t.Fatal(err)
		}
		if claimed == nil || claimed.ID != child.ID {
			result.stuck++
			f.t.Logf("started-run parent=%s outcome=stuck retry=%s not_claimed", r.task, childID)
			continue
		}
		if child.RuntimeID == parent.RuntimeID {
			result.stuck++ // a restart on the lost machine is not recovery elsewhere
			f.t.Logf("started-run parent=%s outcome=stuck retry=%s wrong_machine", r.task, childID)
			continue
		}
		if _, err := f.svc.StartTaskForClaim(ctx, db.LockAgentTaskStartClaimParams{
			ID: child.ID, RuntimeID: child.RuntimeID, DispatchedAt: claimed.DispatchedAt,
		}); err != nil {
			f.t.Fatal(err)
		}
		if _, err := f.svc.CompleteTask(ctx, child.ID, []byte(`{"harness":true}`), "", "", "", false, "", ""); err != nil {
			f.t.Fatal(err)
		}
		// An old daemon cannot start the failed parent's original claim again.
		if _, err := f.svc.StartTaskForClaim(ctx, db.LockAgentTaskStartClaimParams{
			ID: parent.ID, RuntimeID: parent.RuntimeID, DispatchedAt: parent.DispatchedAt,
		}); err == nil {
			result.twice++
			f.t.Logf("started-run parent=%s outcome=run_twice old_claim_accepted", r.task)
			continue
		}
		result.completed++
		restart := grace + simSweep + delay + simPoll + simPrepare
		result.restarts = append(result.restarts, restart)
		f.t.Logf("started-run parent=%s retry=%s outcome=completed_elsewhere restart=%s", r.task, childID, restart)
	}
	return result
}

// A disabled retry is an intentional terminal outcome, not a stuck task.
func TestRuntimeFallbackStartedRecoveryDisabledRetry(t *testing.T) {
	requireIsolatedFallbackDB(t)
	f := newFallbackFixture(t, true)
	id := f.queue("running", testutil.Cols{"max_attempts": 1, "started_at": time.Now(), "dispatched_at": time.Now()})
	f.setOnline(0, false)
	f.sweep(0)
	r := (&simServer{f: f}).recoverStarted([]*simClaim{{task: id, machine: 0, started: true}}, false)
	if r.failed != 1 || r.completed != 0 || r.stuck != 0 || r.twice != 0 {
		t.Fatalf("disabled retry classification: %+v", r)
	}
}

func TestRuntimeFallbackStartedRecoveryStaleBackstop(t *testing.T) {
	requireIsolatedFallbackDB(t)
	f := newFallbackFixture(t, true)
	id := f.queue("running", testutil.Cols{"started_at": time.Now(), "dispatched_at": time.Now()})
	f.setOnline(0, false)
	f.sweep(0)
	r := (&simServer{f: f}).recoverStarted([]*simClaim{{task: id, machine: 0, started: true}}, true)
	if r.completed != 1 || r.failed+r.stuck+r.twice != 0 {
		t.Fatalf("stale backstop classification: %+v", r)
	}
}
