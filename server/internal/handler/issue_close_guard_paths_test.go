package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Close guard on workflow remaps and on PR edits with auto-linking off
// (RC-224).

// faultDBTX fails the statements fail accepts: a transient error on one read
// or write among statements that otherwise work.
type faultDBTX struct {
	db.DBTX
	fail func(sql string, args []any) bool
}

var errFaultInjected = errors.New("database unavailable")

func (f faultDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if f.fail(sql, args) {
		return errRow{err: errFaultInjected}
	}
	return f.DBTX.QueryRow(ctx, sql, args...)
}

func (f faultDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if f.fail(sql, args) {
		return nil, errFaultInjected
	}
	return f.DBTX.Query(ctx, sql, args...)
}

func (f faultDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if f.fail(sql, args) {
		return pgconn.CommandTag{}, errFaultInjected
	}
	return f.DBTX.Exec(ctx, sql, args...)
}

// handlerWithFault is the test handler whose queries fail as faultDBTX, in
// and outside transactions.
func handlerWithFault(fail func(sql string, args []any) bool) *Handler {
	return handlerWrapping(func(d db.DBTX) db.DBTX { return faultDBTX{DBTX: d, fail: fail} })
}

// wrappedTx sends a transaction's statements through d.
type wrappedTx struct {
	pgx.Tx
	d db.DBTX
}

func (w wrappedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return w.d.Exec(ctx, sql, args...)
}

func (w wrappedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return w.d.Query(ctx, sql, args...)
}

func (w wrappedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return w.d.QueryRow(ctx, sql, args...)
}

type wrappingTxStarter struct {
	base txStarter
	wrap func(db.DBTX) db.DBTX
}

func (s wrappingTxStarter) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.base.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return wrappedTx{Tx: tx, d: s.wrap(tx)}, nil
}

// handlerWrapping is the test handler with every statement, in and outside
// transactions, sent through wrap.
func handlerWrapping(wrap func(db.DBTX) db.DBTX) *Handler {
	h := *testHandler
	h.Queries = db.New(wrap(testPool))
	h.TxStarter = wrappingTxStarter{base: testHandler.TxStarter, wrap: wrap}
	return &h
}

func isQuery(sql, name string) bool { return strings.Contains(sql, "-- name: "+name+" ") }

// liveWakeup gives the issue an enabled wakeup with one queued run.
func liveWakeup(t *testing.T, issueID string) (wakeupID, taskID string) {
	t.Helper()
	agentID := seededReadyAgentID(t)
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	wakeup, err := svc.Create(context.Background(), parseUUID(issueID), parseUUID(testUserID), pgtype.UUID{},
		service.WakeupInput{AgentID: agentID, Kind: "at", AfterSeconds: 600, Instruction: "check the PR"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testPool.Exec(context.Background(), `DELETE FROM issue_wakeup WHERE issue_id = $1`, issueID) })
	var runtimeID string
	dbfx.QueryRow(t, `SELECT runtime_id::text FROM agent WHERE id = $1`, agentID).Scan(&runtimeID)
	taskID = dbfx.Task(t, agentID, testutil.Cols{
		"issue_id": issueID, "runtime_id": runtimeID, "status": "queued",
		"context": testutil.Raw("jsonb_build_object('wakeup_id', '" + uuidToString(wakeup.ID) + "')"),
	})
	return uuidToString(wakeup.ID), taskID
}

func wantWakeupLive(t *testing.T, wakeupID, taskID string, live bool) {
	t.Helper()
	var enabled bool
	var taskStatus string
	dbfx.QueryRow(t, `SELECT enabled FROM issue_wakeup WHERE id = $1`, wakeupID).Scan(&enabled)
	dbfx.QueryRow(t, `SELECT status FROM agent_task_queue WHERE id = $1`, taskID).Scan(&taskStatus)
	if live && (!enabled || taskStatus != "queued") {
		t.Fatalf("wakeup enabled=%v, run %s; want enabled and queued", enabled, taskStatus)
	}
	if !live && (enabled || taskStatus != "cancelled") {
		t.Fatalf("wakeup enabled=%v, run %s; want ended and cancelled", enabled, taskStatus)
	}
}

func wantStatuses(t *testing.T, want map[string]string) {
	t.Helper()
	for id, status := range want {
		if got := issueStatusForTest(t, id); got != status {
			t.Fatalf("issue %s status = %s, want %s", id, got, status)
		}
	}
}

