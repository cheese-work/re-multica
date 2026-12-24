package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Delivery classes (RC-308). With the delivery gate on, a merge whose changes
// every merged repository's .multica/delivery.toml calls "none" is done at
// merge; "pipeline" and "live" enter the merge status and wait for the
// deployment; an unclassified merge enters the merge status as before.

type deliveryClassTest struct {
	t        *testing.T
	ancestry *fakeDeployAncestry
	agent    string
	project  string
	suffix   string
}

func newDeliveryClassTest(t *testing.T) deliveryClassTest {
	t.Helper()
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	ancestry := &fakeDeployAncestry{contains: map[string]bool{}, classes: map[string]string{}}
	useDeployAncestryForTest(t, ancestry)
	setDeliveryGateForTest(t, true)
	return deliveryClassTest{t: t, ancestry: ancestry, agent: agent, project: mergeHandoffProject(t, agent), suffix: workflowTestSuffix()}
}

// repo names a repository whose merged pull requests have the given class;
// an empty class is a repository without readable rules.
func (d deliveryClassTest) repo(name, class string) string {
	repo := name + "-" + d.suffix
	if class != "" {
		d.ancestry.classes[repo] = class
	}
	d.ancestry.contains[repo+"@new"] = true
	return repo
}

// issue creates an issue in in_progress in the handoff project.
func (d deliveryClassTest) issue() string {
	d.t.Helper()
	issue := dbfx.Issue(d.t, "delivery class", testutil.Cols{"project_id": d.project, "status": "in_progress"})
	dbfx.Cleanup(d.t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issue)
	dbfx.Cleanup(d.t, "DELETE FROM agent_task_queue WHERE issue_id=$1", issue)
	return issue
}

// merge creates an issue in in_progress with a merged pull request in each repo
// and runs the merge automation.
func (d deliveryClassTest) merge(repos ...string) string {
	d.t.Helper()
	issue := d.issue()
	for i, repo := range repos {
		mergedPRForDeployTest(d.t, issue, 1, repo, int32(i+1))
	}
	testHandler.maybeAutoCompleteIssue(context.Background(), parseUUID(testWorkspaceID), parseUUID(issue), nil)
	return issue
}

// expect checks the issue's status and run count.
func (d deliveryClassTest) expect(issue, status string, runs int) {
	d.t.Helper()
	got, _, _ := issueStatusAndAssignee(d.t, issue)
	if n := len(issueTasksForTest(d.t, issue)); got != status || n != runs {
		d.t.Fatalf("status/runs = %s/%d, want %s/%d", got, n, status, runs)
	}
}

func TestDeliveryClassNoneIsDoneAtMergeWithoutARun(t *testing.T) {
	d := newDeliveryClassTest(t)
	d.expect(d.merge(d.repo("docs", "none"), d.repo("design", "none")), "done", 0)
}

// held checks the class an issue's merge is waiting on a deployment for.
func (d deliveryClassTest) held(issue, class string) {
	d.t.Helper()
	var got string
	dbfx.QueryRow(d.t, `SELECT COALESCE(metadata->>'delivery_wait', '') FROM issue WHERE id = $1`, issue).Scan(&got)
	if got != class {
		d.t.Fatalf("delivery_wait = %q, want %q", got, class)
	}
}

func (d deliveryClassTest) sweep() {
	d.t.Helper()
	if err := testHandler.checkDeployments(context.Background()); err != nil {
		d.t.Fatal(err)
	}
}

// deploy records sha as repo's live deployment and sweeps. "new" contains the
// repo's merge; any other sha does not, unless a test says so.
func (d deliveryClassTest) deploy(repo, sha string) {
	d.t.Helper()
	if err := testHandler.saveDeployment(context.Background(), parseUUID(testWorkspaceID), "acme", repo, "live", sha, time.Now(), time.Now().UnixNano()); err != nil {
		d.t.Fatal(err)
	}
	d.sweep()
}

func TestDeliveryClassUnclassifiedMergesHandOffAtMerge(t *testing.T) {
	d := newDeliveryClassTest(t)
	issue := d.merge(d.repo("web", "live"), d.repo("plain", ""))
	d.expect(issue, "in_review", 1)
	d.held(issue, "")
}

