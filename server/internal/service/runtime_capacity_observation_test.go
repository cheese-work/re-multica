package service

import (
	"bytes"
	"context"
	"github.com/jackc/pgx/v5/pgtype"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestRuntimeCapacityObservation(t *testing.T) {
	f := newFallbackFixture(t, true)
	waiting := f.queue("queued", nil)
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	peerActive, peerMax := int64(1), 2
	reads := 0
	slots := func(_ context.Context, runtime db.AgentRuntime) RuntimeSlotReport {
		reads++
		switch util.UUIDToString(runtime.ID) {
		case f.runtimes[0]:
			return RuntimeSlotReport{Active: 4, Max: 4}
		case f.runtimes[1]:
			return RuntimeSlotReport{Active: peerActive, Max: peerMax}
		default:
			return RuntimeSlotReport{Active: 0, Max: 3}
		}
	}
	check := func(taskID, want string) {
		t.Helper()
		logs.Reset()
		if err := f.svc.ObserveRuntimeCapacity(t.Context(), slots); err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, `"task_id":"`+taskID+`"`) && strings.Contains(line, `"reason":"`+want+`"`) {
				return
			}
		}
		t.Fatalf("task %s missing %s in %s", taskID, want, &logs)
	}

	if err := f.svc.ObserveRuntimeCapacity(t.Context(), slots); err != nil || reads != 0 || logs.Len() != 0 {
		t.Fatalf("observation with setting absent read %d slot samples and logged %q, err = %v", reads, &logs, err)
	}
	f.exec(`UPDATE workspace SET settings = settings || '{"runtime_capacity_spill_observe":true}' WHERE id = (SELECT workspace_id FROM agent WHERE id=$1)`, f.agentID)
	check(waiting, "eligible")
	if !strings.Contains(logs.String(), `"target_runtime_id":"`+f.runtimes[1]+`"`) {
		t.Fatalf("observed wrong peer: %s", &logs)
	}
	peerActive = 2
	check(waiting, "peer_full")
	peerMax = 0
	check(waiting, "peer_capacity_unknown")
	peerActive, peerMax = 1, 2
	f.exec(`UPDATE agent_runtime_pool_member SET position=3 WHERE agent_id=$1 AND runtime_id=$2`, f.agentID, f.runtimes[0])
	check(waiting, "no_later_same_provider_peer")
	f.exec(`UPDATE agent_runtime_pool_member SET position=0 WHERE agent_id=$1 AND runtime_id=$2`, f.agentID, f.runtimes[0])
	f.exec(`UPDATE agent_runtime_pool_member SET granted_tags='{role:deploy}', exclusive_tags='{role:deploy}'
		WHERE agent_id=$1 AND runtime_id=$2`, f.agentID, f.runtimes[1])
	check(waiting, "peer_restricted")
	f.exec(`UPDATE agent_runtime_pool_member SET granted_tags='{}', exclusive_tags='{}'
		WHERE agent_id=$1 AND runtime_id=$2`, f.agentID, f.runtimes[1])
	pinned := f.queue("queued", map[string]any{"session_id": "saved-session"})
	check(pinned, "session_or_workdir")
	prior := f.queue("completed", map[string]any{"session_id": "previous-session"})
	afterSession := f.queue("queued", nil)
	f.exec(`UPDATE agent_task_queue SET issue_id=(SELECT issue_id FROM agent_task_queue WHERE id=$1) WHERE id=$2`, prior, afterSession)
	check(afterSession, "session_or_workdir")
	started := f.queue("running", nil)
	f.exec(`INSERT INTO agent_runtime_move (agent_id, workspace_id, from_runtime_id, to_runtime_id, reason, applied)
		SELECT id, workspace_id, runtime_id, runtime_id, 'manual', true FROM agent WHERE id=$1`, f.agentID)
	check(waiting, "manual_hold")
	if strings.Contains(logs.String(), started) {
		t.Fatal("running task appeared in queued observations")
	}
	f.wantAt(0, "after observation")
	var status, runtime string
	if err := f.pool.QueryRow(t.Context(), "SELECT status, runtime_id::text FROM agent_task_queue WHERE id=$1", waiting).Scan(&status, &runtime); err != nil {
		t.Fatal(err)
	}
	if status != "queued" || runtime != f.runtimes[0] {
		t.Fatalf("observation changed queue row to %s on %s", status, runtime)
	}
}