// wantGenericRemapRefusal checks a refused remap names no issue, PR or count:
// the caller may not see every project the workflow covers.
func wantGenericRemapRefusal(t *testing.T, resp *testutil.Response, private ...string) {
	t.Helper()
	resp.Want(http.StatusUnprocessableEntity)
	body := resp.Map()
	if body["code"] != closeGuardCode || len(body) != 2 {
		t.Fatalf("refusal = %s, want only error and code %s", resp.Text(), closeGuardCode)
	}
	for _, s := range private {
		if strings.Contains(resp.Text(), s) {
			t.Fatalf("refusal %s discloses %q", resp.Text(), s)
		}
	}
}

// remapGuardIssues puts two in-review issues in a new project, each closed by
// its own open PR (#1, #2), plus an in-progress one. PR #3 only names the two
// reviewed issues: it keeps them linked to an open PR, so merging #1 or #2
// does not complete them on its own.
func remapGuardIssues(t *testing.T, inst int64) (projectID string, a, b, c IssueResponse) {
	t.Helper()
	seedTestCatalog(t)
	resetDefaultWorkflow(t)
	t.Setenv("GITHUB_WEBHOOK_SECRET", closeGuardSecret)
	a = prAutoCompleteTestIssue(t, "remap guard a", inst)
	b = prAutoCompleteTestIssue(t, "remap guard b", 0)
	c = prAutoCompleteTestIssue(t, "remap guard c", 0)
	projectID = createWorkflowTestProject(t, "Remap guard project")
	dbfx.Exec(t, `UPDATE issue SET project_id = $1, status = 'in_review' WHERE id IN ($2, $3)`, projectID, a.ID, b.ID)
	dbfx.Exec(t, `UPDATE issue SET project_id = $1 WHERE id = $2`, projectID, c.ID)
	fireCloseGuardPR(t, inst, 1, "Closes "+a.Identifier, "", "open", "main")
	fireCloseGuardPR(t, inst, 2, "Fix filters", "Fixes "+b.Identifier, "open", "main")
	fireCloseGuardPR(t, inst, 3, a.Identifier+" "+b.Identifier+" follow-up", "", "open", "main")
	return projectID, a, b, c
}

func projectWorkflowRaw(t *testing.T, projectID string) string {
	t.Helper()
	var id *string
	dbfx.QueryRow(t, `SELECT workflow_id::text FROM project WHERE id = $1`, projectID).Scan(&id)
	if id == nil {
		return ""
	}
	return *id
}

// Switching a project's workflow cannot move an issue into Done while an open
// PR closes it. The whole switch is refused: no project, status, wakeup or
// queue change, for any issue. Once both PRs merge the same switch passes.
func TestCloseGuard_ProjectSwitchIntoDoneRefusedAtomically(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797101
	projectID, a, b, c := remapGuardIssues(t, inst)
	wakeupID, taskID := liveWakeup(t, a.ID)
	wf := createTestWorkflow(t, "Remap guard "+workflowTestSuffix())
	body := map[string]any{"workflow_id": wf.ID, "status_mapping": map[string]string{"in_review": "done", "in_progress": "todo"}}
	before := map[string]string{a.ID: "in_review", b.ID: "in_review", c.ID: "in_progress"}
	private := []string{a.ID, b.ID, a.Identifier, b.Identifier, "/pull/1", "/pull/2"}

	wantGenericRemapRefusal(t, setProjectWorkflow(t, projectID, body), private...)
	wantStatuses(t, before)
	wantWakeupLive(t, wakeupID, taskID, true)
	if got := projectWorkflowRaw(t, projectID); got != "" {
		t.Fatalf("refused switch left the project on workflow %s", got)
	}

	// One blocker merged, the other still open: still refused, no waiver.
	fireCloseGuardPR(t, inst, 1, "Closes "+a.Identifier, "", "merged", "main")
	wantGenericRemapRefusal(t, setProjectWorkflow(t, projectID, body), private...)
	wantStatuses(t, before)
	wantWakeupLive(t, wakeupID, taskID, true)

	fireCloseGuardPR(t, inst, 2, "Fix filters", "Fixes "+b.Identifier, "merged", "main")
	setProjectWorkflow(t, projectID, body).Want(http.StatusOK)
	wantStatuses(t, map[string]string{a.ID: "done", b.ID: "done", c.ID: "todo"})
	wantWakeupLive(t, wakeupID, taskID, false)
	if got := projectWorkflowRaw(t, projectID); got != wf.ID {
		t.Fatalf("project workflow = %q, want %s", got, wf.ID)
	}
}

