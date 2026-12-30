package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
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

func (f *fallbackFixture) queue(status string, cols testutil.Cols) string {
	f.t.Helper()
	all := testutil.Cols{"runtime_id": f.runtimes[f.at()], "issue_id": f.fx.Issue(f.t, "fallback work"), "status": status}
	for k, v := range cols {
		all[k] = v
	}
	return f.fx.Task(f.t, f.agentID, all)
}

// sweep advances the clock and runs only this fixture's agent: other packages
// share the database.
func (f *fallbackFixture) sweep(after time.Duration) {
	f.t.Helper()
	f.now = f.now.Add(after)
	rows, err := f.svc.Queries.ListRuntimeFallbackEntries(f.t.Context(), db.ListRuntimeFallbackEntriesParams{
		AgentID: util.MustParseUUID(f.agentID), Now: pgtype.Timestamptz{Time: f.now, Valid: true}})
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.svc.fallbackAgent(f.t.Context(), rows, f.now); err != nil {
		f.t.Logf("sweep: %v", err)
	}
	f.svc.noticeExhaustedProviders(f.t.Context(), rows)
}

// at is the position the agent is bound to, or -1 without a runtime.
func (f *fallbackFixture) at() int {
	f.t.Helper()
	var rt string
	if err := f.pool.QueryRow(context.Background(), `SELECT COALESCE(runtime_id::text, '') FROM agent WHERE id = $1`, f.agentID).Scan(&rt); err != nil {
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

func TestRuntimeFallbackFollowsTheOrder(t *testing.T) {
	f := newFallbackFixture(t, true)
	task := f.queue("queued", nil)
	f.sweep(0)
	f.wantAt(0, "all healthy")

	f.setOnline(0, false)
	f.setOnline(1, false)
	f.sweep(30 * time.Second)
	f.wantAt(2, "first two offline")
	agent, err := f.svc.Queries.GetAgent(t.Context(), util.MustParseUUID(f.agentID))
	if err != nil {
		t.Fatal(err)
	}
	var args []string
	if err := json.Unmarshal(agent.CustomArgs, &args); err != nil || agent.Model.String != "model-2" || len(args) != 1 || args[0] != "--entry=2" {
		t.Fatalf("settings after move = %q %v (err %v), want those of entry 2", agent.Model.String, args, err)
	}
	claimed, err := f.svc.ClaimTaskForRuntime(t.Context(), util.MustParseUUID(f.runtimes[2]))
	if err != nil || claimed == nil || util.UUIDToString(claimed.ID) != task {
		t.Fatalf("entry 2 claimed %v (err %v), want the queued task", claimed, err)
	}
	f.exec(`UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1`, task)

	// Edits made while on an entry stay with that entry.
	f.exec(`UPDATE agent SET model = 'edited' WHERE id = $1`, f.agentID)
	f.setOnline(1, true)
	f.sweep(30 * time.Second)
	f.sweep(9 * time.Minute)
	f.wantAt(2, "entry 1 back for 9 minutes")
	f.setOnline(1, false) // a flap restarts the wait
	f.sweep(30 * time.Second)
	f.setOnline(1, true)
	f.sweep(30 * time.Second)
	f.sweep(9 * time.Minute)
	f.wantAt(2, "entry 1 flapped")
	f.sweep(time.Minute)
	f.wantAt(1, "entry 1 stable for 10 minutes")
	var kept string
	if err := f.pool.QueryRow(t.Context(), `SELECT model FROM agent_runtime_pool_member WHERE agent_id = $1 AND position = 2`, f.agentID).Scan(&kept); err != nil || kept != "edited" {
		t.Fatalf("entry 2 model = %q (err %v), want the edit", kept, err)
	}
}

func TestRuntimeFallbackLeavesPausedRuntime(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.exec(`UPDATE agent_runtime SET paused_at = now() WHERE id = $1`, f.runtimes[0])
	f.sweep(0)
	f.wantAt(1, "entry 0 paused")
}

func TestRuntimeFallbackStaysPut(t *testing.T) {
	for name, tt := range map[string]struct {
		prepare func(*fallbackFixture)
		want    int
	}{
		"no usable entry": {func(f *fallbackFixture) { f.setOnline(1, false); f.setOnline(2, false) }, 0},
		"runtime outside the list": {func(f *fallbackFixture) {
			f.exec(`DELETE FROM agent_runtime_pool_member WHERE runtime_id = $1`, f.runtimes[0])
		}, 0},
		"no list": {func(f *fallbackFixture) {
			f.exec(`DELETE FROM agent_runtime_pool_member WHERE agent_id = $1`, f.agentID)
		}, 0},
		"a person chose this runtime": {func(f *fallbackFixture) {
			f.exec(`INSERT INTO agent_runtime_move (agent_id, workspace_id, to_runtime_id, reason, applied) VALUES ($1, $2, $3, 'manual', true)`, f.agentID, f.fx.WorkspaceID, f.runtimes[0])
		}, 0},
		"a task is being prepared": {func(f *fallbackFixture) {
			f.queue("dispatched", testutil.Cols{"dispatched_at": testutil.Raw("now()"), "prepare_lease_expires_at": testutil.Raw("now() + interval '1 minute'")})
		}, 0},
		"access to the next entry was revoked": {func(f *fallbackFixture) {
			other := f.fx.User(f.t, "new-owner", fmt.Sprintf("new-owner-%d@example.com", time.Now().UnixNano()))
			f.exec(`UPDATE agent_runtime SET owner_id = $2 WHERE id = $1`, f.runtimes[1], other)
		}, 2},
		"the person who saved the list left": {func(f *fallbackFixture) {
			f.exec(`DELETE FROM member WHERE workspace_id = $1 AND user_id = $2`, f.fx.WorkspaceID, f.fx.UserID)
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFallbackFixture(t, true)
			tt.prepare(f)
			queued := f.queue("queued", nil)
			f.setOnline(0, false)
			f.sweep(30 * time.Second)
			f.wantAt(tt.want, name)
			var rt string
			if err := f.pool.QueryRow(t.Context(), `SELECT runtime_id::text FROM agent_task_queue WHERE id = $1`, queued).Scan(&rt); err != nil || rt != f.runtimes[tt.want] {
				t.Fatalf("queued task is on %s (err %v), want it with the agent", rt, err)
			}
		})
	}
}

// A task handed to a machine that died before starting it runs elsewhere, and
// the dead machine can no longer start it.
func TestRuntimeFallbackRequeuesUndeliveredTask(t *testing.T) {
	f := newFallbackFixture(t, true)
	at := pgtype.Timestamptz{Time: time.Now().Add(-5 * time.Minute).Truncate(time.Microsecond), Valid: true}
	task := f.queue("dispatched", testutil.Cols{"dispatched_at": at.Time, "prepare_lease_expires_at": testutil.Raw("now() - interval '4 minutes'")})
	f.setOnline(0, false)
	f.sweep(30 * time.Second)
	f.wantAt(1, "machine died before the start")
	if _, err := f.svc.StartTaskForClaim(t.Context(), db.LockAgentTaskStartClaimParams{
		ID: util.MustParseUUID(task), RuntimeID: util.MustParseUUID(f.runtimes[0]), DispatchedAt: at,
	}); err == nil {
		t.Fatal("the dead machine could still start the task")
	}
	claimed, err := f.svc.ClaimTaskForRuntime(t.Context(), util.MustParseUUID(f.runtimes[1]))
	if err != nil || claimed == nil || util.UUIDToString(claimed.ID) != task {
		t.Fatalf("entry 1 claimed %v (err %v), want the task", claimed, err)
	}
}

// A project folder lives on one machine. After an automatic move its tasks wait
// for that machine; other work goes on, and a person's choice is not held back.
func TestRuntimeFallbackHoldsLocalFolderWork(t *testing.T) {
	f := newFallbackFixture(t, true)
	project := f.fx.Insert(t, "project", testutil.Cols{"workspace_id": f.fx.WorkspaceID, "title": "folder project"})
	f.exec(`INSERT INTO project_resource (project_id, workspace_id, resource_type, resource_ref)
		SELECT $1, $2, 'local_directory', jsonb_build_object('local_path', '/work', 'daemon_id', daemon_id) FROM agent_runtime WHERE id = $3`,
		project, f.fx.WorkspaceID, f.runtimes[0])
	folder := f.queue("queued", testutil.Cols{"priority": 9})
	f.exec(`UPDATE issue SET project_id = $2 WHERE id = (SELECT issue_id FROM agent_task_queue WHERE id = $1)`, folder, project)
	other := f.queue("queued", nil)
	claim := func(entry int) string {
		t.Helper()
		task, err := f.svc.ClaimTaskForRuntime(t.Context(), util.MustParseUUID(f.runtimes[entry]))
		if err != nil {
			t.Fatal(err)
		}
		if task == nil {
			return ""
		}
		return util.UUIDToString(task.ID)
	}
	f.setOnline(0, false)
	f.sweep(30 * time.Second)
	f.wantAt(1, "folder machine offline")
	if got := claim(1); got != other {
		t.Fatalf("entry 1 claimed %q, want the task without a folder (%s)", got, other)
	}
	if got := claim(1); got != "" {
		t.Fatalf("entry 1 claimed %q, want the folder task to wait", got)
	}
	f.exec(`INSERT INTO agent_runtime_move (agent_id, created_at, workspace_id, to_runtime_id, reason, applied)
		VALUES ($1, $2, $3, $4, 'manual', true)`, f.agentID, f.now.Add(time.Second), f.fx.WorkspaceID, f.runtimes[1])
	if got := claim(1); got != folder {
		t.Fatalf("after a manual choice entry 1 claimed %q, want the folder task", got)
	}
}

// Runs left on a lost machine do not use up the agent's limit on the backup.
// They count again once that machine is back, so the limit holds from then on.
func TestRuntimeFallbackLostRunsFreeTheLimit(t *testing.T) {
	for _, limit := range []int{1, 3} {
		t.Run(fmt.Sprintf("limit %d", limit), func(t *testing.T) {
			f := newFallbackFixture(t, true)
			f.exec(`UPDATE agent SET max_concurrent_tasks = $2 WHERE id = $1`, f.agentID, limit)
			for range limit {
				f.queue("running", testutil.Cols{"started_at": testutil.Raw("now()")})
			}
			for range limit + 1 {
				f.queue("queued", nil)
			}
			f.setOnline(0, false)
			f.sweep(30 * time.Second)
			f.wantAt(1, "machine lost with the agent at its limit")
			claim := func() bool {
				t.Helper()
				task, err := f.svc.ClaimTaskForRuntime(t.Context(), util.MustParseUUID(f.runtimes[1]))
				if err != nil {
					t.Fatal(err)
				}
				return task != nil
			}
			f.setOnline(0, true)
			if claim() {
				t.Fatal("claimed while the old machine is online with its runs active")
			}
			f.setOnline(0, false)
			for i := range limit {
				if !claim() {
					t.Fatalf("queued task %d was not claimed on the backup", i)
				}
			}
			if claim() {
				t.Fatal("claimed more than the limit on the backup")
			}
		})
	}
}

func TestRuntimeFallbackUsesApprovedOrderRevision(t *testing.T) {
	for _, mode := range []string{"off", "log"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("MULTICA_CONFIG_WRITE_MODE", mode)
			f := newFallbackFixture(t, true)
			ctx := t.Context()
			agentID, ownerID := util.MustParseUUID(f.agentID), util.MustParseUUID(f.fx.UserID)
			earlier := f.now.Add(-time.Minute)
			taskID := f.queue("failed", testutil.Cols{"failure_reason": "agent_error.provider_quota_limit", "completed_at": earlier})
			order := []pgtype.UUID{util.MustParseUUID(f.runtimes[0]), util.MustParseUUID(f.runtimes[1]), util.MustParseUUID(f.runtimes[2])}
			legacyRows, err := f.svc.Queries.ListRuntimeFallbackEntries(ctx, db.ListRuntimeFallbackEntriesParams{
				AgentID: agentID, Now: pgtype.Timestamptz{Time: f.now, Valid: true},
			})
			if err != nil || len(legacyRows) != 3 {
				t.Fatalf("sample legacy plan: %v", err)
			}
			changes, err := json.Marshal(map[string]any{"runtime_order": order, "agent_owner_id": ownerID})
			if err != nil {
				t.Fatal(err)
			}
			approvalID := util.MustParseUUID(f.fx.Insert(t, "agent_config_proposal", testutil.Cols{
				"workspace_id": f.fx.WorkspaceID, "target_agent_id": f.agentID, "requester_agent_id": f.agentID,
				"task_id": taskID, "source_id": f.agentID, "source_kind": "comment", "reason": "Reauthorize",
				"operation": "agent.runtime-order.update.v1", "input_digest": "fixture", "request_key": "runtime-proof",
				"changes": string(changes), "before_hash": "fixture", "status": "applied", "applied_by": f.fx.UserID, "applied_at": earlier,
			}))
			if err := f.svc.runInTx(ctx, func(q *db.Queries) error {
				a, err := q.GetAgentForUpdate(ctx, agentID)
				if err != nil {
					return err
				}
				return ApplyApprovedRuntimeOrder(ctx, q, a, order, approvalID, ownerID)
			}); err != nil {
				t.Fatal(err)
			}
			f.now = f.now.Add(time.Second)
			rows, err := f.svc.Queries.ListRuntimeFallbackEntries(ctx, db.ListRuntimeFallbackEntriesParams{
				AgentID: agentID, Now: pgtype.Timestamptz{Time: f.now, Valid: true},
			})
			if err != nil {
				t.Fatal(err)
			}
			from, to, reason, ok := planRuntimeFallback(rows, f.now)
			if !ok || reason != RuntimeMoveExhausted || to.RuntimeID != order[2] {
				t.Fatal("quota fallback did not plan the approved non-exhausted runtime")
			}
			move := db.InsertRuntimeMoveParams{AgentID: agentID, WorkspaceID: from.WorkspaceID,
				FromRuntimeID: from.RuntimeID, ToRuntimeID: to.RuntimeID, Reason: reason,
				Applied: true, CreatedAt: pgtype.Timestamptz{Time: f.now, Valid: true}}
			if err := f.svc.applyRuntimeFallback(ctx, legacyRows[2], move); !errors.Is(err, errFallbackStale) {
				t.Fatalf("a plan sampled before approval should be discarded, got %v", err)
			}
			f.exec("UPDATE agent SET model = 'changed-during-plan' WHERE id = $1", f.agentID)
			if err := f.svc.applyRuntimeFallback(ctx, to, move); err != nil {
				t.Fatalf("model edit should keep quota fallback working: %v", err)
			}
			f.wantAt(2, "quota fallback after model edit")
			f.exec("UPDATE agent_task_queue SET failure_reason = NULL WHERE id = $1", taskID)
			f.setOnline(2, false)
			f.sweep(30 * time.Second)
			f.wantAt(0, "offline fallback after leaving the edited entry")
			got, err := f.svc.Queries.GetAgent(ctx, agentID)
			if err != nil || got.Model.String != "changed-during-plan" {
				t.Fatalf("restore edited model: %q, %v", got.Model.String, err)
			}
		})
	}
}