func TestRuntimeCapacityObservationLeavesConcurrentClaimsOnSource(t *testing.T) {
	f := newFallbackFixture(t, true)
	waiting := f.queue("queued", nil)
	f.exec(`UPDATE workspace SET settings = settings || '{"runtime_capacity_spill_observe":true}' WHERE id = (SELECT workspace_id FROM agent WHERE id=$1)`, f.agentID)
	slots := func(_ context.Context, rt db.AgentRuntime) RuntimeSlotReport {
		if util.UUIDToString(rt.ID) == f.runtimes[0] {
			return RuntimeSlotReport{Active: 2, Max: 2}
		}
		return RuntimeSlotReport{Active: 0, Max: 2}
	}
	var done sync.WaitGroup
	done.Go(func() {
		if err := f.svc.ObserveRuntimeCapacity(t.Context(), slots); err != nil {
			t.Error(err)
		}
	})
	for i, runtime := range f.runtimes[:2] {
		done.Go(func() {
			row, err := f.svc.ClaimTaskForRuntime(t.Context(), util.MustParseUUID(runtime))
			switch {
			case err != nil:
				t.Error(err)
			case i == 0 && (row == nil || util.UUIDToString(row.ID) != waiting):
				t.Errorf("source claim = %v, want task %s", row, waiting)
			case i == 1 && row != nil:
				t.Errorf("peer claimed task %s during observation", util.UUIDToString(row.ID))
			}
		})
	}
	done.Wait()
	f.wantAt(0, "after concurrent claims")
}

func TestCapacitySpillMovesOneQueuedRun(t *testing.T) {
	f := newFallbackFixture(t, true)
	first := f.queue("queued", nil)
	second := f.queue("queued", nil)
	enableCapacitySpill(f)
	report := func(_ context.Context, rt db.AgentRuntime) RuntimeSlotReport {
		switch util.UUIDToString(rt.ID) {
		case f.runtimes[0]:
			return RuntimeSlotReport{Active: 2, Max: 2}
		case f.runtimes[1]:
			return RuntimeSlotReport{Active: 1, Max: 2}
		default:
			return RuntimeSlotReport{Active: 0, Max: 0} // An unrelated runtime has no slot report.
		}
	}
	for range 2 {
		if err := f.svc.ObserveRuntimeCapacity(t.Context(), report); err != nil {
			t.Fatal(err)
		}
	}
	f.wantAt(0, "after spill")
	claimed, err := f.svc.ClaimTaskForRuntime(t.Context(), util.MustParseUUID(f.runtimes[1]))
	if err != nil || claimed == nil || util.UUIDToString(claimed.ID) != first {
		t.Fatalf("target claim = %v, %v, want %s", claimed, err, first)
	}
	remaining, err := f.svc.Queries.GetAgentTask(t.Context(), util.MustParseUUID(second))
	if err != nil || util.UUIDToString(remaining.RuntimeID) != f.runtimes[0] {
		t.Fatalf("second run did not stay on source: %v, %v", remaining, err)
	}
}

func enableCapacitySpill(f *fallbackFixture) {
	f.exec(`UPDATE workspace SET settings = settings || '{"runtime_capacity_spill_enabled":true}' WHERE id = $1`, f.fx.WorkspaceID)
}

