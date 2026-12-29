package handler

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

type drainFixture struct {
	fx              *testutil.Fixture
	machine, backup string // runtimes
	owner, member   string
}

func newDrainFixture(t *testing.T) drainFixture {
	t.Helper()
	if testHandler == nil {
		t.Skip("database not available")
	}
	boot := testutil.New(testPool, testWorkspaceID, testUserID)
	suffix := time.Now().UnixNano()
	owner := boot.User(t, "drain-owner", fmt.Sprintf("drain-owner-%d@example.com", suffix))
	member := boot.User(t, "drain-member", fmt.Sprintf("drain-member-%d@example.com", suffix))
	ws := boot.Workspace(t, "drain", fmt.Sprintf("drain-%d", suffix), testutil.Cols{"settings": `{"runtime_fallback_enabled": true}`})
	f := drainFixture{fx: testutil.New(testPool, ws, owner), owner: owner, member: member}
	f.fx.Member(t, ws, owner, "owner")
	f.fx.Member(t, ws, member, "member")
	runtime := func(name string) string {
		return f.fx.Runtime(t, name, testutil.Cols{"owner_id": owner, "provider": "claude", "status": "online", "daemon_id": fmt.Sprintf("%s-%d", name, suffix)})
	}
	f.machine, f.backup = runtime("machine"), runtime("backup")
	t.Cleanup(func() {
		for _, table := range []string{"task_supplement", "task_supplement_capability", "comment", "agent_task_queue", "agent_runtime_move", "agent_runtime_pool_member", "activity_log"} {
			if table == "agent_task_queue" {
				f.fx.Exec(t, `DELETE FROM agent_task_queue WHERE agent_id IN (SELECT id FROM agent WHERE workspace_id = $1)`, ws)
				continue
			}
			f.fx.Exec(t, `DELETE FROM `+table+` WHERE workspace_id = $1`, ws)
		}
	})
	return f
}

// run starts a run on the machine for a new agent, with the runtimes as its order.
func (f drainFixture) run(t *testing.T, name string, steer bool, over testutil.Cols, order ...string) (agentID, taskID string) {
	t.Helper()
	agentID = f.fx.Agent(t, name, f.machine, testutil.Cols{"owner_id": f.owner})
	for i, rt := range order {
		f.fx.Exec(t, `INSERT INTO agent_runtime_pool_member (agent_id, runtime_id, workspace_id, position, custom_args, authorized_by)
			VALUES ($1, $2, $3, $4, '[]', $5)`, agentID, rt, f.fx.WorkspaceID, i, f.owner)
	}
	cols := testutil.Cols{"runtime_id": f.machine, "issue_id": f.fx.Issue(t, name), "status": "running", "started_at": testutil.Raw("now()")}
	for k, v := range over {
		cols[k] = v
	}
	taskID = f.fx.Task(t, agentID, cols)
	if steer {
		f.fx.Exec(t, `INSERT INTO task_supplement_capability (task_id, workspace_id, issue_id, capability) VALUES ($1, $2, $3, $4)`,
			taskID, f.fx.WorkspaceID, cols["issue_id"], protocol.DaemonCapabilityTaskSupplementV1)
	}
	return agentID, taskID
}

func (f drainFixture) call(t *testing.T, actor, method string, body ...any) *testutil.Response {
	t.Helper()
	req := newRequestAs(actor, method, "/api/runtimes/"+f.machine+"/drain", append(body, nil)[0])
	req.Header.Set("X-Workspace-ID", f.fx.WorkspaceID)
	handle := testHandler.GetMachineRuns
	if method == http.MethodPost {
		handle = testHandler.DrainMachine
	}
	return testutil.Call(t, handle, withURLParam(req, "runtimeId", f.machine))
}

func (f drainFixture) runs(t *testing.T, method string, req ...any) map[string]machineRunResponse {
	t.Helper()
	var body struct{ Runs []machineRunResponse }
	f.call(t, f.owner, method, req...).Want(http.StatusOK).JSON(&body)
	byTask := map[string]machineRunResponse{}
	for _, run := range body.Runs {
		byTask[run.TaskID] = run
	}
	return byTask
}

// sessionDrain drains from a signed-in session, as the app does.
func (f drainFixture) sessionDrain(t *testing.T) map[string]machineRunResponse {
	t.Helper()
	req := newRequestAs(f.owner, http.MethodPost, "/api/runtimes/"+f.machine+"/drain", nil)
	req.Header.Set("X-Workspace-ID", f.fx.WorkspaceID)
	req = req.WithContext(middleware.WithLoginSession(req.Context()))
	var body struct{ Runs []machineRunResponse }
	testutil.Call(t, testHandler.DrainMachine, withURLParam(req, "runtimeId", f.machine)).Want(http.StatusOK).JSON(&body)
	byTask := map[string]machineRunResponse{}
	for _, run := range body.Runs {
		byTask[run.TaskID] = run
	}
	return byTask
}