// A remap into a status outside Done is not guarded.
func TestCloseGuard_ProjectSwitchOutsideDonePasses(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	projectID, a, b, c := remapGuardIssues(t, 8797102)
	wf := createTestWorkflow(t, "Remap guard todo "+workflowTestSuffix())
	setProjectWorkflow(t, projectID, map[string]any{
		"workflow_id": wf.ID, "status_mapping": map[string]string{"in_review": "todo", "in_progress": "cancelled"},
	}).Want(http.StatusOK)
	wantStatuses(t, map[string]string{a.ID: "todo", b.ID: "todo", c.ID: "cancelled"})
}

// Editing a workflow shared by two projects is refused as a whole when the
// remap would move a guarded issue in either into Done.
func TestCloseGuard_WorkflowEditIntoDoneRefusedAtomically(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797103
	projectID, a, b, c := remapGuardIssues(t, inst)
	wf := createTestWorkflow(t, "Shared remap guard "+workflowTestSuffix(), "in_progress", "in_review")
	other := createWorkflowTestProject(t, "Remap guard second project")
	setProjectWorkflow(t, projectID, map[string]any{"workflow_id": wf.ID}).Want(http.StatusOK)
	setProjectWorkflow(t, other, map[string]any{"workflow_id": wf.ID}).Want(http.StatusOK)
	dbfx.Exec(t, `UPDATE issue SET project_id = $1 WHERE id = $2`, other, b.ID)
	wakeupID, taskID := liveWakeup(t, b.ID)
	edit := func(body map[string]any) *testutil.Response {
		return testutil.Call(t, testHandler.UpdateIssueWorkflow, withURLParam(workflowRequest("PATCH", "/api/issue-workflows/"+wf.ID, body), "id", wf.ID))
	}
	body := map[string]any{"steps": statusSteps("backlog", "blocked"), "status_mapping": map[string]string{"in_review": "done", "in_progress": "todo"}}

	wantGenericRemapRefusal(t, edit(body), a.ID, b.ID, a.Identifier, b.Identifier, "/pull/1", "/pull/2")
	wantStatuses(t, map[string]string{a.ID: "in_review", b.ID: "in_review", c.ID: "in_progress"})
	wantWakeupLive(t, wakeupID, taskID, true)
	if n := dbfx.Count(t, `SELECT count(*) FROM issue_workflow WHERE id = $1 AND steps::text LIKE '%in_review%'`, wf.ID); n != 1 {
		t.Fatalf("refused edit changed the workflow's steps")
	}

	// Only b's PR is still open: the edit is still refused as a whole.
	fireCloseGuardPR(t, inst, 1, "Closes "+a.Identifier, "", "merged", "main")
	wantGenericRemapRefusal(t, edit(body))
	wantStatuses(t, map[string]string{a.ID: "in_review", b.ID: "in_review", c.ID: "in_progress"})

	fireCloseGuardPR(t, inst, 2, "Fix filters", "Fixes "+b.Identifier, "closed", "main")
	edit(body).Want(http.StatusOK)
	wantStatuses(t, map[string]string{a.ID: "done", b.ID: "done", c.ID: "todo"})
	wantWakeupLive(t, wakeupID, taskID, false)
}

func setAutoLinkOffForTest(t *testing.T, key string) {
	t.Helper()
	var previous []byte
	dbfx.QueryRow(t, `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&previous)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings = $1 WHERE id = $2`, previous, testWorkspaceID)
	})
	dbfx.Exec(t, `UPDATE workspace SET settings = COALESCE(settings, '{}'::jsonb) || jsonb_build_object($1::text, false) WHERE id = $2`, key, testWorkspaceID)
}

func closeIntentForTest(t *testing.T, issueID string, prNumber int32) bool {
	t.Helper()
	var intent bool
	dbfx.QueryRow(t, `SELECT ipr.close_intent FROM issue_pull_request ipr JOIN github_pull_request pr ON pr.id = ipr.pull_request_id
		WHERE ipr.issue_id = $1 AND pr.pr_number = $2`, issueID, prNumber).Scan(&intent)
	return intent
}