func TestCapacitySpillSkipsUnsafeRuns(t *testing.T) {
	for _, name := range []string{"disabled", "workspace stopped", "both full", "invalid limit", "unknown source", "expired report", "failed query", "saved session", "saved folder", "manual hold", "unlisted peer"} {
		t.Run(name, func(t *testing.T) {
			f := newFallbackFixture(t, true)
			if name != "disabled" {
				enableCapacitySpill(f)
			} else {
				f.exec(`UPDATE workspace SET settings = '{"runtime_capacity_spill_observe":true}' WHERE id = $1`, f.fx.WorkspaceID)
			}
			cols := testutil.Cols{}
			switch name {
			case "workspace stopped":
				f.exec(`UPDATE workspace SET stopped = true WHERE id = $1`, f.fx.WorkspaceID)
			case "failed query":
				// The existing order query rejects malformed provider hold metadata.
				f.exec(`UPDATE agent_runtime SET metadata = '{"provider_hold_since":"invalid"}' WHERE id = $1`, f.runtimes[1])
			case "saved session":
				cols["session_id"] = "saved"
			case "saved folder":
				cols["work_dir"] = "/tmp/project"
			case "manual hold":
				f.exec(`INSERT INTO agent_runtime_move (agent_id, workspace_id, from_runtime_id, to_runtime_id, reason, applied)
					SELECT id, workspace_id, runtime_id, runtime_id, 'manual', true FROM agent WHERE id=$1`, f.agentID)
			case "unlisted peer":
				f.exec(`DELETE FROM agent_runtime_pool_member WHERE agent_id = $1 AND runtime_id = $2`, f.agentID, f.runtimes[1])
			}
			task := f.queue("queued", cols)
			peerReads := 0
			err := f.svc.ObserveRuntimeCapacity(t.Context(), func(_ context.Context, rt db.AgentRuntime) RuntimeSlotReport {
				switch util.UUIDToString(rt.ID) {
				case f.runtimes[0]:
					if name == "unknown source" {
						return RuntimeSlotReport{Active: 0, Max: 0}
					}
					return RuntimeSlotReport{Active: 2, Max: 2}
				case f.runtimes[1]:
					peerReads++
					switch {
					case name == "both full":
						return RuntimeSlotReport{Active: 2, Max: 2}
					case name == "invalid limit":
						return RuntimeSlotReport{Active: 0, Max: 0}
					case name == "expired report" && peerReads > 1:
						return RuntimeSlotReport{Active: 0, Max: 0}
					}
				}
				return RuntimeSlotReport{Active: 0, Max: 2}
			})
			if (err != nil) != (name == "failed query") {
				t.Fatalf("observation error = %v", err)
			}
			row, err := f.svc.Queries.GetAgentTask(t.Context(), util.MustParseUUID(task))
			if err != nil || row.RuntimeID != util.MustParseUUID(f.runtimes[0]) || row.CapacitySpilledAt.Valid {
				t.Fatalf("unsafe move: runtime %v, moved %v, err %v", row.RuntimeID, row.CapacitySpilledAt.Valid, err)
			}
		})
	}
}

func TestCapacitySpillConcurrentClaims(t *testing.T) {
	f := newFallbackFixture(t, true)
	enableCapacitySpill(f)
	task := util.MustParseUUID(f.queue("queued", nil))
	var done sync.WaitGroup
	claims := make(chan db.AgentTaskQueue, 2)
	done.Go(func() {
		if err := f.svc.ObserveRuntimeCapacity(t.Context(), capacitySpillReports(f)); err != nil {
			t.Error(err)
		}
	})
	for _, rt := range f.runtimes[:2] {
		done.Go(func() {
			row, err := f.svc.ClaimTaskForRuntime(t.Context(), util.MustParseUUID(rt))
			if err != nil {
				t.Error(err)
			}
			if row != nil {
				claims <- *row
			}
		})
	}
	done.Wait()
	// Both polls may beat the reassignment (destination sees no candidate,
	// source loses its row). Poll the destination again in that case.
	if len(claims) == 0 {
		row, err := f.svc.ClaimTaskForRuntime(t.Context(), util.MustParseUUID(f.runtimes[1]))
		if err != nil || row == nil {
			t.Fatalf("replay target claim = %v, %v", row, err)
		}
		claims <- *row
	}
	if len(claims) != 1 || (<-claims).ID != task {
		t.Fatal("expected exactly one claim for the queued run")
	}
}

func TestCapacitySpillSurvivesFallbackAndRequeue(t *testing.T) {
	f := newFallbackFixture(t, true)
	enableCapacitySpill(f)
	ctx := t.Context()
	task := util.MustParseUUID(f.queue("queued", nil))
	source, target := util.MustParseUUID(f.runtimes[0]), util.MustParseUUID(f.runtimes[1])
	if err := f.svc.ObserveRuntimeCapacity(ctx, capacitySpillReports(f)); err != nil {
		t.Fatal(err)
	}
	f.setOnline(0, false)
	f.setOnline(1, false)
	f.sweep(time.Minute)
	f.wantAt(2, "after ordinary fallback")
	f.setOnline(1, true)
	claimed, err := f.svc.ClaimTaskForRuntime(ctx, target)
	if err != nil || claimed == nil || claimed.ID != task {
		t.Fatalf("claim after fallback = %v, %v", claimed, err)
	}
	queued, err := f.svc.RequeueTaskAfterClaimFailure(ctx, *claimed)
	if err != nil || queued == nil || queued.RuntimeID != target || queued.CapacitySpillFromRuntimeID != source {
		t.Fatalf("failed claim returned to wrong runtime: %v, %v", queued, err)
	}
}