func (f drainFixture) want(t *testing.T, step string, run machineRunResponse, state, backup string) {
	t.Helper()
	got := ""
	if run.BackupRuntimeID != nil {
		got = *run.BackupRuntimeID
	}
	if run.State != state || got != backup || run.StaysReason != "" {
		t.Fatalf("%s: got %+v (backup %q), want state %q, backup %q", step, run, got, state, backup)
	}
}

func TestDrainHandsARunToTheBackupMachine(t *testing.T) {
	f := newDrainFixture(t)
	agentID, taskID := f.run(t, "mover", true, nil, f.machine, f.backup)

	f.call(t, f.member, http.MethodPost).Want(http.StatusForbidden)
	agentReq := newRequestAs(f.owner, http.MethodPost, "/api/runtimes/"+f.machine+"/drain", nil)
	agentReq.Header.Set("X-Workspace-ID", f.fx.WorkspaceID)
	agentReq.Header.Set("X-Actor-Source", "task_token")
	testutil.Call(t, testHandler.DrainMachine, withURLParam(agentReq, "runtimeId", f.machine)).Want(http.StatusForbidden)
	f.want(t, "before", f.runs(t, http.MethodGet)[taskID], "running", f.backup)
	if n := f.fx.Count(t, `SELECT count(*) FROM agent_runtime WHERE id = $1 AND paused_at IS NOT NULL`, f.machine); n != 0 {
		t.Fatal("a refused drain or a read paused the machine")
	}

	// Draining twice must not ask twice or queue a second takeover.
	for range 2 {
		f.want(t, "drained", f.sessionDrain(t)[taskID], "moving", f.backup)
	}
	for what, query := range map[string]string{
		"the run goes on":    `SELECT count(*) FROM agent_task_queue WHERE id = $1 AND status = 'running'`,
		"one takeover":       `SELECT count(*) FROM agent_task_queue WHERE rerun_of_task_id = $1 AND status = 'queued'`,
		"one message to run": `SELECT count(*) FROM task_supplement WHERE task_id = $1`,
	} {
		if n := f.fx.Count(t, query, taskID); n != 1 {
			t.Fatalf("%s: got %d", what, n)
		}
	}

	// The message is the member's comment, so it records how the drain was asked.
	if n := f.fx.Count(t, `SELECT count(*) FROM comment c JOIN task_supplement s ON s.comment_id = c.id
		WHERE s.task_id = $1 AND c.actor_source = 'session'`, taskID); n != 1 {
		t.Fatalf("drain message with a session origin: got %d", n)
	}

	// Someone cancels the takeover: the run is not asked again, but it gets a new one.
	f.fx.Exec(t, `UPDATE agent_task_queue SET status = 'cancelled', completed_at = now() WHERE rerun_of_task_id = $1`, taskID)
	f.want(t, "takeover cancelled", f.runs(t, http.MethodGet)[taskID], "running", f.backup)
	f.want(t, "drained again", f.runs(t, http.MethodPost)[taskID], "moving", f.backup)

	if _, _, err := testHandler.TaskService.RunRuntimeFallback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := f.fx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE agent_id = $1 AND rerun_of_task_id = $2 AND runtime_id = $3`, agentID, taskID, f.backup); n != 1 {
		t.Fatal("the takeover did not follow the agent to the backup")
	}
	f.want(t, "agent moved", f.runs(t, http.MethodGet)[taskID], "moving", f.backup)
	f.fx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, taskID)
	f.want(t, "run ended", f.runs(t, http.MethodGet)[taskID], "moved", f.backup)
}

func TestDrainLeavesRunsItCannotMove(t *testing.T) {
	f := newDrainFixture(t)
	want := map[string]string{}
	stay := func(reason, name string, steer bool, over testutil.Cols, order ...string) string {
		_, id := f.run(t, name, steer, over, order...)
		want[id] = reason
		return id
	}
	stay("no_backup", "no order", true, nil)
	stay("no_backup", "only this machine", true, nil, f.machine)
	stay("cannot_steer", "old cli", false, nil, f.machine, f.backup)
	// Only a run that a backup would free says that it lacks one.
	stay("cannot_steer", "old cli, no order", false, nil)
	stay("not_an_issue", "chat", false, testutil.Cols{"issue_id": nil}, f.machine, f.backup)
	stay("cannot_steer", "triage", true, testutil.Cols{"context": `{"type": "triage"}`}, f.machine, f.backup)
	agentID, busy := f.run(t, "follow up", true, nil, f.machine, f.backup)
	want[busy] = "follow_up"
	var issueID string
	if err := testPool.QueryRow(t.Context(), `SELECT issue_id FROM agent_task_queue WHERE id = $1`, busy).Scan(&issueID); err != nil {
		t.Fatal(err)
	}
	queued := f.fx.Task(t, agentID, testutil.Cols{"runtime_id": f.machine, "issue_id": issueID, "status": "queued"})

	runs := f.runs(t, http.MethodPost)
	for id, reason := range want {
		if run := runs[id]; run.State != "running" || run.StaysReason != reason {
			t.Errorf("got %+v, want it to stay for %q", run, reason)
		}
	}
	if n := f.fx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE runtime_id = $1 AND status = 'running'`, f.machine); n != len(want) {
		t.Errorf("%d runs still going, want %d", n, len(want))
	}
	if n := f.fx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE id = $1 AND status = 'queued'`, queued); n != 1 {
		t.Error("the queued follow-up was replaced")
	}
	f.fx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, busy)
	if got := f.runs(t, http.MethodGet)[busy].State; got != "finished" {
		t.Errorf("an ended run that was not moved is %q, want finished", got)
	}
}

// Moving one run leaves the others where they are.
func TestDrainMovesOnlyTheRunItIsAskedFor(t *testing.T) {
	f := newDrainFixture(t)
	_, asked := f.run(t, "asked", true, nil, f.machine, f.backup)
	_, other := f.run(t, "other", true, nil, f.machine, f.backup)
	f.call(t, f.owner, http.MethodPost, map[string]any{"task_id": "nope"}).Want(http.StatusBadRequest)
	if n := f.fx.Count(t, `SELECT count(*) FROM agent_runtime WHERE id = $1 AND paused_at IS NOT NULL`, f.machine); n != 0 {
		t.Fatal("a malformed request paused the machine")
	}
	runs := f.runs(t, http.MethodPost, map[string]any{"task_id": asked})
	f.want(t, "asked", runs[asked], "moving", f.backup)
	f.want(t, "other", runs[other], "running", f.backup)
}

// A run that cannot be asked to finish gets no takeover.
func TestDrainKeepsNoTakeoverForARunItCouldNotAsk(t *testing.T) {
	f := newDrainFixture(t)
	_, taskID := f.run(t, "cannot be asked", true, nil, f.machine, f.backup)
	f.fx.Exec(t, `UPDATE agent_runtime SET provider = 'gemini' WHERE id = $1`, f.machine)
	f.want(t, "not asked", f.runs(t, http.MethodPost)[taskID], "running", f.backup)
	if n := f.fx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE rerun_of_task_id = $1`, taskID); n != 0 {
		t.Fatal("a takeover was queued for a run nobody asked to finish")
	}
}

