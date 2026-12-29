package service

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestPilotRuntimeRouting(t *testing.T) {
	ctx := t.Context()
	pool := sharedTestPool(t)
	f := testutil.New(pool, "", "")
	f.UserID = f.User(t, "Pilot routing", "pilot-routing-"+t.Name()+"@example.test")
	f.WorkspaceID = f.Workspace(t, "Pilot routing", "pilot-routing-"+t.Name())
	f.Member(t, f.WorkspaceID, f.UserID, "owner")
	linux := f.Runtime(t, "Linux")
	backup := f.Runtime(t, "Backup Linux")
	mac := f.Runtime(t, "Reserved", testutil.Cols{"provider": "codex", "pilot_generation": 1})
	agent := f.Agent(t, "Worker", linux)
	ordinaryAgent := f.Agent(t, "Ordinary worker", mac)
	q := db.New(pool)
	svc := NewTaskService(q, pool, nil, events.New())
	uuid := util.MustParseUUID

	enqueue := func(title, worker string) db.Issue {
		t.Helper()
		id := f.Issue(t, title, testutil.Cols{"assignee_type": "agent", "assignee_id": worker})
		t.Cleanup(func() { pool.Exec(context.Background(), testutil.DeleteTasksWhere("issue_id = $1"), id) })
		issue, err := q.GetIssue(ctx, uuid(id))
		if err != nil {
			t.Fatal(err)
		}
		return issue
	}
	queue := func(issue db.Issue) db.AgentTaskQueue {
		t.Helper()
		task, err := svc.EnqueueTaskForIssueByActor(ctx, issue, uuid(f.UserID))
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	noClaim := func(runtime string) {
		t.Helper()
		task, err := svc.ClaimTaskForRuntime(ctx, uuid(runtime))
		if err != nil || task != nil {
			t.Fatalf("expected no claim for %s, got %v, err=%v", runtime, task != nil, err)
		}
	}
	start := func(task db.AgentTaskQueue, runtime string) error {
		_, err := svc.StartTaskForClaim(ctx, db.LockAgentTaskStartClaimParams{
			ID: task.ID, RuntimeID: uuid(runtime), DispatchedAt: task.DispatchedAt,
		})
		return err
	}
	ordinary := enqueue("Ordinary on reserved runtime", ordinaryAgent)
	blocked := queue(ordinary)
	noClaim(mac)

	control := enqueue("Ordinary on standard runtime", agent)
	controlTask := queue(control)
	claimed, err := svc.ClaimTaskForRuntime(ctx, uuid(linux))
	if err != nil || claimed == nil || claimed.ID != controlTask.ID {
		t.Fatalf("ordinary control claim: %v, %v", claimed != nil, err)
	}
	if err := start(*claimed, linux); err != nil {
		t.Fatalf("ordinary control start: %v", err)
	}

	// Even a dispatched row left by an older server cannot start here.
	f.Exec(t, "UPDATE agent_task_queue SET status = 'dispatched', dispatched_at = now() WHERE id = $1", blocked.ID)
	blocked, err = q.GetAgentTask(ctx, blocked.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := start(blocked, mac); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("ordinary start on reserved runtime = %v", err)
	}

	pinnedIssue := enqueue("Pinned", agent)
	legacyIssue := enqueue("Queued before approval", agent)
	legacy := queue(legacyIssue)
	pin := func(issue db.Issue) {
		t.Helper()
		f.Exec(t, `INSERT INTO pilot_runtime_pin (workspace_id, issue_id, agent_id, runtime_id, generation, model)
			VALUES ($1, $2, $3, $4, 1, 'pilot-model')`, f.WorkspaceID, issue.ID, agent, mac)
		f.Cleanup(t, "DELETE FROM pilot_runtime_pin WHERE issue_id = $1", issue.ID)
	}
	pin(pinnedIssue)
	pin(legacyIssue)
	pinned := queue(pinnedIssue)
	checkStamp := func(label string, task db.AgentTaskQueue) {
		t.Helper()
		if task.RuntimeID != uuid(mac) || task.PilotRuntimeID != uuid(mac) ||
			task.PilotGeneration.Int64 != 1 || task.PilotModel.String != "pilot-model" || !task.ForceFreshSession {
			t.Fatalf("%s lost the pilot route", label)
		}
	}
	checkStamp("enqueue", pinned)
	candidates, err := svc.listClaimCandidates(ctx, []pgtype.UUID{uuid(mac), uuid(linux)})
	if err != nil || len(candidates) != 1 || candidates[0].RuntimeID != uuid(mac) || candidates[0].AgentID != uuid(agent) {
		t.Fatalf("pilot candidates: %v, %v", candidates, err)
	}
	if task, err := svc.claimTask(ctx, uuid(agent), uuid(linux), claimScope{}); err != nil || task != nil {
		t.Fatalf("Linux claimed old or pinned work: %v, %v", task != nil, err)
	}
	f.Exec(t, "UPDATE agent_task_queue SET status = 'dispatched', dispatched_at = now() WHERE id = $1", legacy.ID)
	legacy, err = q.GetAgentTask(ctx, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := start(legacy, linux); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("old Linux row start after approval = %v", err)
	}
	f.Exec(t, "UPDATE agent_task_queue SET status = 'cancelled', completed_at = now() WHERE id = $1", legacy.ID)

	if err := svc.runInTx(ctx, func(qtx *db.Queries) error {
		_, err := PrepareRuntimeSwitch(ctx, qtx, uuid(f.WorkspaceID), uuid(agent), uuid(mac), func(db.AgentRuntime) error { return nil })
		return err
	}); !errors.Is(err, ErrSwitchRuntimeInvalid) {
		t.Fatalf("binding ordinary work to reserved runtime = %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := PrepareRuntimeSwitch(ctx, q.WithTx(tx), uuid(f.WorkspaceID), uuid(agent), uuid(backup), func(db.AgentRuntime) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "UPDATE agent SET runtime_id = $1 WHERE id = $2", backup, agent); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	f.Exec(t, "UPDATE agent_task_queue SET status = 'cancelled', completed_at = now() WHERE id = $1", controlTask.ID)

	poll := func() []db.AgentTaskQueue {
		t.Helper()
		tasks, _, err := svc.ClaimTasksForRuntimes(ctx, []pgtype.UUID{uuid(backup), uuid(mac)}, 2)
		if err != nil {
			t.Fatal(err)
		}
		return tasks
	}
	tasks := poll()
	if len(tasks) != 1 || tasks[0].ID != pinned.ID {
		t.Fatalf("expected one pinned claim, got %d", len(tasks))
	}
	first := tasks[0]
	checkStamp("claim after switch", first)
	f.Exec(t, `UPDATE agent_task_queue SET dispatched_at = now() - interval '2 minutes',
		prepare_lease_expires_at = NULL WHERE id = $1`, first.ID)
	stale, err := q.ReclaimStaleDispatchedTaskForRuntime(ctx, db.ReclaimStaleDispatchedTaskForRuntimeParams{
		RuntimeID: uuid(mac), ClaimRecoverySecs: 90, DeliveryWindowSecs: 300, PrepareLeaseSecs: 30,
	})
	if err != nil || stale.ID != first.ID {
		t.Fatalf("single stale reclaim: %v", err)
	}
	checkStamp("single reclaim", stale)
	first = stale
	if tasks := poll(); len(tasks) != 0 {
		t.Fatalf("duplicate claim: %d", len(tasks))
	}
	if err := start(first, backup); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("start on wrong runtime = %v", err)
	}
	recovery := &UndeliveredClaimRecovery{RuntimeIDs: []pgtype.UUID{uuid(mac)}, HeldTaskIDs: []pgtype.UUID{}}
	tasks, _, err = svc.ClaimTasksForRuntimesWithRecovery(ctx, []pgtype.UUID{uuid(mac)}, 1, recovery)
	if err != nil || len(tasks) != 1 || tasks[0].ID != pinned.ID || tasks[0].DispatchedAt == first.DispatchedAt {
		t.Fatalf("lost claim redelivery: %d, %v", len(tasks), err)
	}
	redelivered := tasks[0]
	checkStamp("redelivery", redelivered)
	if err := start(first, mac); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("start with old generation = %v", err)
	}
	if err := start(redelivered, mac); err != nil {
		t.Fatalf("start on pinned runtime: %v", err)
	}
	if _, err := svc.FailTask(ctx, pinned.ID, "provider connection closed", "", "", "", "agent_error.provider_network", false, "", ""); err != nil {
		t.Fatal(err)
	}
	tasks = poll()
	if len(tasks) != 1 || tasks[0].ParentTaskID != pinned.ID {
		t.Fatalf("expected one claimed retry, got %d", len(tasks))
	}
	retry := tasks[0]
	checkStamp("automatic retry", retry)
	requeued, err := svc.RequeueTaskAfterClaimFailure(ctx, retry)
	if err != nil {
		t.Fatal(err)
	}
	checkStamp("requeue", *requeued)

	// Generation rotation invalidates the queued stamp even while the pin row exists.
	f.Exec(t, "UPDATE agent_runtime SET pilot_generation = 2 WHERE id = $1", mac)
	if tasks := poll(); len(tasks) != 0 {
		t.Fatalf("claim after generation rotation: %d", len(tasks))
	}
	f.Exec(t, "UPDATE agent_runtime SET pilot_generation = 1 WHERE id = $1", mac)
	svc.NotifyRuntimeMayHaveWork(uuid(mac))
	tasks = poll()
	if len(tasks) != 1 || tasks[0].ID != retry.ID {
		t.Fatalf("expected requeued retry, got %d", len(tasks))
	}
	retry = tasks[0]
	f.Exec(t, "DELETE FROM pilot_runtime_pin WHERE issue_id = $1", pinnedIssue.ID)
	if err := start(retry, mac); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("start after revocation = %v", err)
	}
	_, err = svc.FinalizeTaskClaim(ctx, retry, db.CreateTaskTokenParams{}, CommentDeliveryReceipt{}, false, nil, nil)
	var refusal *ClaimDeliveryAuthzError
	if !errors.As(err, &refusal) {
		t.Fatalf("delivery after revocation = %v", err)
	}
	tasks, _, err = svc.ClaimTasksForRuntimesWithRecovery(ctx, []pgtype.UUID{uuid(mac)}, 1, recovery)
	if err != nil || len(tasks) != 0 {
		t.Fatalf("redelivery after revocation: %d, %v", len(tasks), err)
	}
	f.Exec(t, `UPDATE agent_task_queue SET dispatched_at = now() - interval '2 minutes',
		prepare_lease_expires_at = NULL WHERE id = $1`, retry.ID)
	staleBatch, err := q.ReclaimStaleDispatchedTasksForRuntimes(ctx, db.ReclaimStaleDispatchedTasksForRuntimesParams{
		RuntimeIds: []pgtype.UUID{uuid(mac)}, ClaimRecoverySecs: 90, DeliveryWindowSecs: 300, PrepareLeaseSecs: 30, MaxTasks: 1,
	})
	if err != nil || len(staleBatch) != 0 {
		t.Fatalf("stale batch reclaim after revocation: %d, %v", len(staleBatch), err)
	}
	rerun, err := svc.RerunIssue(ctx, pinnedIssue.ID, retry.ID, pgtype.UUID{}, uuid(f.UserID), true, func(db.Agent) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	checkStamp("manual rerun after revocation", *rerun)
	if tasks := poll(); len(tasks) != 0 {
		t.Fatalf("claim after pin removal: %d", len(tasks))
	}
}