// With auto-linking off, editing a PR moves the blocker on the links it
// already has, in both directions, and never adds or drops a link.
func TestCloseGuard_AutoLinkOffEditRefreshesExistingLinks(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797104
	issue := closeGuardIssue(t, "auto-link off edit", inst)
	fresh := prAutoCompleteTestIssue(t, "auto-link off, not linked", 0)
	setAutoLinkOffForTest(t, "github_auto_link_prs_enabled")

	// #3 only named the issue; adding a closing keyword makes it block.
	fireCloseGuardPR(t, inst, 3, issue.Identifier+" follow-up", "Closes "+issue.Identifier+"\nCloses "+fresh.Identifier, "open", "main")
	wantCloseRefused(t, setStatusAs(t, testUserID, issue.ID, "done"), 1, 2, 3)
	if n, m := linkedPRCountForTest(t, issue.ID), linkedPRCountForTest(t, fresh.ID); n != 4 || m != 0 {
		t.Fatalf("links: issue %d (want 4), unlinked issue %d (want 0)", n, m)
	}

	// Removing every keyword clears every blocker; the links stay.
	fireCloseGuardPR(t, inst, 1, issue.Identifier+" filters", "", "open", "main")
	fireCloseGuardPR(t, inst, 2, "Fix filters", "", "open", "main")
	fireCloseGuardPR(t, inst, 3, issue.Identifier+" follow-up", "", "open", "main")
	if n := linkedPRCountForTest(t, issue.ID); n != 4 {
		t.Fatalf("want the 4 links kept, got %d", n)
	}
	wantStatus(t, setStatusAs(t, testUserID, issue.ID, "done"), http.StatusOK)
}

// pauseAfterUpsertDBTX runs pause once, at the first GetWorkspace after the PR
// upsert: the delivery has written its PR row but not yet refreshed intent.
type pauseAfterUpsertDBTX struct {
	db.DBTX
	upserted *bool
	once     *sync.Once
	pause    func()
}

func (p pauseAfterUpsertDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if isQuery(sql, "UpsertGitHubPullRequest") {
		*p.upserted = true
	}
	if isQuery(sql, "GetWorkspace") && *p.upserted {
		p.once.Do(p.pause)
	}
	return p.DBTX.QueryRow(ctx, sql, args...)
}

// With auto-linking off, an older edit that resumes after a newer one was
// fully applied cannot clear the newer edit's blocker.
func TestCloseGuard_AutoLinkOffOlderEditCannotClearNewerIntent(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797108
	issue := closeGuardIssue(t, "auto-link off older edit", inst)
	setAutoLinkOffForTest(t, "github_auto_link_prs_enabled")

	upserted := false
	once := &sync.Once{}
	paused := handlerWrapping(func(d db.DBTX) db.DBTX {
		return pauseAfterUpsertDBTX{DBTX: d, upserted: &upserted, once: once, pause: func() {
			fireCloseGuardPR(t, inst, 1, "Fixes "+issue.Identifier, "", "open", "main")
		}}
	})
	// The removal is delivered first, pauses after its PR write, and resumes
	// once the newer closing edit has been applied.
	fireCloseGuardPRVia(t, paused, inst, 1, issue.Identifier+" filters", "", "open", "main")
	if !upserted {
		t.Fatalf("the older edit never reached its PR write")
	}
	var title string
	dbfx.QueryRow(t, `SELECT title FROM github_pull_request WHERE workspace_id = $1 AND pr_number = 1`, testWorkspaceID).Scan(&title)
	if title != "Fixes "+issue.Identifier {
		t.Fatalf("stored title = %q, want the newer edit", title)
	}
	wantCloseRefused(t, setStatusAs(t, testUserID, issue.ID, "done"), 1, 2)

	// A later genuine removal still clears it.
	fireCloseGuardPR(t, inst, 1, issue.Identifier+" filters", "", "open", "main")
	wantCloseRefused(t, setStatusAs(t, testUserID, issue.ID, "done"), 2)
}

// sameSecondEdit is one of two PR #1 edits GitHub stamps with the same
// updated_at second. The older one is delivered first.
type sameSecondEdit struct{ title, body string }