func TestDeliveryClassPipelineIsDoneOnceDeployed(t *testing.T) {
	d := newDeliveryClassTest(t)
	ci, docs := d.repo("ci", "pipeline"), d.repo("docs", "none")
	issue := d.merge(ci, docs)
	d.expect(issue, "in_review", 0)
	d.held(issue, "pipeline")

	d.deploy(ci, "old")
	d.deploy(docs, "new")
	d.expect(issue, "in_review", 0)
	d.deploy(ci, "new")
	d.expect(issue, "done", 0)
	d.held(issue, "")
}

func TestDeliveryClassLiveStartsOneRunAfterEveryRepoIsDeployed(t *testing.T) {
	d := newDeliveryClassTest(t)
	web, ci := d.repo("web", "live"), d.repo("ci", "pipeline")
	issue := d.merge(web, ci)
	d.expect(issue, "in_review", 0)
	d.held(issue, "live")
	if _, _, assignee := issueStatusAndAssignee(t, issue); assignee != d.agent {
		t.Fatalf("assignee = %s, want the step's handler %s", assignee, d.agent)
	}

	d.deploy(web, "new")
	d.expect(issue, "in_review", 0)
	d.deploy(ci, "new")
	d.expect(issue, "in_review", 1)
	d.held(issue, "")
	task := issueTasksForTest(t, issue)[0]
	if task.AgentID != parseUUID(d.agent) || task.WorkflowStep.String != "in_review" {
		t.Fatalf("run = %+v, want the handler on in_review", task)
	}
	d.sweep()
	d.deploy(web, "new")
	d.expect(issue, "in_review", 1)
}

// A merged step without a handler has no run to hold.
func TestDeliveryClassLiveWithoutAHandlerIsNotHeld(t *testing.T) {
	d := newDeliveryClassTest(t)
	issue := dbfx.Issue(t, "delivery class without handler", testutil.Cols{"status": "in_progress"})
	mergedPRForDeployTest(t, issue, 1, d.repo("web", "live"), 1)
	testHandler.maybeAutoCompleteIssue(context.Background(), parseUUID(testWorkspaceID), parseUUID(issue), nil)
	d.expect(issue, "in_review", 0)
	d.held(issue, "")
}

func TestDeliveryClassHeldMergeKeepsALaterStatusChange(t *testing.T) {
	d := newDeliveryClassTest(t)
	ci := d.repo("ci", "pipeline")
	issue := d.merge(ci)
	updateIssueForTest(t, issue, map[string]any{"status": "in_progress"}).Want(http.StatusOK)
	d.deploy(ci, "new")
	d.expect(issue, "in_progress", 0)
	d.held(issue, "")
}

// The pipeline answer is read again at release, so a pull request merged while
// waiting can still ask for a live check.
func TestDeliveryClassPullRequestMergedWhileWaitingIsClassified(t *testing.T) {
	d := newDeliveryClassTest(t)
	ci, web := d.repo("ci", "pipeline"), d.repo("web", "live")
	issue := d.merge(ci)
	mergedPRForDeployTest(t, issue, 1, web, 9)
	d.deploy(web, "new")
	d.deploy(ci, "new")
	d.expect(issue, "in_review", 1)
	d.held(issue, "")
}

// The run a held merge owes belongs to the step's handler. Anyone else holding
// the issue at release was put there by a person, or there is no handler.
func TestDeliveryClassReleaseRunsOnlyTheStepHandler(t *testing.T) {
	d := newDeliveryClassTest(t)
	ci, web := d.repo("ci", "pipeline"), d.repo("web", "live")

	// No project, so no handler: the pipeline hold turns out to need a live check.
	unhandled := dbfx.Issue(t, "delivery class without handler", testutil.Cols{
		"status": "in_progress", "assignee_type": "agent", "assignee_id": d.agent,
	})
	dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", unhandled)
	mergedPRForDeployTest(t, unhandled, 1, ci, 1)
	testHandler.maybeAutoCompleteIssue(context.Background(), parseUUID(testWorkspaceID), parseUUID(unhandled), nil)
	mergedPRForDeployTest(t, unhandled, 1, web, 2)

	// A person took the held issue over from the handler.
	taken := d.merge(web)
	dbfx.Exec(t, "UPDATE issue SET assignee_type='member', assignee_id=$2 WHERE id=$1", taken, testUserID)

	d.deploy(ci, "new")
	d.deploy(web, "new")
	for _, issue := range []string{unhandled, taken} {
		d.expect(issue, "in_review", 0)
		d.held(issue, "")
	}
}

