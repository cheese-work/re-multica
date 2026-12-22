package service

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/dispatch"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type admitFixture struct {
	pool                                  *pgxpool.Pool
	svc                                   *TaskService
	workspaceID, userID, agentID, issueID string
}

func newAdmitFixture(t *testing.T, policy string) admitFixture {
	t.Helper()
	pool := sharedTestPool(t)
	ctx := context.Background()
	f := admitFixture{pool: pool, svc: &TaskService{Queries: db.New(pool), TxStarter: pool, Bus: events.New()}}
	f.workspaceID, f.userID, f.agentID, f.issueID = seedAttributionFixture(t, pool)
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE agent_id = $1`, f.agentID)
		pool.Exec(context.Background(), `DELETE FROM comment WHERE issue_id IN (SELECT id FROM issue WHERE workspace_id = $1)`, f.workspaceID)
		pool.Exec(context.Background(), `DELETE FROM issue WHERE workspace_id = $1`, f.workspaceID)
	})
	if err := f.svc.Queries.SeedIssueStatusEntries(ctx, util.MustParseUUID(f.workspaceID)); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE issue SET status = 'todo' WHERE id = $1`, f.issueID)
	if policy != "" {
		f.exec(t, `UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'::jsonb), '{dispatch}', $2::jsonb) WHERE id = $1`, f.workspaceID, policy)
	}
	return f
}

func (f admitFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (f admitFixture) issue(t *testing.T, id string) db.Issue {
	t.Helper()
	issue, err := f.svc.Queries.GetIssue(context.Background(), util.MustParseUUID(id))
	if err != nil {
		t.Fatal(err)
	}
	return issue
}

func (f admitFixture) newIssue(t *testing.T, status string) string {
	t.Helper()
	var id string
	if err := f.pool.QueryRow(context.Background(), `
		INSERT INTO issue (workspace_id, title, creator_type, creator_id, assignee_type, assignee_id, priority, status, number)
		VALUES ($1, 'admit other', 'member', $2, 'agent', $3, 'medium', $4, (SELECT COALESCE(max(number), 0) + 1 FROM issue WHERE workspace_id = $1)) RETURNING id`,
		f.workspaceID, f.userID, f.agentID, status).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f admitFixture) completedTask(t *testing.T, issueID, headSHA string) {
	t.Helper()
	f.exec(t, `INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, completed_at, context)
		SELECT id, runtime_id, $2, 'completed', now(), CASE WHEN $3 = '' THEN NULL ELSE jsonb_build_object('head_sha', $3::text) END
		FROM agent WHERE id = $1`, f.agentID, issueID, headSHA)
}

func wantReason(t *testing.T, err error, want dispatch.ReasonCode) {
	t.Helper()
	got, _ := AdmissionReason(err)
	if want == "" && err != nil {
		t.Fatalf("want admitted, got %v", err)
	}
	if got != want {
		t.Fatalf("decline reason = %q (err %v), want %q", got, err, want)
	}
}

func TestRunAdmissionIsInertWithoutPolicy(t *testing.T) {
	f := newAdmitFixture(t, "")
	f.completedTask(t, f.issueID, "abc")
	_, err := f.svc.EnqueueTaskForIssue(context.Background(), f.issue(t, f.issueID))
	wantReason(t, err, "")
}

func TestRunAdmissionPausedRefusesDerivedButNotHumanMention(t *testing.T) {
	f := newAdmitFixture(t, `{"paused": true, "paused_reason": "incident"}`)
	ctx := context.Background()
	_, err := f.svc.EnqueueTaskForIssue(ctx, f.issue(t, f.issueID))
	wantReason(t, err, dispatch.ReasonDispatchPaused)

	var commentID string
	if err := f.pool.QueryRow(ctx, `INSERT INTO comment (issue_id, author_type, author_id, content, workspace_id)
		VALUES ($1, 'member', $2, 'please look', $3) RETURNING id`, f.issueID, f.userID, f.workspaceID).Scan(&commentID); err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.EnqueueTaskForMention(ctx, f.issue(t, f.issueID), util.MustParseUUID(f.agentID), util.MustParseUUID(commentID), OriginNamed)
	wantReason(t, err, "")
}

func TestRunAdmissionRunCapBlocksIssue(t *testing.T) {
	f := newAdmitFixture(t, `{"run_cap_7d": 2}`)
	f.completedTask(t, f.issueID, "")
	f.completedTask(t, f.issueID, "")
	_, err := f.svc.EnqueueTaskForIssue(context.Background(), f.issue(t, f.issueID))
	wantReason(t, err, dispatch.ReasonRunCap)
	if got := f.issue(t, f.issueID).Status; got != "blocked" {
		t.Fatalf("issue status = %q, want blocked", got)
	}
}

func TestRunAdmissionWIPFullThenPullOnClose(t *testing.T) {
	f := newAdmitFixture(t, `{"wip_cap": 1}`)
	ctx := context.Background()
	started := f.newIssue(t, "in_progress")
	_, err := f.svc.EnqueueTaskForIssue(ctx, f.issue(t, f.issueID))
	wantReason(t, err, dispatch.ReasonWIPFull)

	f.exec(t, `UPDATE issue SET status = 'done' WHERE id = $1`, started)
	f.svc.PullNextTodo(ctx, util.MustParseUUID(started))
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND status = 'queued'`, f.issueID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("queued runs on the oldest todo issue = %d, want 1", n)
	}
}

func TestRunAdmissionHeadAnsweredAndUnchanged(t *testing.T) {
	f := newAdmitFixture(t, `{}`)
	ctx := context.Background()
	q := f.svc.Queries
	req := admitRequest{IssueID: util.MustParseUUID(f.issueID), AgentID: util.MustParseUUID(f.agentID)}

	req.ClockWakeup = true
	wantReason(t, admitIssueRun(ctx, q, req), "") // no completed run yet

	f.completedTask(t, f.issueID, "head-1")
	wantReason(t, admitIssueRun(ctx, q, req), dispatch.ReasonUnchanged)
	f.exec(t, `INSERT INTO comment (issue_id, author_type, author_id, content, workspace_id) VALUES ($1, 'member', $2, 'new input', $3)`, f.issueID, f.userID, f.workspaceID)
	wantReason(t, admitIssueRun(ctx, q, req), "")

	req.ClockWakeup = false
	req.HeadSHA = "head-1"
	wantReason(t, admitIssueRun(ctx, q, req), dispatch.ReasonHeadAnswered)
	req.HeadSHA = "head-2"
	wantReason(t, admitIssueRun(ctx, q, req), "")
}
