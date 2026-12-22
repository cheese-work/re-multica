package service

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// slowInsertTrigger delays the insert of one agent's run on one issue, so a
// test can start a competing enqueue while that insert is open. It is scoped
// to the fixture's own rows.
func (f admitFixture) slowInsertTrigger(t *testing.T, issueID, agentID string) {
	t.Helper()
	name := "rc329_slow_" + strings.ReplaceAll(agentID, "-", "")[:16]
	ctx := context.Background()
	if err := testutil.ExecDDL(ctx, f.pool, fmt.Sprintf(`
		CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $f$
		BEGIN
			IF NEW.issue_id = '%[2]s' AND NEW.agent_id = '%[3]s' THEN PERFORM pg_sleep(0.6); END IF;
			RETURN NEW;
		END $f$;
		CREATE TRIGGER %[1]s BEFORE INSERT ON agent_task_queue FOR EACH ROW EXECUTE FUNCTION %[1]s()`, name, issueID, agentID)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testutil.ExecDDL(context.Background(), f.pool, fmt.Sprintf(`DROP TRIGGER IF EXISTS %[1]s ON agent_task_queue; DROP FUNCTION IF EXISTS %[1]s()`, name))
	})
}

// P1-5 (second review): the cap check of a workflow handoff must hold its lock
// until the handoff's own insert commits. A mention that starts while that
// insert is open takes the last slot only if the handoff is already counted.
func TestRunAdmissionRunCapHoldsThroughWorkflowHandoffInsert(t *testing.T) {
	f := newAdmitFixture(t, `{"run_cap_7d": 2}`)
	f.completedTask(t, f.issueID, "")
	f.slowInsertTrigger(t, f.issueID, f.agentID)
	other := f.newAgent(t, " mention")
	issue := f.issue(t, f.issueID)
	var wg sync.WaitGroup
	var handoffErr, mentionErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, handoffErr = f.svc.EnqueueTaskForWorkflowHandoff(context.Background(), issue, "", pgtype.UUID{})
	}()
	go func() {
		defer wg.Done()
		time.Sleep(250 * time.Millisecond) // the handoff insert is open
		_, mentionErr = f.svc.EnqueueTaskForMention(context.Background(), issue, util.MustParseUUID(other), pgtype.UUID{}, OriginDerived)
	}()
	wg.Wait()
	if handoffErr != nil {
		t.Fatalf("handoff: %v", handoffErr)
	}
	if reason, _ := AdmissionReason(mentionErr); reason != "run_cap" {
		t.Fatalf("mention = %v, want run_cap (the handoff holds the last slot)", mentionErr)
	}
	if n := f.count(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND status IN ('queued', 'deferred')`, f.issueID); n != 1 {
		t.Fatalf("open runs = %d, want 1 (cap 2, one completed)", n)
	}
}

// The same rule for delegated failure recovery.
func TestRunAdmissionRunCapHoldsThroughDelegatedRecoveryInsert(t *testing.T) {
	f, svc := seedDelegatedFailureFixture(t)
	ctx := context.Background()
	a := admitFixture{pool: f.pool, svc: svc, workspaceID: f.workspaceID, userID: f.userID, agentID: f.coordinator, issueID: f.issueID}
	a.exec(t, `UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'::jsonb), '{dispatch}', '{"run_cap_7d": 2}') WHERE id = $1`, f.workspaceID)
	failedID := f.insertWorkerTask(t, "failed", "comment", 1, 2)
	target, created, err := svc.ensureDelegatedFailureRecoveryComment(ctx, failedID)
	if err != nil || target == nil || !created {
		t.Fatalf("seed recovery: created=%v err=%v", created, err)
	}
	a.slowInsertTrigger(t, f.issueID, f.coordinator)
	other := a.newAgent(t, " mention")
	issue := a.issue(t, f.issueID)
	var wg sync.WaitGroup
	var mentionErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = svc.DispatchDelegatedFailureRecoveryComment(ctx, target.comment, pgtype.UUID{})
	}()
	go func() {
		defer wg.Done()
		time.Sleep(250 * time.Millisecond) // the recovery insert is open
		_, mentionErr = svc.EnqueueTaskForMention(ctx, issue, util.MustParseUUID(other), pgtype.UUID{}, OriginDerived)
	}()
	wg.Wait()
	if reason, _ := AdmissionReason(mentionErr); reason != "run_cap" {
		t.Fatalf("mention = %v, want run_cap (the recovery holds the last slot)", mentionErr)
	}
	if n := f.recoveryTasks(t, failedID); n != 1 {
		t.Fatalf("recovery tasks = %d, want 1", n)
	}
}