// Writing the platform's key by hand would release or lose a held merge.
func TestDeliveryWaitKeyIsPlatformOwned(t *testing.T) {
	d := newDeliveryClassTest(t)
	issue := d.merge(d.repo("ci", "pipeline"))
	path := "/api/issues/" + issue + "/metadata/" + deliveryWaitKey
	for _, tc := range []struct {
		method  string
		handler http.HandlerFunc
	}{{"PUT", testHandler.SetIssueMetadataKey}, {"DELETE", testHandler.DeleteIssueMetadataKey}} {
		req := withURLParams(newRequest(tc.method, path, map[string]any{"value": "live"}), "id", issue, "key", deliveryWaitKey)
		testutil.Call(t, tc.handler, req).Want(http.StatusBadRequest)
		d.held(issue, "pipeline")
	}
}

// A merged pull request outside GitHub cannot be classified.
func TestDeliveryClassNeedsEveryPullRequestClassified(t *testing.T) {
	useDeployAncestryForTest(t, &fakeDeployAncestry{})
	rows := []db.ListIssueLinkedPullRequestStatesRow{{Provider: "forgejo", State: "merged"}}
	if class := testHandler.deliveryClass(context.Background(), parseUUID(testWorkspaceID), rows); class != "" {
		t.Fatalf("class = %q, want unclassified", class)
	}
}

func TestDeliveryClassIgnoredWithTheGateOff(t *testing.T) {
	d := newDeliveryClassTest(t)
	setDeliveryGateForTest(t, false)
	d.expect(d.merge(d.repo("docs", "none")), "in_review", 0)
	if d.ancestry.classified != 0 {
		t.Fatalf("classified %d pull requests with the gate off", d.ancestry.classified)
	}
}

// With Done as the merge status there is nothing to decide.
func TestDeliveryClassNotReadWhenMergeAlreadyMeansDone(t *testing.T) {
	d := newDeliveryClassTest(t)
	setWorkspacePRMergeStatusForTest(t, "done")
	d.expect(d.merge(d.repo("docs", "none")), "done", 0)
	if d.ancestry.classified != 0 {
		t.Fatalf("classified %d pull requests for a merge to done", d.ancestry.classified)
	}
}

// Classification calls GitHub, so the links and the issue's switch can change
// while it runs. Only what was classified may finish the issue.
func TestDeliveryClassRechecksTheDecisionAfterClassifying(t *testing.T) {
	for _, tc := range []struct {
		name   string
		during func(d deliveryClassTest, issue string)
		status string
		runs   int
	}{
		{"another merged pull request replaces the classified one", func(d deliveryClassTest, issue string) {
			dbfx.Exec(d.t, "DELETE FROM issue_pull_request WHERE issue_id=$1", issue)
			mergedPRForDeployTest(d.t, issue, 1, d.repo("app", "live"), 2)
		}, "in_review", 1},
		{"a merged pull request is added", func(d deliveryClassTest, issue string) {
			mergedPRForDeployTest(d.t, issue, 1, d.repo("app", "live"), 2)
		}, "in_review", 1},
		{"the issue keeps its status", func(d deliveryClassTest, issue string) {
			if err := testHandler.Queries.SetIssuePRAutoCompleteDisabled(d.t.Context(), db.SetIssuePRAutoCompleteDisabledParams{
				IssueID: parseUUID(issue), WorkspaceID: parseUUID(testWorkspaceID), AutoCompleteDisabled: true,
			}); err != nil {
				d.t.Fatal(err)
			}
		}, "in_progress", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDeliveryClassTest(t)
			issue := d.issue()
			dbfx.Cleanup(t, "DELETE FROM issue_pr_automation WHERE issue_id=$1", issue)
			mergedPRForDeployTest(t, issue, 1, d.repo("docs", "none"), 1)
			d.ancestry.onClassify = func() { tc.during(d, issue) }
			testHandler.maybeAutoCompleteIssue(t.Context(), parseUUID(testWorkspaceID), parseUUID(issue), nil)
			if d.ancestry.classified != 1 {
				t.Fatalf("classified %d pull requests, want 1", d.ancestry.classified)
			}
			d.expect(issue, tc.status, tc.runs)
		})
	}
}