func TestCapacitySpillReturnsQueuedRun(t *testing.T) {
	for _, name := range []string{"offline", "paused", "removed"} {
		t.Run(name, func(t *testing.T) {
			f := newFallbackFixture(t, false)
			enableCapacitySpill(f)
			ctx := t.Context()
			task := util.MustParseUUID(f.queue("queued", nil))
			current, peer := util.MustParseUUID(f.runtimes[0]), util.MustParseUUID(f.runtimes[1])
			if err := f.svc.ObserveRuntimeCapacity(ctx, capacitySpillReports(f)); err != nil {
				t.Fatal(err)
			}
			row, err := f.svc.Queries.GetAgentTask(ctx, task)
			if err != nil || row.RuntimeID != peer {
				t.Fatalf("initial spill: runtime %v, err %v", row.RuntimeID, err)
			}
			switch name {
			case "offline":
				f.setOnline(1, false)
				f.exec("UPDATE agent_runtime SET last_seen_at = now() - interval '1 hour' WHERE id = $1", peer)
				f.exec("UPDATE agent_task_queue SET created_at = now() - interval '1 hour' WHERE id = $1", task)
				expired, err := f.svc.ExpireStaleQueuedTasks(ctx, db.ExpireStaleQueuedTasksParams{ReconnectGraceSecs: 60, MaxPerTick: 1000})
				if err != nil {
					t.Fatal(err)
				}
				for _, expiredTask := range expired {
					if expiredTask.ID == task {
						t.Fatal("expiry failed a spill before it could return")
					}
				}
			case "paused":
				f.exec("UPDATE agent_runtime SET paused_at = now() WHERE id = $1", peer)
			case "removed":
				f.exec("DELETE FROM agent_runtime_pool_member WHERE agent_id = $1 AND runtime_id = $2", f.agentID, peer)
				claim, err := f.svc.ClaimTaskForRuntime(ctx, peer)
				if err != nil || claim != nil {
					t.Fatalf("removed peer claim = %v, %v", claim, err)
				}
			}
			f.exec("UPDATE workspace SET settings = '{}' WHERE id = $1", f.fx.WorkspaceID)
			if err := f.svc.ObserveRuntimeCapacity(ctx, capacitySpillReports(f)); err != nil {
				t.Fatal(err)
			}
			if name == "offline" {
				// Restoring capacity and enabling spill again cannot move the same run twice.
				f.setOnline(1, true)
				enableCapacitySpill(f)
				if err := f.svc.ObserveRuntimeCapacity(ctx, capacitySpillReports(f)); err != nil {
					t.Fatal(err)
				}
			}
			claimed, err := f.svc.ClaimTaskForRuntime(ctx, current)
			if err != nil || claimed == nil || claimed.ID != task {
				t.Fatalf("current runtime claim = %v, %v, want %s", claimed, err, util.UUIDToString(task))
			}
			if claimed.CapacitySpillFromRuntimeID.Valid || !claimed.CapacitySpilledAt.Valid {
				t.Fatal("returned run must use ordinary routing and retain its once-only marker")
			}
		})
	}
}

func TestCapacitySpillRuntimeLocksAllowEnqueue(t *testing.T) {
	f := newFallbackFixture(t, true)
	enableCapacitySpill(f)
	ctx := t.Context()
	move := capacitySpill{
		task: util.MustParseUUID(f.queue("queued", nil)), agent: util.MustParseUUID(f.agentID),
		source: util.MustParseUUID(f.runtimes[0]), target: util.MustParseUUID(f.runtimes[1]),
	}
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT id FROM agent WHERE id = $1 FOR UPDATE", move.agent); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- f.svc.spillQueuedRun(ctx, util.MustParseUUID(f.fx.WorkspaceID), move, capacitySpillReports(f))
	}()
	if f.waitBlockedBy(tx.Conn().PgConn().PID(), done) == 0 {
		t.Fatal("spill did not wait for the agent while holding the runtime rows")
	}
	if _, err := tx.Exec(ctx, "SELECT id FROM agent_runtime WHERE id = $1 FOR KEY SHARE", move.source); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	row, err := f.svc.Queries.GetAgentTask(ctx, move.task)
	if err != nil || row.RuntimeID != move.target {
		t.Fatalf("move after releasing the enqueue lock = %v, %v", row.RuntimeID, err)
	}
}

