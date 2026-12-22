package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// claim moves a queued task to a new claim generation the way ClaimAgentTask
// does and returns the claimed row.
func (f *runPresetFixture) claim(t *testing.T, task pgtype.UUID, at time.Time) db.AgentTaskQueue {
	t.Helper()
	f.exec(t, `UPDATE agent_task_queue SET status = 'dispatched', dispatched_at = $2 WHERE id = $1`, task, at)
	row, err := f.q.GetAgentTask(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func (f *runPresetFixture) attempts(t *testing.T, task pgtype.UUID) int {
	t.Helper()
	var n int
	if err := f.db.QueryRow(t.Context(), `SELECT count(*) FROM agent_task_run_preset_attempt WHERE task_id = $1`, task).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *runPresetFixture) reserve(t *testing.T, markers ...string) (pgtype.UUID, db.AgentTaskRunPreset) {
	t.Helper()
	task := f.task(t)
	r, err := ReserveRunPreset(t.Context(), f.q, f.request(task, markers...), f.now)
	if err != nil {
		t.Fatal(err)
	}
	return task, r
}

func wantClaimRefused(t *testing.T, err error, reason string) {
	t.Helper()
	var authz *ClaimDeliveryAuthzError
	if !errors.As(err, &authz) || authz.Reason != reason {
		t.Fatalf("err = %v, want claim refusal %s", err, reason)
	}
}

func TestFreezeRunPresetLeavesUnreservedTasksAlone(t *testing.T) {
	f := rolledBack(t)
	task := f.claim(t, f.task(t), f.now)
	for _, capable := range []bool{false, true} {
		if a, err := FreezeRunPreset(t.Context(), f.q, task, capable, f.now, f.launchArgs); err != nil || a != nil {
			t.Fatalf("legacy claim (capable=%v) = %+v, %v", capable, a, err)
		}
	}
	if n := f.attempts(t, task.ID); n != 0 {
		t.Fatalf("legacy claim wrote %d attempts", n)
	}
}

func TestFreezeRunPresetPinsTheReservationToEachClaimAttempt(t *testing.T) {
	f := rolledBack(t)
	id, r := f.reserve(t, "authoring")
	first := f.claim(t, id, f.now)
	a, err := FreezeRunPreset(t.Context(), f.q, first, true, f.now, f.launchArgs)
	if err != nil {
		t.Fatal(err)
	}
	if a == nil || a.Tier != r.Tier || a.Model != r.Model || a.Effort != r.Effort || a.LaunchDigest != r.LaunchDigest ||
		a.PolicyRevision != r.PolicyRevision || a.PresetRevision != r.PresetRevision || string(a.Limits) != string(r.Limits) ||
		string(a.Servers) != string(r.Servers) || a.RuntimeID != r.RuntimeID || a.DispatchedAt != first.DispatchedAt || !a.ConsumesBudget {
		t.Fatalf("receipt %+v does not match reservation %+v", a, r)
	}
	// A duplicate finalize of the same generation writes nothing.
	if _, err := FreezeRunPreset(t.Context(), f.q, first, true, f.now, f.launchArgs); !errors.Is(err, ErrClaimGenerationSuperseded) {
		t.Fatalf("duplicate claim: %v", err)
	}
	// A redelivery gets its own snapshot of the same tier, even after the
	// policy offers another model for it; the stale generation stays fenced.
	second := f.claim(t, id, f.now.Add(time.Second))
	b, err := FreezeRunPreset(t.Context(), f.q, second, true, f.now, f.launchArgs)
	if err != nil || b.Tier != r.Tier || b.Model != r.Model || b.DispatchedAt == a.DispatchedAt || b.ConsumesBudget {
		t.Fatalf("redelivery = %+v, %v", b, err)
	}
	if _, err := FreezeRunPreset(t.Context(), f.q, first, true, f.now, f.launchArgs); !errors.Is(err, ErrClaimGenerationSuperseded) {
		t.Fatalf("stale generation: %v", err)
	}
	// Duplicates and the redelivery reserve the task's budget once.
	var n, budgets int
	if err := f.db.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (WHERE consumes_budget) FROM agent_task_run_preset_attempt WHERE task_id = $1`, id).Scan(&n, &budgets); err != nil || n != 2 || budgets != 1 {
		t.Fatalf("attempts = %d, budgets = %d, %v; want 2 and 1", n, budgets, err)
	}
	if again, err := f.q.GetAgentTaskRunPreset(t.Context(), id); err != nil || !reflect.DeepEqual(again, r) {
		t.Fatalf("reservation changed: %+v, %v", again, err)
	}
}

func TestFreezeRunPresetRefusesLapsedOrUnsupportedClaims(t *testing.T) {
	f := rolledBack(t)
	claimed := func(markers ...string) db.AgentTaskQueue {
		id, _ := f.reserve(t, markers...)
		return f.claim(t, id, f.now)
	}
	unsupported := claimed("authoring")
	_, err := FreezeRunPreset(t.Context(), f.q, unsupported, false, f.now, f.launchArgs)
	wantClaimRefused(t, err, "error_run_preset_unsupported")

	scope := claimed("authoring")
	f.exec(t, `UPDATE issue SET status = 'in_review' WHERE id = $1`, scope.IssueID)
	_, err = FreezeRunPreset(t.Context(), f.q, scope, true, f.now, f.launchArgs)
	wantClaimRefused(t, err, "error_run_preset_lapsed")

	expired := claimed("authoring")
	_, err = FreezeRunPreset(t.Context(), f.q, expired, true, f.now.Add(2*time.Hour), f.launchArgs)
	wantClaimRefused(t, err, "error_run_preset_lapsed")

	replaced := claimed("authoring")
	f.exec(t, `UPDATE workspace SET settings = jsonb_set(settings, '{run_presets,`+uuidString(f.agent.ID)+`,tiers,balanced,revision}', '"balanced-v2"') WHERE id = $1`, f.workspace)
	_, err = FreezeRunPreset(t.Context(), f.q, replaced, true, f.now, f.launchArgs)
	wantClaimRefused(t, err, "error_run_preset_lapsed")
	f.settings(t, true, true)

	rights := claimed("authoring")
	f.exec(t, `UPDATE agent SET owner_id = $2 WHERE id = $1`, f.agent.ID, f.member)
	f.exec(t, `UPDATE member SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`, f.workspace, f.owner)
	_, err = FreezeRunPreset(t.Context(), f.q, rights, true, f.now, f.launchArgs)
	wantClaimRefused(t, err, "error_run_preset_lapsed")

	f.exec(t, `UPDATE agent_task_queue SET status = 'cancelled' WHERE id = $1`, scope.ID)
	if _, err := FreezeRunPreset(t.Context(), f.q, scope, true, f.now, f.launchArgs); !errors.Is(err, ErrClaimGenerationSuperseded) {
		t.Fatalf("cancelled task: %v", err)
	}
	for _, task := range []db.AgentTaskQueue{unsupported, scope, expired, replaced, rights} {
		if n := f.attempts(t, task.ID); n != 0 {
			t.Fatalf("refused claim wrote %d attempts", n)
		}
	}
}

// Switching presets off, or removing the agent's policy, never falls back to
// the agent's own settings: the reserved task is refused and the reservation
// stays as it was written.
func TestFreezeRunPresetRefusesReservedWorkWhenPresetsAreSwitchedOff(t *testing.T) {
	for name, enabled := range map[string]bool{"opt-in off": false, "policy removed": true} {
		policy := !enabled
		t.Run(name, func(t *testing.T) {
			f := rolledBack(t)
			id, r := f.reserve(t, "authoring")
			f.settings(t, enabled, policy)
			task := f.claim(t, id, f.now)
			for _, capable := range []bool{false, true} {
				_, err := FreezeRunPreset(t.Context(), f.q, task, capable, f.now, f.launchArgs)
				wantClaimRefused(t, err, "error_run_preset_lapsed")
			}
			if again, err := f.q.GetAgentTaskRunPreset(t.Context(), id); err != nil || !reflect.DeepEqual(again, r) {
				t.Fatalf("reservation changed: %+v, %v", again, err)
			}
			if n := f.attempts(t, id); n != 0 {
				t.Fatalf("refused claim wrote %d attempts", n)
			}
		})
	}
}

// Two issues of one agent claim at once, each with its own tier.
func TestFreezeRunPresetConcurrentIssuesKeepTheirOwnTier(t *testing.T) {
	pool := sharedTestPool(t)
	f := newRunPresetFixture(t, pool)
	t.Cleanup(func() { cleanupRunPresetFixture(pool, f) })
	standard, _ := f.reserve(t, "authoring")
	protected, _ := f.reserve(t, "security")
	tasks := []db.AgentTaskQueue{f.claim(t, standard, f.now), f.claim(t, protected, f.now)}
	got := make([]*db.AgentTaskRunPresetAttempt, 2)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range tasks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) (err error) {
				got[i], err = FreezeRunPreset(context.Background(), db.New(tx), tasks[i], true, f.now, f.launchArgs)
				return err
			})
		}()
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || got[0].Tier != "balanced" || got[1].Tier != "deep" {
		t.Fatalf("concurrent claims = %+v %+v, %v %v", got[0], got[1], errs[0], errs[1])
	}
}

// raceDB commits flip from another connection just before the statement
// numbered at (0-based) reaches the database, so a test can place a
// concurrent commit at every statement boundary of one call.
type raceDB struct {
	db.DBTX
	at, n int
	flip  func()
}

func (r *raceDB) step() {
	if r.n == r.at && r.flip != nil {
		r.flip()
	}
	r.n++
}

func (r *raceDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	r.step()
	return r.DBTX.Exec(ctx, sql, args...)
}

func (r *raceDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.step()
	return r.DBTX.Query(ctx, sql, args...)
}

func (r *raceDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.step()
	return r.DBTX.QueryRow(ctx, sql, args...)
}

// commitAside runs one transaction on pool. If it waits on locks the caller
// holds, it is left to finish after the caller commits.
func commitAside(t *testing.T, pool *pgxpool.Pool, sqls ...string) (wait func()) {
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
			for _, sql := range sqls {
				if _, err := tx.Exec(context.Background(), sql); err != nil {
					return err
				}
			}
			return nil
		})
	}()
	check := func(err error) {
		if err != nil {
			t.Errorf("concurrent commit: %v", err)
		}
	}
	select {
	case err := <-done:
		check(err)
		return func() {}
	case <-time.After(500 * time.Millisecond):
		return func() { check(<-done) }
	}
}

// One commit moves a reservation from "selector demoted" to "presets switched
// off and selector restored". Both states refuse delivery, so no statement
// boundary may observe a mix of the two and write an attempt.
func TestFreezeRunPresetNeverMixesPolicyAndSelectorAcrossACommit(t *testing.T) {
	pool := sharedTestPool(t)
	for at := 0; ; at++ {
		f := newRunPresetFixture(t, pool)
		t.Cleanup(func() { cleanupRunPresetFixture(pool, f) })
		f.exec(t, `UPDATE member SET role = 'admin' WHERE workspace_id = $1 AND user_id = $2`, f.workspace, f.member)
		r := f.request(f.task(t), "authoring")
		r.Selector = f.member
		if _, err := ReserveRunPreset(t.Context(), f.q, r, f.now); err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE member SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`, f.workspace, f.member)
		task := f.claim(t, r.TaskID, f.now)
		var wait func()
		race := &raceDB{at: at, flip: func() {
			wait = commitAside(t, pool,
				fmt.Sprintf(`UPDATE member SET role = 'admin' WHERE workspace_id = '%s' AND user_id = '%s'`, uuidString(f.workspace), uuidString(f.member)),
				fmt.Sprintf(`UPDATE workspace SET settings = jsonb_set(settings, '{run_preset_reservations}', 'false') WHERE id = '%s'`, uuidString(f.workspace)))
		}}
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		race.DBTX = tx
		a, err := FreezeRunPreset(t.Context(), db.New(race), task, true, f.now, f.launchArgs)
		if err == nil {
			err = tx.Commit(t.Context())
		} else {
			_ = tx.Rollback(t.Context())
		}
		if wait != nil {
			wait()
		}
		if a != nil || err == nil || f.attempts(t, task.ID) != 0 {
			t.Fatalf("commit before statement %d: attempt %+v, err %v, attempts %d", at, a, err, f.attempts(t, task.ID))
		}
		if race.n <= at {
			break // the call made fewer statements: every boundary was covered
		}
	}
}
