package main

import (
	"slices"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// A paused machine may be shut down for as long as its owner likes: the work
// waiting for it must still be there when it returns.
func TestSweepsKeepWorkWaitingForPausedRuntime(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	fx := testutil.New(testPool, testWorkspaceID, testUserID)
	runtimeID := fx.Runtime(t, "paused machine", testutil.Cols{
		"owner_id": testUserID, "status": "offline", "paused_at": testutil.Raw("now() - interval '6 hours'"),
		"last_seen_at": testutil.Raw("now() - interval '5 hours'"),
	})
	agentID := fx.Agent(t, "paused-machine-agent", runtimeID, testutil.Cols{"owner_id": testUserID})
	old := testutil.Raw("now() - interval '5 hours'")
	task := func(status string, cols testutil.Cols) string {
		t.Helper()
		all := testutil.Cols{"runtime_id": runtimeID, "issue_id": fx.Issue(t, "work for a paused machine"), "status": status, "created_at": old}
		for k, v := range cols {
			all[k] = v
		}
		return fx.Task(t, agentID, all)
	}
	queued := task("queued", nil)
	lost := task("failed", testutil.Cols{"failure_reason": "runtime_offline", "completed_at": old})
	retry := task("deferred", testutil.Cols{"parent_task_id": lost, "fire_at": old})

	queries := db.New(testPool)
	sweep := func() (failed map[string]bool) {
		t.Helper()
		grace := (3 * time.Hour).Seconds()
		expired, err := queries.ExpireStaleQueuedTasks(t.Context(), db.ExpireStaleQueuedTasksParams{ReconnectGraceSecs: grace, MaxPerTick: 1000})
		if err != nil {
			t.Fatal(err)
		}
		retries, err := queries.FailExpiredRuntimeReconnectRetries(t.Context(), db.FailExpiredRuntimeReconnectRetriesParams{ReconnectGraceSecs: grace, MaxPerTick: 1000})
		if err != nil {
			t.Fatal(err)
		}
		failed = map[string]bool{}
		for _, row := range append(expired, retries...) {
			failed[util.UUIDToString(row.ID)] = true
		}
		return failed
	}
	if failed := sweep(); failed[queued] || failed[retry] {
		t.Fatalf("paused machine: queued task failed = %t, waiting retry failed = %t; want both kept", failed[queued], failed[retry])
	}
	// Resumed from the browser before the machine is switched on: it gets a full
	// grace to come back. Resuming twice does not start another one.
	resume := func() {
		t.Helper()
		if _, err := queries.SetAgentRuntimesPaused(t.Context(), db.SetAgentRuntimesPausedParams{ID: util.MustParseUUID(runtimeID), WorkspaceID: util.MustParseUUID(testWorkspaceID)}); err != nil {
			t.Fatal(err)
		}
	}
	resume()
	if failed := sweep(); failed[queued] || failed[retry] {
		t.Fatalf("just resumed: queued task failed = %t, waiting retry failed = %t; want both kept", failed[queued], failed[retry])
	}
	fx.Exec(t, `UPDATE agent_runtime SET resumed_at = now() - interval '4 hours' WHERE id = $1`, runtimeID)
	resume()
	if failed := sweep(); !failed[queued] || !failed[retry] {
		t.Fatalf("resumed but gone: queued task failed = %t, waiting retry failed = %t; want both failed", failed[queued], failed[retry])
	}
}

// Deleting the row of a paused machine would lose the pause: the machine would
// register again and take work.
func TestRuntimeGCKeepsPausedRuntime(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	fx := testutil.New(testPool, testWorkspaceID, testUserID)
	runtimeID := fx.Runtime(t, "paused empty machine", testutil.Cols{
		"owner_id": testUserID, "status": "offline", "paused_at": testutil.Raw("now()"),
		"last_seen_at": testutil.Raw("now() - interval '100 years'"),
	})
	queries := db.New(testPool)
	collectable := func() (listed, eligible bool) {
		t.Helper()
		ids, err := queries.ListStaleOfflineRuntimeGCCandidates(t.Context(), db.ListStaleOfflineRuntimeGCCandidatesParams{StaleSeconds: offlineRuntimeTTLSeconds, MaxPerTick: 1000})
		if err != nil {
			t.Fatal(err)
		}
		eligible, err = queries.IsAgentRuntimeEligibleForGC(t.Context(), db.IsAgentRuntimeEligibleForGCParams{ID: util.MustParseUUID(runtimeID), StaleSeconds: offlineRuntimeTTLSeconds})
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(ids, util.MustParseUUID(runtimeID)), eligible
	}
	if listed, eligible := collectable(); listed || eligible {
		t.Fatalf("paused: listed = %t, eligible = %t; want neither", listed, eligible)
	}
	fx.Exec(t, `UPDATE agent_runtime SET paused_at = NULL WHERE id = $1`, runtimeID)
	if listed, eligible := collectable(); !listed || !eligible {
		t.Fatalf("not paused: listed = %t, eligible = %t; want both", listed, eligible)
	}
}