func capacitySpillReports(f *fallbackFixture) func(context.Context, db.AgentRuntime) RuntimeSlotReport {
	return func(_ context.Context, rt db.AgentRuntime) RuntimeSlotReport {
		if util.UUIDToString(rt.ID) == f.runtimes[0] {
			return RuntimeSlotReport{Active: 2, Max: 2}
		}
		return RuntimeSlotReport{Active: 1, Max: 2}
	}
}

func TestCapacityPressure(t *testing.T) {
	f := newFallbackFixture(t, true)
	id := f.queue("queued", nil)
	enableCapacitySpill(f)
	source, peer := RuntimeSlotReport{Max: 2, Reason: "low_disk", PausedSeconds: 179}, RuntimeSlotReport{Max: 2}
	check := func(want int) {
		t.Helper()
		err := f.svc.ObserveRuntimeCapacity(t.Context(), func(_ context.Context, rt db.AgentRuntime) RuntimeSlotReport {
			switch util.UUIDToString(rt.ID) {
			case f.runtimes[0]:
				return source
			case f.runtimes[1]:
				return peer
			}
			return RuntimeSlotReport{}
		})
		if err != nil {
			t.Fatal(err)
		}
		task, err := f.svc.Queries.GetAgentTask(t.Context(), util.MustParseUUID(id))
		if err != nil || util.UUIDToString(task.RuntimeID) != f.runtimes[want] {
			t.Fatalf("wanted machine %d, got %v (%v)", want, task.RuntimeID, err)
		}
		if want == 1 && !strings.Contains(string(task.Context), "low_disk") {
			t.Fatal("missing move reason")
		}
	}
	check(0)
	source.PausedSeconds++
	peer.Reason = "low_memory"
	check(0)
	source.Reason = ""
	source.Active = 2
	peer.Reason = "low_disk"
	check(0)
	source.Active = 0
	source.Reason = "low_disk"
	peer.Reason = ""
	check(1)
	check(1)
}

func TestCapacityContinuation(t *testing.T) {
	f := newFallbackFixture(t, true)
	enableCapacitySpill(f)
	project := f.fx.Insert(t, "project", testutil.Cols{"workspace_id": f.fx.WorkspaceID, "title": "application"})
	f.exec(`INSERT INTO project_resource (project_id,workspace_id,resource_type,resource_ref) VALUES ($1,$2,'github_repo','{"url":"https://github.com/sample/repo"}')`, project, f.fx.WorkspaceID)
	issue := f.fx.Issue(t, "follow up")
	f.exec("UPDATE issue SET project_id=$1 WHERE id=$2", project, issue)
	f.queue("completed", testutil.Cols{"issue_id": issue, "session_id": "previous", "work_dir": "/ws/task/workdir"})
	id := f.queue("queued", testutil.Cols{"issue_id": issue})
	source := util.MustParseUUID(f.runtimes[0])
	probe := NextCheckout(t.Context(), f.svc.Queries, source, pgtype.UUID{})
	if probe == nil {
		t.Fatal("missing checkout request")
	}
	var proof *protocol.CheckoutProof
	check := func(want int) {
		t.Helper()
		err := f.svc.ObserveRuntimeCapacity(t.Context(), func(_ context.Context, rt db.AgentRuntime) RuntimeSlotReport {
			if rt.ID == source {
				return RuntimeSlotReport{Max: 2, Reason: protocol.LowMemory, PausedSeconds: 180, Checkouts: &protocol.CheckoutReports{f.runtimes[0]: {Proof: proof}}}
			}
			return RuntimeSlotReport{Max: 2}
		})
		if err != nil {
			t.Fatal(err)
		}
		task, err := f.svc.Queries.GetAgentTask(t.Context(), util.MustParseUUID(id))
		if err != nil || util.UUIDToString(task.RuntimeID) != f.runtimes[want] || task.ForceFreshSession != (want == 1) {
			t.Fatalf("want %d, got %v fresh %v err %v", want, task.RuntimeID, task.ForceFreshSession, err)
		}
		if want == 0 && !strings.Contains(string(task.Context), "checkout_unverified") {
			t.Fatal("missing wait reason")
		}
		if want == 1 && !strings.Contains(string(task.Context), proof.SHA) {
			t.Fatal("missing pushed commit")
		}
	}
	check(0)
	proof = &protocol.CheckoutProof{Key: "another task", SHA: strings.Repeat("a", 40), Branch: "topic"}
	check(0)
	proof.Key = probe.Key
	check(0)
	proof.RemoteVerified = true
	check(1)
}