// GitHub drops a webhook after ten seconds, which cancels the request. The
// merge is stored by then and never decided again, so every linked issue must
// still move: here GitHub hangs up while the first issue is classified.
func TestDeliveryClassWebhookDroppedWhileClassifyingMovesEveryIssue(t *testing.T) {
	d := newDeliveryClassTest(t)
	repo, inst := d.repo("docs", "none"), int64(8758314)
	if _, err := testHandler.Queries.CreateGitHubInstallation(t.Context(), db.CreateGitHubInstallationParams{
		WorkspaceID: parseUUID(testWorkspaceID), InstallationID: inst, AccountLogin: "acme", AccountType: "User",
	}); err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, "DELETE FROM github_installation WHERE installation_id=$1", inst)
	first := d.issue()
	pr := mergedPRForDeployTest(t, first, inst, repo, 1)
	dbfx.Exec(t, "UPDATE github_pull_request SET state='open', merged_at=NULL, pr_updated_at=now()-interval '1 hour' WHERE id=$1", pr)
	issues := []string{first, d.issue()}
	if _, err := testHandler.Queries.LinkIssueToPullRequestManually(t.Context(), db.LinkIssueToPullRequestManuallyParams{IssueID: parseUUID(issues[1]), PullRequestID: pr}); err != nil {
		t.Fatal(err)
	}

	ctx, hangUp := context.WithCancel(t.Context())
	d.ancestry.onClassify = hangUp
	now := time.Now().UTC().Format(time.RFC3339)
	raw, err := json.Marshal(map[string]any{
		"action":       "closed",
		"installation": map[string]any{"id": inst},
		"repository":   map[string]any{"name": repo, "owner": map[string]any{"login": "acme"}},
		"pull_request": map[string]any{
			"number": 1, "html_url": "https://github.com/acme/" + repo + "/pull/1", "title": "merged work", "state": "closed",
			"merged": true, "merged_at": now, "closed_at": now, "created_at": now, "updated_at": now,
			"head": map[string]any{"ref": "docs"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	testHandler.handlePullRequestEvent(ctx, raw)
	if ctx.Err() == nil {
		t.Fatal("no pull request was classified")
	}
	for _, issue := range issues {
		d.expect(issue, "in_review", 1)
	}
}

// A release classifies through GitHub before it acts, so anything it decides on
// can change meanwhile. It acts only on what still holds, else the hold stays.
func TestDeliveryClassReleaseRechecksAfterClassifying(t *testing.T) {
	for _, tc := range []struct {
		name   string
		during func(d deliveryClassTest, issue, ci string)
		status string
		held   string
	}{
		{"nothing changes", func(deliveryClassTest, string, string) {}, "done", ""},
		{"an undeployed live pull request is merged", func(d deliveryClassTest, issue, _ string) {
			mergedPRForDeployTest(d.t, issue, 1, d.repo("web", "live"), 2)
		}, "in_review", "pipeline"},
		{"an earlier commit is deployed again", func(d deliveryClassTest, _, ci string) {
			if err := testHandler.saveDeployment(d.t.Context(), parseUUID(testWorkspaceID), "acme", ci, "live", "old", time.Now(), time.Now().UnixNano()); err != nil {
				d.t.Fatal(err)
			}
		}, "in_review", "pipeline"},
		{"the gate is turned off", func(d deliveryClassTest, _, _ string) {
			setDeliveryGateForTest(d.t, false)
		}, "in_review", ""},
		{"the issue's switch is turned off", func(d deliveryClassTest, issue, _ string) {
			dbfx.Cleanup(d.t, "DELETE FROM issue_pr_automation WHERE issue_id=$1", issue)
			if err := testHandler.Queries.SetIssuePRAutoCompleteDisabled(d.t.Context(), db.SetIssuePRAutoCompleteDisabledParams{
				IssueID: parseUUID(issue), WorkspaceID: parseUUID(testWorkspaceID), AutoCompleteDisabled: true,
			}); err != nil {
				d.t.Fatal(err)
			}
		}, "in_review", ""},
		{"the issue is moved", func(d deliveryClassTest, issue, _ string) {
			dbfx.Exec(d.t, "UPDATE issue SET status='in_progress' WHERE id=$1", issue)
		}, "in_progress", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDeliveryClassTest(t)
			ci := d.repo("ci", "pipeline")
			issue := d.merge(ci)
			d.ancestry.onClassify = func() {
				d.ancestry.onClassify = nil
				tc.during(d, issue, ci)
			}
			d.deploy(ci, "new")
			d.expect(issue, tc.status, 0)
			d.held(issue, tc.held)
		})
	}
}

// A link being written when the release starts is part of what it decides on:
// the release waits for it instead of finishing the issue around it.
func TestDeliveryClassReleaseWaitsForALinkInFlight(t *testing.T) {
	d := newDeliveryClassTest(t)
	ci := d.repo("ci", "pipeline")
	issue := d.merge(ci)
	other := d.issue()
	late := mergedPRForDeployTest(t, other, 1, d.repo("web", "live"), 2)
	if err := testHandler.saveDeployment(t.Context(), parseUUID(testWorkspaceID), "acme", ci, "live", "new", time.Now(), time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}

	tx, err := testPool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var backend int32
	if err := tx.QueryRow(t.Context(), "SELECT pg_backend_pid()").Scan(&backend); err != nil {
		t.Fatal(err)
	}
	if _, err := testHandler.Queries.WithTx(tx).LinkIssueToPullRequest(t.Context(), db.LinkIssueToPullRequestParams{IssueID: parseUUID(issue), PullRequestID: late}); err != nil {
		t.Fatal(err)
	}

	swept := make(chan error, 1)
	go func() { swept <- testHandler.checkDeployments(context.Background()) }()
	waiting := func() (blocked bool) {
		dbfx.QueryRow(t, "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))", backend).Scan(&blocked)
		return blocked
	}
	for !waiting() {
		select {
		case err := <-swept:
			t.Fatalf("release did not wait for the link: err = %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-swept; err != nil {
		t.Fatal(err)
	}
	d.expect(issue, "in_review", 0)
	d.held(issue, "pipeline")
}

// The claim and the move are one write: when it fails the merge stays held.
func TestDeliveryClassReleaseKeepsTheHoldWhenTheMoveFails(t *testing.T) {
	d := newDeliveryClassTest(t)
	ci := d.repo("ci", "pipeline")
	issue := d.merge(ci)
	ddl := func(sql string) {
		if err := testutil.ExecDDL(context.Background(), testPool, sql); err != nil {
			t.Fatal(err)
		}
	}
	drop := func() {
		ddl("DROP TRIGGER IF EXISTS delivery_release_fail ON issue; DROP FUNCTION IF EXISTS delivery_release_fail()")
	}
	t.Cleanup(drop)
	// Scoped to this issue: other packages write the same table.
	ddl(fmt.Sprintf(`CREATE FUNCTION delivery_release_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected'; END $$;
		CREATE TRIGGER delivery_release_fail BEFORE UPDATE ON issue FOR EACH ROW
		WHEN (NEW.id = '%s' AND NEW.status = 'done') EXECUTE FUNCTION delivery_release_fail()`, uuidToString(parseUUID(issue))))

	d.deploy(ci, "new")
	d.expect(issue, "in_review", 0)
	d.held(issue, "pipeline")

	drop()
	if err := testHandler.checkDeployments(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.expect(issue, "done", 0)
	d.held(issue, "")
}
