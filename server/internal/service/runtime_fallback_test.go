package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// fallbackFixture is one agent with three ordered runtimes on three machines,
// on a clock the test moves. The third runtime is another CLI.
type fallbackFixture struct {
	t        *testing.T
	pool     *pgxpool.Pool
	fx       *testutil.Fixture
	svc      *TaskService
	now      time.Time
	agentID  string
	runtimes [3]string
}

func newFallbackFixture(t *testing.T, enabled bool) *fallbackFixture {
	t.Helper()
	pool := newResolveOriginatorPool(t)
	boot := testutil.New(pool, "", "")
	suffix := time.Now().UnixNano()
	owner := boot.User(t, "fallback-owner", fmt.Sprintf("fallback-%d@example.com", suffix))
	ws := boot.Workspace(t, "fallback", fmt.Sprintf("fallback-%d", suffix), testutil.Cols{
		"settings": fmt.Sprintf(`{"runtime_fallback_enabled": %t}`, enabled),
	})
	f := &fallbackFixture{t: t, pool: pool, fx: testutil.New(pool, ws, owner), now: time.Now()}
	f.fx.Member(t, ws, owner, "owner")
	for i, provider := range []string{"claude", "claude", "codex"} {
		f.runtimes[i] = f.fx.Runtime(t, fmt.Sprintf("machine-%d", i), testutil.Cols{
			"owner_id": owner, "visibility": "private", "provider": provider, "daemon_id": fmt.Sprintf("d%d-%d", i, suffix),
		})
	}
	f.agentID = f.fx.Agent(t, "fallback-agent", f.runtimes[0], testutil.Cols{
		"owner_id": owner, "max_concurrent_tasks": 5, "model": "model-0",
	})
	f.svc = &TaskService{Queries: db.New(pool), TxStarter: pool, Bus: events.New(), Now: func() time.Time { return f.now }}
	for i, rt := range f.runtimes {
		f.exec(`INSERT INTO agent_runtime_pool_member (agent_id, runtime_id, workspace_id, position, model, custom_args, authorized_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, f.agentID, rt, ws, i, fmt.Sprintf("model-%d", i), fmt.Sprintf(`["--entry=%d"]`, i), owner)
	}
	return f
}

func (f *fallbackFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func (f *fallbackFixture) setOnline(i int, online bool) {
	status := "offline"
	if online {
		status = "online"
	}
	f.exec(`UPDATE agent_runtime SET status = $2 WHERE id = $1`, f.runtimes[i], status)
}

// sweep advances the clock and runs only this fixture's agent: other packages
// share the database.
func (f *fallbackFixture) sweep(after time.Duration) {
	f.t.Helper()
	f.now = f.now.Add(after)
	rows, err := f.svc.Queries.ListRuntimeFallbackEntries(f.t.Context(), util.MustParseUUID(f.agentID))
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.svc.fallbackAgent(f.t.Context(), rows, f.now); err != nil {
		f.t.Logf("sweep: %v", err)
	}
}

// at is the position the agent is bound to.
func (f *fallbackFixture) at() int {
	f.t.Helper()
	var rt string
	if err := f.pool.QueryRow(context.Background(), `SELECT runtime_id::text FROM agent WHERE id = $1`, f.agentID).Scan(&rt); err != nil {
		f.t.Fatal(err)
	}
	for i, id := range f.runtimes {
		if id == rt {
			return i
		}
	}
	return -1
}

func (f *fallbackFixture) wantAt(want int, when string) {
	f.t.Helper()
	if got := f.at(); got != want {
		f.t.Fatalf("%s: agent is on entry %d, want %d", when, got, want)
	}
}

func (f *fallbackFixture) moves() (applied, logged int) {
	f.t.Helper()
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FILTER (WHERE applied), count(*) FILTER (WHERE NOT applied) FROM agent_runtime_move WHERE agent_id = $1`, f.agentID,
	).Scan(&applied, &logged); err != nil {
		f.t.Fatal(err)
	}
	return applied, logged
}

// logged is the target position and reason of the newest recorded move.
func (f *fallbackFixture) logged() (int, string) {
	f.t.Helper()
	last, err := f.svc.Queries.GetLastRuntimeMove(context.Background(), db.GetLastRuntimeMoveParams{AgentID: util.MustParseUUID(f.agentID)})
	if errors.Is(err, pgx.ErrNoRows) {
		return -1, ""
	}
	if err != nil {
		f.t.Fatal(err)
	}
	for i, id := range f.runtimes {
		if id == util.UUIDToString(last.ToRuntimeID) {
			return i, last.Reason
		}
	}
	return -1, last.Reason
}

func TestRuntimeFallbackLogOnlyRecordsOncePerOutage(t *testing.T) {
	f := newFallbackFixture(t, false)
	for range 2 {
		f.setOnline(0, true)
		f.sweep(30 * time.Second)
		f.setOnline(0, false)
		f.sweep(30 * time.Second)
		f.sweep(30 * time.Second)
	}
	f.wantAt(0, "log only")
	if applied, logged := f.moves(); applied != 0 || logged != 2 {
		t.Fatalf("moves = %d applied, %d logged; want 0 and one per outage (2)", applied, logged)
	}
}

func TestRuntimeFallbackLogOnlyPlan(t *testing.T) {
	for name, tt := range map[string]struct {
		prepare func(*fallbackFixture)
		want    int
		reason  string
	}{
		"offline goes to the next entry": {func(f *fallbackFixture) { f.setOnline(0, false) }, 1, RuntimeMoveOffline},
		"paused goes to the next entry": {func(f *fallbackFixture) {
			f.exec(`UPDATE agent_runtime SET paused_at = now() WHERE id = $1`, f.runtimes[0])
		}, 1, RuntimeMovePaused},
		"an unusable entry is skipped": {func(f *fallbackFixture) { f.setOnline(0, false); f.setOnline(1, false) }, 2, RuntimeMoveOffline},
		"all healthy stays":            {func(f *fallbackFixture) {}, -1, ""},
		"nothing usable stays": {func(f *fallbackFixture) {
			f.setOnline(0, false)
			f.setOnline(1, false)
			f.setOnline(2, false)
		}, -1, ""},
		"a better entry waits 10 minutes": {func(f *fallbackFixture) {
			f.exec(`UPDATE agent SET runtime_id = $2 WHERE id = $1`, f.agentID, f.runtimes[1])
			f.sweep(0)
			f.sweep(9*time.Minute + 29*time.Second)
		}, -1, ""},
		"a stable better entry wins": {func(f *fallbackFixture) {
			f.exec(`UPDATE agent SET runtime_id = $2 WHERE id = $1`, f.agentID, f.runtimes[1])
			f.sweep(0)
			f.sweep(9*time.Minute + 30*time.Second)
		}, 0, RuntimeMoveRecovered},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFallbackFixture(t, false)
			tt.prepare(f)
			f.sweep(30 * time.Second)
			if got, reason := f.logged(); got != tt.want || reason != tt.reason {
				t.Fatalf("recorded move to entry %d (%s), want %d (%s)", got, reason, tt.want, tt.reason)
			}
		})
	}
}
