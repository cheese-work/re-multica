package handler

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Delivery classes (RC-308). With the delivery gate on, a merge whose changes
// every merged repository's .multica/delivery.toml calls "none" is done at
// merge; any other merge enters the merge status as before.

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
	ancestry := &fakeDeployAncestry{classes: map[string]string{}}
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

// Anything that needs more, or cannot be classified, keeps the merge handoff.
func TestDeliveryClassOtherMergesHandOffAtMerge(t *testing.T) {
	for _, class := range []string{"pipeline", "live", ""} {
		t.Run("with "+class, func(t *testing.T) {
			d := newDeliveryClassTest(t)
			d.expect(d.merge(d.repo("docs", "none"), d.repo("other", class)), "in_review", 1)
		})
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
