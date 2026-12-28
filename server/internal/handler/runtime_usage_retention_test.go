package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// Exercise the actual delete endpoint, then the same rollup used by the dashboard.
func TestDeleteRuntimePreservesUsageRollups(t *testing.T) {
	testRuntimeUsageRetention(t, "rolled-up")
}

func TestDeleteRuntimePreservesUnrolledUsage(t *testing.T) {
	testRuntimeUsageRetention(t, "unrolled")
}

func TestDeleteRuntimePreservesQueuedUsage(t *testing.T) {
	testRuntimeUsageRetention(t, "queued")
}

func TestDeleteRuntimeThenProjectMoveNoDoubleCount(t *testing.T) {
	testRuntimeUsageRetention(t, "project-move")
}

func testRuntimeUsageRetention(t *testing.T, state string) {
	t.Helper()
	target := createClaimReclaimRuntime(t, t.Context(), "usage-retention")
	agent := dbfx.Agent(t, "usage-retention", target)
	issue := dbfx.Issue(t, "usage-retention")
	task := dbfx.Task(t, agent, testutil.Cols{"runtime_id": target, "issue_id": issue, "status": "completed", "completed_at": testutil.Raw("now()")})
	dbfx.Exec(t, `UPDATE agent SET archived_at=now() WHERE id=$1`, agent)
	dbfx.Exec(t, `UPDATE agent_runtime SET status='offline' WHERE id=$1`, target)
	dbfx.Exec(t, `INSERT INTO task_usage(task_id,provider,model,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,cost_usd_ticks,created_at,updated_at)
 VALUES($1,'retention-test','retention-test',700,70,300,20,123456,'2021-03-14 01:00:00Z','2021-03-14 01:00:00Z')`, task)
	t.Cleanup(func() {
		for _, table := range []string{"task_usage_hourly", "task_usage_hourly_dirty"} {
			testPool.Exec(context.Background(), "DELETE FROM "+table+" WHERE runtime_id=$1", target)
		}
	})
	rollup := func() {
		t.Helper()
		dbfx.Exec(t, `SELECT rollup_task_usage_hourly_window('-infinity','infinity')`)
	}
	assertTotals := func() {
		t.Helper()
		var in, out, read, write, cost, events int64
		dbfx.QueryRow(t, `SELECT COALESCE(sum(input_tokens),0),COALESCE(sum(output_tokens),0),COALESCE(sum(cache_read_tokens),0),COALESCE(sum(cache_write_tokens),0),COALESCE(sum(cost_usd_ticks),0),COALESCE(sum(event_count),0) FROM task_usage_hourly WHERE runtime_id=$1`, target).Scan(&in, &out, &read, &write, &cost, &events)
		wantInput := int64(700)
		if state == "queued" && dbfx.Count(t, `SELECT count(*) FROM agent_runtime WHERE id=$1`, target) == 0 {
			wantInput = 701
		}
		if in != wantInput || out != 70 || read != 300 || write != 20 || cost != 123456 || events != 1 {
			t.Errorf("hourly usage changed: input=%d output=%d cache=%d/%d cost=%d events=%d", in, out, read, write, cost, events)
		}
	}
	if state != "unrolled" {
		rollup()
		assertTotals()
	}
	if state == "queued" {
		dbfx.Exec(t, `UPDATE task_usage SET input_tokens=701, updated_at=now() WHERE task_id=$1`, task)
		dbfx.Exec(t, `INSERT INTO task_usage_hourly_dirty(bucket_hour,workspace_id,runtime_id,agent_id,project_id,squad_id,provider,model) SELECT bucket_hour,workspace_id,runtime_id,agent_id,project_id,squad_id,provider,model FROM task_usage_hourly WHERE runtime_id=$1`, target)
	}
	req := withURLParam(newRequest(http.MethodDelete, "/api/runtimes/"+target, nil), "runtimeId", target)
	testutil.Call(t, testHandler.DeleteAgentRuntime, req).Want(http.StatusOK)
	if n := dbfx.Count(t, `SELECT count(*) FROM agent_runtime WHERE id=$1`, target); n != 0 {
		t.Fatal("runtime was not deleted")
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM task_usage WHERE task_id=$1`, task); n != 1 {
		t.Fatal("raw usage was deleted")
	}
	if state == "project-move" {
		nextProject := dbfx.Project(t, "retention-project")
		dbfx.Exec(t, `UPDATE issue SET project_id=$2 WHERE id=$1`, issue, nextProject)
		for i := 0; i < 2; i++ {
			rollup()
			assertTotals()
			if n := dbfx.Count(t, `SELECT count(*) FROM task_usage_hourly WHERE runtime_id=$1 AND project_id IS DISTINCT FROM $2::uuid`, target, nextProject); n != 0 {
				t.Fatal("usage remained attributed to the old project")
			}
		}
	}
	for i := 0; i < 2; i++ {
		if state == "queued" {
			// Scheduler queue drain: no source-discovery window.
			dbfx.Exec(t, `SELECT rollup_task_usage_hourly_batch(now()+interval '1 minute',now()+interval '1 minute',6)`)
		} else {
			dbfx.Exec(t, `SELECT rollup_task_usage_hourly_window(now()-interval '1 minute',now()+interval '1 minute')`)
		}
		assertTotals()
	}
	// Corrections and direct deletion after detach must use the retained source too.
	dbfx.Exec(t, `DELETE FROM task_usage WHERE task_id=$1`, task)
	rollup()
	if n := dbfx.Count(t, `SELECT count(*) FROM task_usage_hourly WHERE runtime_id=$1`, target); n != 0 {
		t.Fatal("deleted detached usage remains billed")
	}
	dbfx.Exec(t, `DELETE FROM agent_task_queue WHERE id=$1`, task)
	if n := dbfx.Count(t, `SELECT count(*) FROM task_usage_runtime WHERE task_id=$1`, task); n != 0 {
		t.Fatal("deleted task retains attribution")
	}
}

// A real move must still remove the old bucket; deletion is still invalidation.
func TestRuntimeUsageMoveAndDelete(t *testing.T) {
	old := createClaimReclaimRuntime(t, t.Context(), "usage-old")
	next := createClaimReclaimRuntime(t, t.Context(), "usage-next")
	agent := dbfx.Agent(t, "usage-move", old)
	issue := dbfx.Issue(t, "usage-move")
	task := dbfx.Task(t, agent, testutil.Cols{"runtime_id": old, "issue_id": issue, "status": "completed", "completed_at": testutil.Raw("now()")})
	dbfx.Exec(t, `INSERT INTO task_usage(task_id,provider,model,input_tokens,created_at,updated_at) VALUES($1,'retention-control','retention-control',700,'2021-03-14 01:00:00Z','2021-03-14 01:00:00Z')`, task)
	t.Cleanup(func() {
		for _, table := range []string{"task_usage_hourly", "task_usage_hourly_dirty"} {
			testPool.Exec(context.Background(), "DELETE FROM "+table+" WHERE runtime_id IN ($1,$2)", old, next)
		}
	})
	rollup := func() {
		t.Helper()
		dbfx.Exec(t, `SELECT rollup_task_usage_hourly_window('-infinity','infinity')`)
	}
	check := func(rt string, want int64) {
		t.Helper()
		for _, table := range []string{"task_usage_hourly"} {
			var got int64
			dbfx.QueryRow(t, "SELECT COALESCE(sum(input_tokens),0) FROM "+table+" WHERE runtime_id=$1", rt).Scan(&got)
			if got != want {
				t.Errorf("%s runtime %s: got %d want %d", table, rt, got, want)
			}
		}
	}
	rollup()
	check(old, 700)
	dbfx.Exec(t, `UPDATE agent_task_queue SET runtime_id=$2 WHERE id=$1`, task, next)
	for i := 0; i < 2; i++ {
		rollup()
		check(old, 0)
		check(next, 700)
	}
	dbfx.Exec(t, `DELETE FROM task_usage WHERE task_id=$1`, task)
	rollup()
	check(next, 0)
}
