package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

func TestStoppedIssueCheck(t *testing.T) {
	f, s, _, agent := wakeFixture(t)
	ctx := context.Background()
	ws := parseTestUUID(t, f.WorkspaceID)
	f.Cleanup(t, "DELETE FROM issue_label WHERE workspace_id=$1", ws)

	newIssue := func(title, assigneeType, assigneeID string) pgtype.UUID {
		t.Helper()
		issue := f.Issue(t, title)
		f.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issue)
		f.Cleanup(t, "DELETE FROM issue_to_label WHERE issue_id=$1", issue)
		f.Cleanup(t, testutil.DeleteTasksWhere("issue_id=$1"), issue)
		f.Exec(t, "UPDATE issue SET status='in_progress', assignee_type=NULLIF($2,''), assignee_id=NULLIF($3,'')::uuid WHERE id=$1", issue, assigneeType, assigneeID)
		return parseTestUUID(t, issue)
	}
	// A quiet time in the future makes everything already written count as old.
	check := func(service *IssueWakeupService, enabled bool) {
		t.Helper()
		if _, err := service.checkStoppedIssues(ctx, ws, enabled, time.Now().Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	runs := func(issue pgtype.UUID) int {
		t.Helper()
		return f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", issue)
	}
	marked := func(issue pgtype.UUID) bool {
		t.Helper()
		return f.Count(t, "SELECT count(*) FROM issue_to_label il JOIN issue_label l ON l.id=il.label_id WHERE il.issue_id=$1 AND l.name=$2", issue, StoppedIssueLabel) == 1
	}
	finishRuns := func(issue pgtype.UUID) {
		t.Helper()
		f.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE issue_id=$1", issue)
	}
	addRun := func(issue pgtype.UUID, status string) {
		t.Helper()
		f.Exec(t, "INSERT INTO agent_task_queue(agent_id,runtime_id,issue_id,status,priority) SELECT id,runtime_id,$2,$3,0 FROM agent WHERE id=$1", agent, issue, status)
	}

	stopped := newIssue("stopped", "agent", agent)
	orca := newIssue("tracked from Orca", "", "")
	running := newIssue("active run", "agent", agent)
	addRun(running, "running")
	queued := newIssue("queued run", "agent", agent)
	addRun(queued, "queued")
	armed := newIssue("armed wakeup", "agent", agent)
	wakeCreate(t, f, s, armed, WakeupInput{AgentID: agent, Kind: "event", EventTypes: []string{"comment.created"}, Instruction: "Wait"})
	asked := newIssue("open question", "agent", agent)
	question := f.Comment(t, util.UUIDToString(asked), "which one?")
	f.Exec(t, `UPDATE comment SET question='{}'::jsonb WHERE id=$1`, question)
	person := newIssue("assigned to a person", "member", f.UserID)
	// A parent waiting on an idle sub-issue: its child_done rule is still armed.
	parent := newIssue("open sub-issue", "agent", agent)
	child := f.Issue(t, "idle child", testutil.Cols{"status": "in_review", "parent_issue_id": util.UUIDToString(parent)})
	f.Cleanup(t, "DELETE FROM issue WHERE id=$1", child)
	if _, err := s.Tasks.Queries.CreateSystemWakeup(ctx, db.CreateSystemWakeupParams{
		ID: dbid.NewV7(), WorkspaceID: ws, IssueID: parent, EventTypes: []string{"issue.status_changed"},
		Condition: childDoneCondition, Enabled: true, SystemRule: systemRuleText(SystemRuleChildDone),
	}); err != nil {
		t.Fatal(err)
	}
	waiting := []pgtype.UUID{running, queued, armed, asked, person, parent}

	check(s, true)
	if runs(stopped) != 1 || marked(stopped) {
		t.Fatalf("first signal: runs=%d marked=%t", runs(stopped), marked(stopped))
	}
	if runs(orca) != 0 || !marked(orca) {
		t.Fatalf("no agent assignee: runs=%d marked=%t", runs(orca), marked(orca))
	}
	for i, want := range []int{1, 1, 0, 0, 0, 0} {
		if got := runs(waiting[i]); got != want || marked(waiting[i]) {
			t.Fatalf("waiting issue %d: runs=%d marked=%t", i, got, marked(waiting[i]))
		}
	}
	// The woken run is still queued: not stopped, nothing to add.
	check(s, true)
	if runs(stopped) != 1 || marked(stopped) {
		t.Fatalf("while the woken run waits: runs=%d marked=%t", runs(stopped), marked(stopped))
	}

	// It ends and nothing moved: mark it, and never wake again, also after a
	// restart (a new service over the same database).
	finishRuns(stopped)
	check(s, true)
	check(&IssueWakeupService{Tasks: s.Tasks}, true)
	if runs(stopped) != 1 || !marked(stopped) {
		t.Fatalf("still stopped: runs=%d marked=%t", runs(stopped), marked(stopped))
	}

	// Other work makes a new stop, but the check wakes once a day at most.
	addRun(stopped, "queued")
	check(s, true)
	if marked(stopped) {
		t.Fatal("an issue with a queued run kept the mark")
	}
	finishRuns(stopped)
	check(s, true)
	if runs(stopped) != 2 || !marked(stopped) {
		t.Fatalf("second stop within a day: runs=%d marked=%t", runs(stopped), marked(stopped))
	}
	f.Exec(t, "UPDATE agent_task_queue SET created_at=created_at - interval '2 days' WHERE issue_id=$1", stopped)
	check(s, true)
	if runs(stopped) != 3 || marked(stopped) {
		t.Fatalf("new stop after a day: runs=%d marked=%t", runs(stopped), marked(stopped))
	}

	// An automatic retry drops the note; the signal it continues still counts.
	retried := newIssue("retried run", "agent", agent)
	check(s, true)
	f.Exec(t, "UPDATE agent_task_queue SET status='failed', completed_at=now() WHERE issue_id=$1", retried)
	f.Exec(t, `INSERT INTO agent_task_queue(agent_id,runtime_id,issue_id,status,priority,retry_of_task_id,parent_task_id,completed_at)
		SELECT agent_id,runtime_id,issue_id,'failed',0,id,id,now() FROM agent_task_queue WHERE issue_id=$1`, retried)
	f.Exec(t, "UPDATE agent_task_queue SET created_at=created_at - interval '2 days' WHERE issue_id=$1", retried)
	check(s, true)
	if runs(retried) != 2 || !marked(retried) {
		t.Fatalf("failed run and its retry: runs=%d marked=%t", runs(retried), marked(retried))
	}

	// The issue moved after it was listed: no run.
	moved := newIssue("moved meanwhile", "agent", agent)
	f.Exec(t, "UPDATE issue SET status='in_review' WHERE id=$1", moved)
	outcome, err := s.wakeStoppedIssue(ctx, db.ListStoppedIssuesRow{ID: moved, Status: "in_progress", AssigneeType: pgtype.Text{String: "agent", Valid: true}}, nil)
	if err != nil || outcome != stoppedHeld || runs(moved) != 0 {
		t.Fatalf("moved issue: outcome=%d err=%v runs=%d", outcome, err, runs(moved))
	}

	// Recent activity is not a stop yet.
	if _, err := s.checkStoppedIssues(ctx, ws, true, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if marked(orca) {
		t.Fatal("a just-changed issue kept the mark")
	}

	// The setting is off unless it is true, and turning it off removes marks.
	check(s, true)
	f.Exec(t, `UPDATE issue SET updated_at=now() - interval '7 hours' WHERE id=$1`, orca)
	if !marked(orca) {
		t.Fatal("expected the mark back")
	}
	if _, err := s.CheckStoppedIssues(ctx); err != nil {
		t.Fatal(err)
	}
	if marked(orca) {
		t.Fatal("a workspace with the check off kept the mark")
	}
	f.Exec(t, `UPDATE workspace SET settings=COALESCE(settings,'{}'::jsonb) || '{"stopped_issue_check":true}' WHERE id=$1`, ws)
	f.Cleanup(t, `UPDATE workspace SET settings=settings - 'stopped_issue_check' WHERE id=$1`, ws)
	if _, err := s.CheckStoppedIssues(ctx); err != nil {
		t.Fatal(err)
	}
	if !marked(orca) {
		t.Fatal("the enabled workspace was not checked")
	}
}

func TestStoppedCheeseDecisionCheck(t *testing.T) {
	f, s, _, agent := wakeFixture(t)
	ctx := t.Context()
	ws := parseTestUUID(t, f.WorkspaceID)
	f.Exec(t, `INSERT INTO issue_status (workspace_id, key, name, description, category, color, position)
		VALUES ($1, 'cheese_decision', 'Cheese Decision', '', 'started', '#888888', 60)`, ws)
	f.Cleanup(t, "DELETE FROM issue_label WHERE workspace_id=$1", ws)

	newIssue := func(title, assignee string) string {
		t.Helper()
		id := f.Issue(t, title)
		f.Cleanup(t, testutil.DeleteTasksWhere("issue_id=$1"), id)
		f.Cleanup(t, "DELETE FROM issue_to_label WHERE issue_id=$1", id)
		f.Exec(t, `UPDATE issue SET status='cheese_decision',
			assignee_type=CASE WHEN $2='' THEN NULL ELSE 'agent' END,
			assignee_id=NULLIF($2,'')::uuid WHERE id=$1`, id, assignee)
		return id
	}
	addCard := func(issue string) string {
		t.Helper()
		card := f.Comment(t, issue, "Approve on GitHub?")
		f.Exec(t, `UPDATE comment SET question='{}'::jsonb WHERE id=$1`, card)
		return card
	}
	check := func(enabled bool, want int) {
		t.Helper()
		got, err := s.checkStoppedIssues(ctx, ws, enabled, time.Now().Add(time.Minute))
		if err != nil || got != want {
			t.Fatalf("sweep enabled=%t: woken=%d, want %d, err=%v", enabled, got, want, err)
		}
	}
	assertState := func(issue string, taskCount int, marked bool) {
		t.Helper()
		tasks := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", issue)
		marks := f.Count(t, `SELECT count(*) FROM issue_to_label il JOIN issue_label l ON l.id=il.label_id
			WHERE il.issue_id=$1 AND l.name=$2`, issue, StoppedIssueLabel)
		if tasks != taskCount || (marks == 1) != marked {
			t.Fatalf("issue %s: tasks=%d marks=%d, want tasks=%d marked=%t", issue, tasks, marks, taskCount, marked)
		}
	}

	mentioned := newIssue("RC-551 replay", agent)
	f.Comment(t, mentioned, "Please approve the PR, [@code-owner](mention://member/"+f.UserID+").")
	waiting := newIssue("RC-876 replay", agent)
	card := addCard(waiting)
	unassigned := newIssue("Moved by a person", "")
	armed := newIssue("Armed wakeup", agent)
	armedID := parseTestUUID(t, armed)
	f.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", armedID)
	wakeCreate(t, f, s, armedID, WakeupInput{AgentID: agent, Kind: "event", EventTypes: []string{"comment.created"}, Instruction: "Wait"})
	running := newIssue("Unfinished run", agent)
	f.Exec(t, `INSERT INTO agent_task_queue(agent_id,runtime_id,issue_id,status,priority)
		SELECT id,runtime_id,$2,'running',0 FROM agent WHERE id=$1`, agent, running)

	check(false, 0)
	assertState(mentioned, 0, false)
	assertState(unassigned, 0, false)

	check(true, 1)
	assertState(mentioned, 1, false)
	assertState(waiting, 0, false)
	assertState(unassigned, 0, true)
	assertState(armed, 0, false)
	assertState(running, 1, false)
	if got := f.Count(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2
		AND handoff_note LIKE '%question card%' AND handoff_note LIKE '%move the issue%'`, mentioned, agent); got != 1 {
		t.Fatal("expected a run for the assignee with the Cheese Decision instruction")
	}

	check(true, 0)
	f.Exec(t, "UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE issue_id=$1", mentioned)
	check(true, 0)
	assertState(mentioned, 1, true)

	// An answer or dismissal ends a card wait while leaving the status alone.
	// Dismissal can happen after a sweep already started an earlier run.
	dismissed := addCard(mentioned)
	check(true, 0)
	assertState(mentioned, 1, false)
	answer := f.Comment(t, waiting, "Approved")
	f.Exec(t, `UPDATE comment SET question_answered_at=now(), question_answer_comment_id=$2 WHERE id=$1`, card, answer)
	f.Exec(t, `UPDATE comment SET question_answered_at=now() WHERE id=$1`, dismissed)

	check(true, 2)
	assertState(mentioned, 2, false)
	assertState(waiting, 1, false)
	check(true, 0)

	// Dismissing a holds_step card changes the card but leaves the issue idle timestamp alone.
	quietIssue := newIssue("Quiet issue with a dismissed card", agent)
	quietCard := addCard(quietIssue)
	f.Exec(t, `UPDATE comment SET question='{"holds_step":"cheese_decision"}'::jsonb,
		created_at=now() - interval '1 day' WHERE id=$1`, quietCard)
	f.Exec(t, "UPDATE issue SET updated_at=now() - interval '1 day' WHERE id=$1", quietIssue)
	_, err := s.Tasks.Queries.DismissCommentQuestion(ctx, db.DismissCommentQuestionParams{
		ID: parseTestUUID(t, quietCard), WorkspaceID: ws,
	})
	if err != nil {
		t.Fatal(err)
	}

	quietSince := time.Now().Add(-stoppedIssueQuiet)
	sweep := func() {
		t.Helper()
		if _, err := s.checkStoppedIssues(ctx, ws, true, quietSince); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	assertState(quietIssue, 0, false)

	f.Exec(t, "UPDATE comment SET question_answered_at=$2 WHERE id=$1", quietCard, quietSince.Add(-time.Minute))
	sweep()
	sweep()
	assertState(quietIssue, 1, false)
}

func TestStoppedIssueCheckExplainsConflictOnlyWait(t *testing.T) {
	f, s, issue, agent := wakeFixture(t)
	ws := parseTestUUID(t, f.WorkspaceID)
	f.Cleanup(t, "DELETE FROM issue_label WHERE workspace_id=$1", ws)
	f.Cleanup(t, "DELETE FROM issue_to_label WHERE issue_id=$1", issue)
	f.Exec(t, "UPDATE issue SET status='in_progress', assignee_type='agent', assignee_id=$2 WHERE id=$1", issue, agent)
	wakeCreate(t, f, s, issue, WakeupInput{AgentID: agent, Kind: "event", Instruction: "Handle conflicts",
		Condition: condition(t, map[string]any{"type": "pull_request", "event": "conflicts"})})

	n, err := s.checkStoppedIssues(t.Context(), ws, true, time.Now().Add(time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("stopped issue check woke %d agents, want 1 (err %v)", n, err)
	}
	var note string
	f.QueryRow(t, "SELECT handoff_note FROM agent_task_queue WHERE issue_id=$1", issue).Scan(&note)
	if !strings.Contains(note, "Wakeup only watches for merge conflicts") {
		t.Fatalf("handoff note missing the wakeup reason: %q", note)
	}
}