// sameSecondCases: the newer edit decides the blocker, for title and
// body-only edits, adding and removing the keyword.
func sameSecondCases(identifier string) []struct {
	name         string
	setup        sameSecondEdit
	older, newer sameSecondEdit
	blocks       bool
} {
	closes := "Fixes " + identifier
	return []struct {
		name         string
		setup        sameSecondEdit
		older, newer sameSecondEdit
		blocks       bool
	}{
		{"title removal then closing", sameSecondEdit{closes, ""}, sameSecondEdit{identifier + " filters", ""}, sameSecondEdit{closes, ""}, true},
		{"body removal then closing", sameSecondEdit{"Session cleanup " + identifier, closes}, sameSecondEdit{"Session cleanup " + identifier, ""}, sameSecondEdit{"Session cleanup " + identifier, closes}, true},
		{"body closing then removal", sameSecondEdit{"Session cleanup " + identifier, ""}, sameSecondEdit{"Session cleanup " + identifier, closes}, sameSecondEdit{"Session cleanup " + identifier, ""}, false},
	}
}

func wantPR1Blocks(t *testing.T, issueID string, blocks bool) {
	t.Helper()
	if got := closeIntentForTest(t, issueID, 1); got != blocks {
		t.Fatalf("#1 close intent = %v, want %v", got, blocks)
	}
	w := setStatusAs(t, testUserID, issueID, "done")
	if blocks {
		wantCloseRefused(t, w, 1)
		return
	}
	wantStatus(t, w, http.StatusOK)
}

// With auto-linking off, two edits in the same second: the older delivery
// pauses after its PR write and resumes once the newer one was applied in
// full. The blocker follows the newer edit, which the mirror keeps.
func TestCloseGuard_AutoLinkOffSameSecondEditsFollowNewer(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	t.Setenv("GITHUB_WEBHOOK_SECRET", closeGuardSecret)
	for i, tc := range sameSecondCases("ID") {
		t.Run(tc.name, func(t *testing.T) {
			inst := int64(8797120 + i)
			issue := prAutoCompleteTestIssue(t, "same-second edit "+tc.name, inst)
			c := sameSecondCases(issue.Identifier)[i]
			fireCloseGuardPR(t, inst, 1, c.setup.title, c.setup.body, "open", "main")
			setAutoLinkOffForTest(t, "github_auto_link_prs_enabled")
			second := time.Now().UTC().Add(time.Hour).Truncate(time.Second).Format(time.RFC3339)

			upserted := false
			once := &sync.Once{}
			paused := handlerWrapping(func(d db.DBTX) db.DBTX {
				return pauseAfterUpsertDBTX{DBTX: d, upserted: &upserted, once: once, pause: func() {
					testutil.Call(t, testHandler.HandleGitHubWebhook, closeGuardPRRequest(inst, 1, c.newer.title, c.newer.body, "open", "main", second)).Want(http.StatusAccepted)
				}}
			})
			testutil.Call(t, paused.HandleGitHubWebhook, closeGuardPRRequest(inst, 1, c.older.title, c.older.body, "open", "main", second)).Want(http.StatusAccepted)
			if !upserted {
				t.Fatalf("the older edit never reached its PR write")
			}
			var title string
			dbfx.QueryRow(t, `SELECT title FROM github_pull_request WHERE workspace_id = $1 AND pr_number = 1`, testWorkspaceID).Scan(&title)
			if title != c.newer.title {
				t.Fatalf("stored title = %q, want the newer edit's %q", title, c.newer.title)
			}
			if n := linkedPRCountForTest(t, issue.ID); n != 1 {
				t.Fatalf("links = %d, want 1", n)
			}
			wantPR1Blocks(t, issue.ID, c.blocks)
		})
	}
}

// beforeRefreshDBTX runs pause once, just before the close intent refresh:
// inside the older delivery's transaction, after its PR write.
type beforeRefreshDBTX struct {
	db.DBTX
	once  *sync.Once
	pause func()
}

func (b beforeRefreshDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if isQuery(sql, "RefreshGitHubPullRequestCloseIntent") {
		b.once.Do(b.pause)
	}
	return b.DBTX.Exec(ctx, sql, args...)
}