func TestCapacityDirtyOldest(t *testing.T) {
	f := newFallbackFixture(t, true)
	enableCapacitySpill(f)
	project := f.fx.Insert(t, "project", testutil.Cols{"workspace_id": f.fx.WorkspaceID, "title": "app"})
	f.exec(`INSERT INTO project_resource (project_id,workspace_id,resource_type,resource_ref) VALUES ($1,$2,'github_repo','{"url":"https://github.com/sample/repo"}')`, project, f.fx.WorkspaceID)
	queue := func(name string) string {
		issue := f.fx.Issue(t, name)
		f.exec("UPDATE issue SET project_id=$1 WHERE id=$2", project, issue)
		f.queue("completed", testutil.Cols{"issue_id": issue, "session_id": name, "work_dir": name})
		return f.queue("queued", testutil.Cols{"issue_id": issue})
	}
	dirty, clean := queue("dirty"), queue("clean")
	cleanTask, err := f.svc.Queries.GetAgentTask(t.Context(), util.MustParseUUID(clean))
	if err != nil {
		t.Fatal(err)
	}
	// Two prior sessions in the same workdir still need just one proof.
	f.queue("completed", testutil.Cols{"issue_id": cleanTask.IssueID, "session_id": "earlier", "work_dir": "clean"})
	source := util.MustParseUUID(f.runtimes[0])
	var cursor pgtype.UUID
	next := func() *protocol.CheckoutProbe {
		return NextCheckout(t.Context(), f.svc.Queries, source, cursor)
	}
	first := next()
	if first == nil || first.WorkDir != "dirty" {
		t.Fatalf("first=%+v", first)
	}
	// No proof for the dirty checkout.
	cursor = util.MustParseUUID(first.TaskID)
	second := next()
	if second == nil || second.WorkDir != "clean" {
		t.Fatalf("dirty checkout starved later work: %+v", second)
	}
	proof := &protocol.CheckoutProof{Key: second.Key, Branch: "topic", SHA: strings.Repeat("a", 40), RemoteVerified: true}
	err = f.svc.ObserveRuntimeCapacity(t.Context(), func(_ context.Context, rt db.AgentRuntime) RuntimeSlotReport {
		if rt.ID == source {
			return RuntimeSlotReport{Max: 2, Reason: protocol.LowDisk, PausedSeconds: 181, Checkouts: &protocol.CheckoutReports{f.runtimes[0]: {Proof: proof}}}
		}
		return RuntimeSlotReport{Max: 2}
	})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{dirty: f.runtimes[0], clean: f.runtimes[1]} {
		task, err := f.svc.Queries.GetAgentTask(t.Context(), util.MustParseUUID(id))
		if err != nil || util.UUIDToString(task.RuntimeID) != want {
			t.Fatalf("task %s wanted %s: %v", id, want, err)
		}
	}
}

func TestCapacitySpillProviderSaverAdmission(t *testing.T) {
	for _, mode := range []string{"saver", "stop"} {
		t.Run(mode, func(t *testing.T) {
			f := newFallbackFixture(t, true)
			enableCapacitySpill(f)
			f.limit("claude", mode, f.now.Add(time.Hour))
			low := f.queue("queued", testutil.Cols{"priority": 1})
			urgent := f.queue("queued", testutil.Cols{"priority": 4})
			report := func(_ context.Context, rt db.AgentRuntime) RuntimeSlotReport {
				if rt.ID == util.MustParseUUID(f.runtimes[0]) {
					return RuntimeSlotReport{Active: 2, Max: 2}
				}
				return RuntimeSlotReport{Max: 2}
			}
			if err := f.svc.ObserveRuntimeCapacity(t.Context(), report); err != nil {
				t.Fatal(err)
			}
			wantUrgent := f.runtimes[0]
			if mode == "saver" {
				wantUrgent = f.runtimes[1]
			}
			for task, want := range map[string]string{low: f.runtimes[0], urgent: wantUrgent} {
				got, err := f.svc.Queries.GetAgentTask(t.Context(), util.MustParseUUID(task))
				if err != nil || util.UUIDToString(got.RuntimeID) != want {
					t.Fatalf("task %s runtime = %s, err = %v, want %s", task, util.UUIDToString(got.RuntimeID), err, want)
				}
			}
		})
	}
}