// The drain reads all runs first, so a run can change before its turn comes.
func TestDrainKeepsWorkQueuedSinceItReadTheRun(t *testing.T) {
	f := newDrainFixture(t)
	ownerID := parseUUID(f.owner)
	member, err := testHandler.Queries.GetMemberByUserAndWorkspace(t.Context(), db.GetMemberByUserAndWorkspaceParams{
		UserID: ownerID, WorkspaceID: parseUUID(f.fx.WorkspaceID),
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]struct {
		status string
		next   testutil.Cols
	}{
		"failed, retry queued":        {"failed", testutil.Cols{"attempt": 2}},
		"completed, follow-up queued": {"completed", nil},
		"running, follow-up queued":   {"running", nil},
	} {
		agentID, taskID := f.run(t, name, true, nil, f.machine, f.backup)
		stale, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(taskID))
		if err != nil {
			t.Fatal(err)
		}
		if change.status != "running" {
			f.fx.Exec(t, `UPDATE agent_task_queue SET status = $2, completed_at = now() WHERE id = $1`, taskID, change.status)
		}
		next := testutil.Cols{"runtime_id": f.machine, "issue_id": uuidToString(stale.IssueID), "status": "queued"}
		for k, v := range change.next {
			next[k] = v
		}
		nextID := f.fx.Task(t, agentID, next)

		if testHandler.handOverRun(t.Context(), stale, member, pgtype.Text{}, pgtype.Text{}) {
			t.Errorf("%s: the run was handed over", name)
		}
		if n := f.fx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE id = $1 AND status = 'queued'`, nextID); n != 1 {
			t.Errorf("%s: the queued work is gone", name)
		}
		if n := f.fx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE rerun_of_task_id = $1`, taskID); n != 0 {
			t.Errorf("%s: a takeover was queued", name)
		}
		if n := f.fx.Count(t, `SELECT count(*) FROM task_supplement WHERE task_id = $1`, taskID); n != 0 {
			t.Errorf("%s: the run was asked to finish", name)
		}
	}
}