// The same race with both deliveries running at once: the newer edit arrives
// while the older one is between its PR write and its intent refresh. It
// waits for the older transaction, then wins both the row and the intent.
func TestCloseGuard_AutoLinkOffSameSecondEditsSerialize(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	t.Setenv("GITHUB_WEBHOOK_SECRET", closeGuardSecret)
	for i, tc := range sameSecondCases("ID") {
		t.Run(tc.name, func(t *testing.T) {
			inst := int64(8797130 + i)
			issue := prAutoCompleteTestIssue(t, "concurrent same-second edit "+tc.name, inst)
			c := sameSecondCases(issue.Identifier)[i]
			fireCloseGuardPR(t, inst, 1, c.setup.title, c.setup.body, "open", "main")
			setAutoLinkOffForTest(t, "github_auto_link_prs_enabled")
			second := time.Now().UTC().Add(time.Hour).Truncate(time.Second).Format(time.RFC3339)

			newer := make(chan int, 1)
			blocked := false
			once := &sync.Once{}
			older := handlerWrapping(func(d db.DBTX) db.DBTX {
				return beforeRefreshDBTX{DBTX: d, once: once, pause: func() {
					go func() {
						w := httptest.NewRecorder()
						testHandler.HandleGitHubWebhook(w, closeGuardPRRequest(inst, 1, c.newer.title, c.newer.body, "open", "main", second))
						newer <- w.Code
					}()
					for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && !blocked; time.Sleep(20 * time.Millisecond) {
						var n int
						testPool.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
							WHERE wait_event_type = 'Lock' AND query LIKE '%name: UpsertGitHubPullRequest%' AND query NOT LIKE '%pg_stat_activity%'`).Scan(&n)
						blocked = n > 0
					}
				}}
			})
			testutil.Call(t, older.HandleGitHubWebhook, closeGuardPRRequest(inst, 1, c.older.title, c.older.body, "open", "main", second)).Want(http.StatusAccepted)
			if code := <-newer; code != http.StatusAccepted {
				t.Fatalf("newer delivery: %d", code)
			}
			if !blocked {
				t.Fatalf("the newer PR write never waited on the older delivery")
			}
			var title string
			dbfx.QueryRow(t, `SELECT title FROM github_pull_request WHERE workspace_id = $1 AND pr_number = 1`, testWorkspaceID).Scan(&title)
			if title != c.newer.title {
				t.Fatalf("stored title = %q, want the newer edit's %q", title, c.newer.title)
			}
			wantPR1Blocks(t, issue.ID, c.blocks)
		})
	}
}

// With the master GitHub switch off, PR edits change no blocker.
func TestCloseGuard_GitHubOffLeavesIntent(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797105
	issue := closeGuardIssue(t, "github off", inst)
	setAutoLinkOffForTest(t, "github_enabled")
	fireCloseGuardPR(t, inst, 1, issue.Identifier+" filters", "", "open", "main")
	fireCloseGuardPR(t, inst, 3, issue.Identifier+" follow-up", "Closes "+issue.Identifier, "open", "main")
	if !closeIntentForTest(t, issue.ID, 1) || closeIntentForTest(t, issue.ID, 3) {
		t.Fatalf("GitHub off: intent changed on #1 or #3")
	}
}

// With auto-linking off, a failed refresh changes no blocker, and the next
// delivery applies the PR's text, including a genuine removal.
func TestCloseGuard_AutoLinkOffFailedRefreshKeepsIntent(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797106
	issue := closeGuardIssue(t, "auto-link off failure", inst)
	setAutoLinkOffForTest(t, "github_auto_link_prs_enabled")
	failing := handlerWithFault(func(sql string, _ []any) bool {
		return strings.Contains(sql, "UPDATE issue_pull_request") && strings.Contains(sql, "close_intent")
	})

	fireCloseGuardPRVia(t, failing, inst, 1, issue.Identifier+" filters", "", "open", "main")
	fireCloseGuardPRVia(t, failing, inst, 3, issue.Identifier+" follow-up", "Closes "+issue.Identifier, "open", "main")
	if !closeIntentForTest(t, issue.ID, 1) || closeIntentForTest(t, issue.ID, 3) {
		t.Fatalf("a failed refresh changed intent on #1 or #3")
	}

	// Retry: #3 now blocks and #1's removal is applied.
	fireCloseGuardPR(t, inst, 1, issue.Identifier+" filters", "", "open", "main")
	fireCloseGuardPR(t, inst, 3, issue.Identifier+" follow-up", "Closes "+issue.Identifier, "open", "main")
	wantCloseRefused(t, setStatusAs(t, testUserID, issue.ID, "done"), 2, 3)
}

// With auto-linking off here, an identifier another bound workspace links
// automatically is not this workspace's to close.
func TestCloseGuard_AutoLinkOffIdentifierOwnedElsewhere(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797107
	setWorkspaceIssuePrefixForTest(t, "CGE")
	// Bind the other workspace first: binding clears the installation's rows.
	otherWS := bindSecondWorkspaceForTest(t, "close-guard-owned-elsewhere", "CGE", inst)
	issue := closeGuardIssue(t, "owned elsewhere", inst)
	t.Cleanup(func() {
		bg := context.Background()
		testPool.Exec(bg, `DELETE FROM issue_pull_request WHERE pull_request_id IN (SELECT id FROM github_pull_request WHERE workspace_id = $1)`, otherWS)
		testPool.Exec(bg, `DELETE FROM github_pull_request WHERE workspace_id = $1`, otherWS)
		testPool.Exec(bg, `DELETE FROM issue WHERE workspace_id = $1`, otherWS)
	})
	setAutoLinkOffForTest(t, "github_auto_link_prs_enabled")

	// Only this workspace has the number: the keyword counts here.
	fireCloseGuardPR(t, inst, 3, issue.Identifier+" follow-up", "Closes "+issue.Identifier, "open", "main")
	if !closeIntentForTest(t, issue.ID, 3) {
		t.Fatalf("unique identifier: #3 should block")
	}

	dbfx.Issue(t, "same number elsewhere", testutil.Cols{"workspace_id": uuidToString(otherWS), "number": issue.Number, "status": "in_progress"})
	fireCloseGuardPR(t, inst, 1, "Closes "+issue.Identifier, "", "open", "main")
	fireCloseGuardPR(t, inst, 2, "Fix filters", "Fixes "+issue.Identifier, "open", "main")
	fireCloseGuardPR(t, inst, 3, issue.Identifier+" follow-up", "Closes "+issue.Identifier, "open", "main")
	if n := linkedPRCountForTest(t, issue.ID); n != 4 {
		t.Fatalf("want the 4 existing links only, got %d", n)
	}
	wantStatus(t, setStatusAs(t, testUserID, issue.ID, "done"), http.StatusOK)
}

// Main parity for the RC-218 final finding. A and B are linked
// automatically. An open edit removes A while B's lookup or exclusion read
// fails, then B alone merges with no clean edit in between, and the merge is
// redelivered. A stays unlinked with its status, wakeup and queued run; B's
// merge completes B. The auto-link path is unchanged from main.
func TestCloseGuard_RemovedIssueSurvivesMergeAfterFailedRead(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	for i, read := range []string{"GetIssueByNumber", "IsPullRequestExcludedFromIssue"} {
		t.Run(read, func(t *testing.T) {
			inst := int64(8797110 + i)
			t.Setenv("GITHUB_WEBHOOK_SECRET", closeGuardSecret)
			a := prAutoCompleteTestIssue(t, "removed before merge", inst)
			b := prAutoCompleteTestIssue(t, "merged alone", 0)
			wakeupID, taskID := liveWakeup(t, a.ID)

			fireCloseGuardPR(t, inst, 7, "Closes "+a.Identifier, "Closes "+b.Identifier, "open", "main")
			if linkedPRCountForTest(t, a.ID) != 1 || linkedPRCountForTest(t, b.ID) != 1 {
				t.Fatalf("A and B should both be linked")
			}
			failing := handlerWithFault(func(sql string, args []any) bool {
				switch {
				case read == "GetIssueByNumber" && isQuery(sql, read):
					return len(args) == 2 && args[1] == b.Number
				case read == "IsPullRequestExcludedFromIssue" && isQuery(sql, read):
					return len(args) == 2 && args[0] == parseUUID(b.ID)
				}
				return false
			})
			fireCloseGuardPRVia(t, failing, inst, 7, "Session fix", "Closes "+b.Identifier, "open", "main")
			fireCloseGuardPR(t, inst, 7, "Session fix", "Closes "+b.Identifier, "merged", "main")
			fireCloseGuardPR(t, inst, 7, "Session fix", "Closes "+b.Identifier, "merged", "main")

			if n := linkedPRCountForTest(t, a.ID); n != 0 {
				t.Fatalf("A has %d links after merge, want 0", n)
			}
			wantStatuses(t, map[string]string{a.ID: "in_progress", b.ID: "done"})
			wantWakeupLive(t, wakeupID, taskID, true)
			if linkedPRCountForTest(t, b.ID) != 1 {
				t.Fatalf("B lost its link on retry")
			}
		})
	}
}
