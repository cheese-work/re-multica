package handler

import (
	"context"
	"testing"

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

// merge creates an issue in in_progress with a merged pull request in each repo
// and runs the merge automation.
func (d deliveryClassTest) merge(repos ...string) string {
	d.t.Helper()
	issue := dbfx.Issue(d.t, "delivery class", testutil.Cols{"project_id": d.project, "status": "in_progress"})
	dbfx.Cleanup(d.t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issue)
	dbfx.Cleanup(d.t, "DELETE FROM agent_task_queue WHERE issue_id=$1", issue)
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