// After an automatic move, a project folder on the old machine holds the
// agent's next runs back, unless the backup has the folder too.
func TestDrainLeavesARunWhoseProjectFolderIsHere(t *testing.T) {
	f := newDrainFixture(t)
	folder := func(name string, order []string, runtimes ...string) string {
		project := f.fx.Insert(t, "project", testutil.Cols{"workspace_id": f.fx.WorkspaceID, "title": name})
		for i, rt := range runtimes {
			f.fx.Exec(t, `INSERT INTO project_resource (project_id, workspace_id, resource_type, resource_ref, position)
				SELECT $1, $2, 'local_directory', jsonb_build_object('local_path', '/work', 'daemon_id', daemon_id), $4 FROM agent_runtime WHERE id = $3`,
				project, f.fx.WorkspaceID, rt, i)
		}
		_, task := f.run(t, name, true, nil, order...)
		f.fx.Exec(t, `UPDATE issue SET project_id = $1 WHERE id = (SELECT issue_id FROM agent_task_queue WHERE id = $2)`, project, task)
		return task
	}
	order := []string{f.machine, f.backup}
	here, both := folder("folder here", order, f.machine), folder("folder on both", order, f.machine, f.backup)
	// A first backup would not free this one, so the page must not offer it.
	noOrder := folder("folder here, no order", nil, f.machine)

	runs := f.runs(t, http.MethodPost)
	for _, task := range []string{here, noOrder} {
		if run := runs[task]; run.State != "running" || run.StaysReason != "project_folder" {
			t.Errorf("got %+v, want it to stay for its project folder", run)
		}
	}
	if n := f.fx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE rerun_of_task_id = $1`, here); n != 0 {
		t.Error("a run that has to stay got a takeover")
	}
	f.want(t, "folder on both", runs[both], "moving", f.backup)

	// The claim agrees once the agents moved.
	if _, _, err := testHandler.TaskService.RunRuntimeFallback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for task, held := range map[string]int{here: 1, both: 0} {
		if n := f.fx.Count(t, `SELECT count(*) FROM agent_task_queue t JOIN agent a ON a.id = t.agent_id
			WHERE t.id = $1 AND a.runtime_id = $2 AND runtime_fallback_holds_task(a.id, a.runtime_id, t.issue_id, NULL, NULL)`, task, f.backup); n != held {
			t.Errorf("the claim holds %d next runs back, want %d", n, held)
		}
	}
}

// Asking the run to finish locks the issue. Run admission (RC-329) locks the
// issue after its own locks, so a hand-over must wait for those first.
func TestDrainTakesAdmissionLocksBeforeTheIssue(t *testing.T) {
	f := newDrainFixture(t)
	f.fx.Exec(t, `UPDATE workspace SET settings = settings || '{"dispatch": {"paused": true}}' WHERE id = $1`, f.fx.WorkspaceID)
	agentID, taskID := f.run(t, "admission", true, nil, f.machine, f.backup)
	var issueID string
	if err := testPool.QueryRow(t.Context(), `SELECT issue_id FROM agent_task_queue WHERE id = $1`, taskID).Scan(&issueID); err != nil {
		t.Fatal(err)
	}
	tx, err := testPool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var pid int
	if err := tx.QueryRow(t.Context(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if err := db.New(tx).LockRunAdmission(t.Context(), db.LockRunAdmissionParams{IssueID: parseUUID(issueID), AgentID: parseUUID(agentID)}); err != nil {
		t.Fatal(err)
	}
	drained := make(chan map[string]machineRunResponse, 1)
	go func() {
		defer close(drained)
		drained <- f.runs(t, http.MethodPost)
	}()
	for f.fx.Count(t, `SELECT count(*) FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))`, pid) == 0 {
		select {
		case <-drained:
			t.Fatal("the drain did not wait for the admission locks")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := tx.Exec(t.Context(), `SELECT 1 FROM issue WHERE id = $1 FOR UPDATE NOWAIT`, issueID); err != nil {
		t.Errorf("the hand-over holds the issue while it waits for admission: %v", err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The workspace pause does not stop it: a person asked for the move.
	f.want(t, "paused workspace", (<-drained)[taskID], drainMoving, f.backup)
}

func TestDrainListsRunsWithinCallerRuntimeScope(t *testing.T) {
	f := newDrainFixture(t)
	peer := f.fx.Runtime(t, "peer", testutil.Cols{"owner_id": f.member, "provider": "codex", "status": "online"})
	f.fx.Exec(t, `UPDATE agent_runtime SET daemon_id = (SELECT daemon_id FROM agent_runtime WHERE id = $1) WHERE id = $2`, f.machine, peer)
	_, ownTask := f.run(t, "own runtime", false, nil)
	_, peerTask := f.run(t, "peer runtime", false, testutil.Cols{"runtime_id": peer})

	runs := f.runs(t, http.MethodGet)
	if runs[ownTask].TaskID != ownTask || runs[peerTask].TaskID != peerTask {
		t.Fatal("workspace owner must see both runtimes")
	}

	f.fx.Exec(t, `UPDATE member SET role = 'owner' WHERE workspace_id = $1 AND user_id = $2`, f.fx.WorkspaceID, f.member)
	f.fx.Exec(t, `UPDATE member SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`, f.fx.WorkspaceID, f.owner)
	runs = f.runs(t, http.MethodGet)
	if runs[ownTask].TaskID != ownTask || runs[peerTask].TaskID != "" {
		t.Fatal("workspace member must see only their own runtime")
	}
}

// However much has ended since the pause, no run that is still going is left out.
func TestDrainSeesEveryRunOnTheMachine(t *testing.T) {
	f := newDrainFixture(t)
	f.fx.Exec(t, `UPDATE agent_runtime SET paused_at = now() - interval '1 hour' WHERE id = $1`, f.machine)
	agentID := f.fx.Agent(t, "busy", f.machine, testutil.Cols{"owner_id": f.owner})
	f.fx.Exec(t, `INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority, created_at, completed_at)
		SELECT $1, $2, 'completed', 0, now() - interval '1 minute', now() FROM generate_series(1, 200)`, agentID, f.machine)
	_, taskID := f.run(t, "still going", true, nil, f.machine, f.backup)

	f.want(t, "201st run", f.runs(t, http.MethodPost)[taskID], "moving", f.backup)
}

// An agent that already moved off the machine takes a run over only if it can
// work there. Otherwise the run is not asked to stop for nothing.
func TestDrainDoesNotHandARunToAnUnusableRuntime(t *testing.T) {
	for name, broken := range map[string]string{"offline": `status = 'offline'`, "paused": `paused_at = now()`} {
		t.Run(name, func(t *testing.T) {
			f := newDrainFixture(t)
			moved, stuck := f.run(t, "nowhere to go", true, nil, f.machine, f.backup)
			third := f.fx.Runtime(t, "third", testutil.Cols{"owner_id": f.owner, "provider": "claude", "status": "online", "daemon_id": "third-" + f.machine})
			other, taskID := f.run(t, "one more entry", true, nil, f.machine, f.backup, third)
			f.fx.Exec(t, `UPDATE agent SET runtime_id = $1 WHERE id IN ($2, $3)`, f.backup, moved, other)
			f.fx.Exec(t, `UPDATE agent_runtime SET `+broken+` WHERE id = $1`, f.backup)

			runs := f.runs(t, http.MethodPost)
			if run := runs[stuck]; run.State != "running" || run.StaysReason != "no_backup" {
				t.Errorf("got %+v, want it to stay for no_backup", run)
			}
			if n := f.fx.Count(t, `SELECT count(*) FROM task_supplement WHERE task_id = $1`, stuck); n != 0 {
				t.Error("a run with nowhere to go was asked to stop")
			}
			f.want(t, "third entry", runs[taskID], "moving", third)
			if _, _, err := testHandler.TaskService.RunRuntimeFallback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if n := f.fx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE rerun_of_task_id = $1 AND runtime_id = $2`, taskID, third); n != 1 {
				t.Error("the takeover did not reach the usable runtime")
			}
		})
	}
}

// An agent can lose its runtime while a run of it is still here. That run has
// nowhere to go, and the others are handed over as usual.
func TestDrainGoesOnPastAnAgentWithoutARuntime(t *testing.T) {
	f := newDrainFixture(t)
	agentID, stuck := f.run(t, "no runtime", true, nil, f.machine, f.backup)
	_, taskID := f.run(t, "mover", true, nil, f.machine, f.backup)
	f.fx.Exec(t, `UPDATE agent SET runtime_id = NULL WHERE id = $1`, agentID)

	runs := f.runs(t, http.MethodPost)
	if run := runs[stuck]; run.State != "running" || run.StaysReason != "no_backup" {
		t.Errorf("got %+v, want it to stay for no_backup", run)
	}
	f.want(t, "the other run", runs[taskID], "moving", f.backup)
}
