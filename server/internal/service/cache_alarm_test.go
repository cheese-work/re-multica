package service

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestRuntimeCacheHoldAdmissionAndFallback(t *testing.T) {
	f := newFallbackFixture(t, true)
	rt := util.MustParseUUID(f.runtimes[0])
	record := func(runtime string, before time.Duration, input, cached, written int) {
		t.Helper()
		at := f.now.Add(-before)
		id := f.queue("completed", testutil.Cols{"runtime_id": runtime, "started_at": at.Add(-time.Minute), "completed_at": at})
		f.exec(`INSERT INTO task_usage (task_id, provider, model, input_tokens, cache_read_tokens, cache_write_tokens)
			VALUES ($1, 'claude', 'claude-sonnet-5-6', $2, $3, $4)`, id, input, cached, written)
	}
	held := func(want bool, reason string) {
		t.Helper()
		got, err := f.svc.Queries.RuntimeCacheHeld(t.Context(), db.RuntimeCacheHeldParams{ID: rt})
		if err != nil || got != want {
			t.Fatalf("%s: held=%t, want %t, err=%v", reason, got, want, err)
		}
	}
	start := func(offset time.Duration) {
		t.Helper()
		f.exec(`DELETE FROM metric_point WHERE workspace_id = $1 AND metric = 'runtime_cache_observation_start'`, f.fx.WorkspaceID)
		f.exec(`INSERT INTO metric_point (workspace_id, metric, scope_type, scope_id, at, value, source)
		        VALUES ($1, 'runtime_cache_observation_start', 'workspace', 'workspace', current_date,
		                extract(epoch FROM $2::timestamptz), 'cache-alarm')`, f.fx.WorkspaceID, f.now.Add(-offset))
	}

	start(47 * time.Hour)
	record(f.runtimes[0], 5*time.Minute, 600000, 0, 0)
	record(f.runtimes[0], 4*time.Minute, 150000, 349999, 1)
	record(f.runtimes[0], 3*time.Minute, 400000, 200000, 0)
	held(false, "first 48 hours log only")
	start(49 * time.Hour)
	held(true, "third large low-cache run")
	record(f.runtimes[0], 2*time.Minute, 50000, 350000, 100000)
	held(false, "70% healthy run resets the streak")
	alarms, err := f.svc.Queries.ListRuntimeCacheAlarms(t.Context(), pgtype.Timestamptz{Time: f.now, Valid: true})
	if err != nil {
		t.Fatal(err)
	}
	logged := false
	for _, alarm := range alarms {
		logged = logged || alarm.ID == rt && !alarm.Held
	}
	if !logged {
		t.Fatal("hourly observer missed a streak that recovered before the hour ended")
	}
	record(f.runtimes[0], 110*time.Second, 499999, 0, 0)
	record(f.runtimes[0], 100*time.Second, 600000, 0, 0)
	record(f.runtimes[0], 80*time.Second, 600000, 0, 0)
	record(f.runtimes[1], 70*time.Second, 600000, 0, 0)
	held(false, "small and sibling-runtime runs cannot complete the streak")
	record(f.runtimes[0], 60*time.Second, 600000, 0, 0)
	held(true, "another third large low-cache run")

	dispatched := f.queue("dispatched", testutil.Cols{"dispatched_at": f.now})
	if _, err := f.svc.StartTask(t.Context(), util.MustParseUUID(dispatched)); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("claim dispatched before the hold could still start: %v", err)
	}
	queued := f.queue("queued", nil)
	row, err := f.svc.claimTask(t.Context(), util.MustParseUUID(f.agentID), rt, claimScope{})
	if err != nil || row != nil {
		t.Fatalf("held runtime claim: row=%v err=%v", row, err)
	}
	f.sweep(0)
	f.wantAt(1, "moves to sibling runtime on the same provider")
	rebound, err := f.svc.Queries.GetAgentTask(t.Context(), util.MustParseUUID(queued))
	if err != nil || rebound.RuntimeID != util.MustParseUUID(f.runtimes[1]) {
		t.Fatalf("queued task did not follow fallback: %v", err)
	}
	f.sweep(time.Hour)
	f.sweep(runtimeFallbackStable)
	f.wantAt(0, "returns after the hold expires and runtime is stable")
}

func TestRuntimeCacheDailyListPrice(t *testing.T) {
	f := newFallbackFixture(t, true)
	at := time.Date(2026, 12, 26, 17, 0, 0, 0, time.UTC)
	completed := at.Add(-time.Minute)
	id := f.queue("completed", testutil.Cols{"started_at": completed.Add(-time.Minute), "completed_at": completed})
	f.exec(`INSERT INTO task_usage (task_id, provider, model, input_tokens, cache_read_tokens, output_tokens)
	        VALUES ($1, 'claude', 'claude-sonnet-5-6', 600000, 100000, 10000)`, id)
	if err := f.svc.recordRuntimeCacheCost(t.Context(), at.In(time.FixedZone("ICT", 7*60*60))); err != nil {
		t.Fatal(err)
	}
	var usd float64
	err := f.pool.QueryRow(t.Context(), `SELECT value FROM metric_point
	        WHERE workspace_id = $1 AND scope_id = $2 AND metric = 'runtime_cache_low_hit_usd'
	          AND at = '2026-12-26'`, f.fx.WorkspaceID, f.runtimes[0]).Scan(&usd)
	if err != nil || math.Abs(usd-1.31) > 1e-10 {
		t.Fatalf("list price = %v, want 1.31, err=%v", usd, err)
	}
}
