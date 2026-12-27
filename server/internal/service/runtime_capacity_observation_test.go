package service

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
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
	slots := func(_ context.Context, runtime db.AgentRuntime) (int64, int) {
		reads++
		switch util.UUIDToString(runtime.ID) {
		case f.runtimes[0]:
			return 4, 4
		case f.runtimes[1]:
			return peerActive, peerMax
		default:
			return 0, 3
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
	slots := func(_ context.Context, rt db.AgentRuntime) (int64, int) {
		if util.UUIDToString(rt.ID) == f.runtimes[0] {
			return 2, 2
		}
		return 0, 2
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
