package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Transition evidence gate, deployment rule (RC-342). Acceptance of a merged
// pull request needs the delivery class the server stored at the merge and, for
// pipeline and live changes, that the current live deployment contains it.

type evidenceTest struct {
	t        *testing.T
	ancestry *fakeDeployAncestry
}

// newEvidenceTest turns the gate on with merges leaving the issue where it is,
// so a test chooses when to accept.
func newEvidenceTest(t *testing.T) evidenceTest {
	t.Helper()
	seedTestCatalog(t)
	createTestCustomStatus(t, "pilot_accept", "started")
	setWorkspacePRMergeStatusForTest(t, "none")
	gateOn(t)
	ancestry := &fakeDeployAncestry{contains: map[string]bool{}, classes: map[string]string{}}
	useDeployAncestryForTest(t, ancestry)
	return evidenceTest{t: t, ancestry: ancestry}
}

func (e evidenceTest) issue() string {
	e.t.Helper()
	return dbfx.Issue(e.t, "evidence "+workflowTestSuffix(), testutil.Cols{"status": "in_review"})
}

// mergedPR links a merged pull request with green head checks to issue. class
// "" is a repository without readable delivery rules. merge then runs the
// server's merge handling.
func (e evidenceTest) mergedPR(issue, class string) (repo string, merge func()) {
	e.t.Helper()
	repo = "evidence-" + workflowTestSuffix()
	if class != "" {
		e.ancestry.classes[repo] = class
	}
	pr := mergedPRForDeployTest(e.t, issue, 4860001, repo, 1)
	dbfx.Exec(e.t, `UPDATE github_pull_request SET head_sha = $2, snapshot_head_sha = $2, checks_rollup_state = 'SUCCESS' WHERE id = $1`, pr, gateTestHead)
	return repo, func() { testHandler.completeIssuesForSnapshotMerge(context.Background(), pr) }
}

func (e evidenceTest) record(repo, sha string) {
	e.t.Helper()
	if err := testHandler.saveDeployment(context.Background(), parseUUID(testWorkspaceID), "acme", repo, "live", sha, time.Now(), time.Now().UnixNano()); err != nil {
		e.t.Fatal(err)
	}
}

func (e evidenceTest) sweep() {
	e.t.Helper()
	if err := testHandler.checkDeployments(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func (e evidenceTest) refused(issue, code string) {
	e.t.Helper()
	before := issueRevisionForTest(e.t, issue)
	for _, target := range []string{"pilot_accept", "done"} {
		wantGateRefusal(e.t, updateIssueForTest(e.t, issue, map[string]any{"status": target}), code)
	}
	if status, assignee, _ := issueStatusAndAssignee(e.t, issue); status != "in_review" || assignee != "" ||
		issueRevisionForTest(e.t, issue) != before || len(issueTasksForTest(e.t, issue)) != 0 {
		e.t.Fatalf("refused write changed the issue: status=%s assignee=%s", status, assignee)
	}
}

func (e evidenceTest) accepted(issue string) {
	e.t.Helper()
	updateIssueForTest(e.t, issue, map[string]any{"status": "pilot_accept"}).Want(http.StatusOK)
	updateIssueForTest(e.t, issue, map[string]any{"status": "done"}).Want(http.StatusOK)
}

func TestTransitionEvidenceAcceptanceNeedsTheLiveDeployment(t *testing.T) {
	for _, class := range []string{"pipeline", "live"} {
		t.Run(class, func(t *testing.T) {
			e := newEvidenceTest(t)
			issue := e.issue()
			repo, merge := e.mergedPR(issue, class)
			merge()
			e.refused(issue, "merge_not_deployed") // nothing deployed yet

			e.record(repo, "sha-without")
			e.refused(issue, "deployment_check_pending")
			e.sweep()
			e.refused(issue, "merge_not_deployed")

			e.ancestry.contains[repo+"@sha-with"] = true
			e.record(repo, "sha-with")
			e.sweep()
			// A redeploy or rollback voids the answer for the older deployment.
			e.record(repo, "sha-rollback")
			e.refused(issue, "deployment_check_pending")
			e.sweep()
			e.refused(issue, "merge_not_deployed")

			e.record(repo, "sha-with")
			e.sweep()
			e.accepted(issue)
		})
	}
}

func TestTransitionEvidenceByDeliveryClass(t *testing.T) {
	t.Run("a docs-only merge is accepted without a deployment", func(t *testing.T) {
		e := newEvidenceTest(t)
		issue := e.issue()
		_, merge := e.mergedPR(issue, "none")
		merge()
		e.accepted(issue)
	})
	t.Run("an unclassified merge is refused", func(t *testing.T) {
		e := newEvidenceTest(t)
		issue := e.issue()
		_, merge := e.mergedPR(issue, "")
		merge()
		e.refused(issue, "delivery_class_unknown")
	})
	t.Run("an open pull request is refused even with green checks", func(t *testing.T) {
		e := newEvidenceTest(t)
		issue := e.issue()
		linkCandidatePRForTest(t, issue, "open", gateTestHead, "SUCCESS")
		e.refused(issue, "pull_request_not_merged")
	})
	t.Run("every linked pull request must pass", func(t *testing.T) {
		e := newEvidenceTest(t)
		issue := e.issue()
		_, docs := e.mergedPR(issue, "none")
		_, code := e.mergedPR(issue, "live")
		docs()
		code()
		e.refused(issue, "merge_not_deployed")
	})
}

// The merge's own automation is a writer too. With the delivery gate on it also
// holds the merge and finishes it once deployed.
func TestTransitionEvidenceCoversMergeAutomation(t *testing.T) {
	t.Run("a docs-only merge reaches done at the merge", func(t *testing.T) {
		e := newEvidenceTest(t)
		setWorkspacePRMergeStatusForTest(t, "done")
		issue := e.issue()
		_, merge := e.mergedPR(issue, "none")
		merge()
		if status, _, _ := issueStatusAndAssignee(t, issue); status != "done" {
			t.Fatalf("status = %s, want done", status)
		}
	})
	t.Run("an undeployed merge does not reach done", func(t *testing.T) {
		e := newEvidenceTest(t)
		setWorkspacePRMergeStatusForTest(t, "done")
		issue := e.issue()
		_, merge := e.mergedPR(issue, "pipeline")
		merge()
		if status, _, _ := issueStatusAndAssignee(t, issue); status != "in_review" {
			t.Fatalf("merge automation moved an undeployed merge to %s", status)
		}
	})
	t.Run("a held merge is finished once deployed", func(t *testing.T) {
		e := newEvidenceTest(t)
		setWorkspacePRMergeStatusForTest(t, "in_review")
		setDeliveryGateForTest(t, true)
		// A merge holds only an issue that is not already at the merge status.
		issue := dbfx.Issue(t, "evidence held "+workflowTestSuffix(), testutil.Cols{"status": "in_progress"})
		repo, merge := e.mergedPR(issue, "pipeline")
		merge()
		e.ancestry.contains[repo+"@sha-with"] = true
		e.record(repo, "sha-with")
		e.sweep()
		if status, _, _ := issueStatusAndAssignee(t, issue); status != "done" {
			t.Fatalf("status = %s, want done", status)
		}
	})
}

// The webhook is the usual way a merge arrives: it stores the class too, even
// when GitHub hangs up while the files are being read.
func TestTransitionEvidenceWebhookMergeStoresTheClass(t *testing.T) {
	e := newEvidenceTest(t)
	const inst int64 = 4860002
	if _, err := testHandler.Queries.CreateGitHubInstallation(t.Context(), db.CreateGitHubInstallationParams{
		WorkspaceID: parseUUID(testWorkspaceID), InstallationID: inst, AccountLogin: "acme", AccountType: "User",
	}); err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, "DELETE FROM github_installation WHERE installation_id=$1", inst)
	repo := "evidence-hook-" + workflowTestSuffix()
	e.ancestry.classes[repo] = "none"
	dbfx.Cleanup(t, `DELETE FROM github_pull_request WHERE workspace_id=$1 AND repo_name=$2`, testWorkspaceID, repo)
	now := time.Now().UTC().Format(time.RFC3339)
	raw, err := json.Marshal(map[string]any{
		"action":       "closed",
		"installation": map[string]any{"id": inst},
		"repository":   map[string]any{"name": repo, "owner": map[string]any{"login": "acme"}},
		"pull_request": map[string]any{
			"number": 1, "html_url": "https://github.com/acme/" + repo + "/pull/1", "title": "docs", "state": "closed",
			"merged": true, "merged_at": now, "closed_at": now, "created_at": now, "updated_at": now,
			"head": map[string]any{"ref": "docs"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, hangUp := context.WithCancel(t.Context())
	e.ancestry.onClassify = hangUp
	testHandler.handlePullRequestEvent(ctx, raw)
	if ctx.Err() == nil {
		t.Fatal("the merge was not classified")
	}
	var prID string
	dbfx.QueryRow(t, `SELECT id FROM github_pull_request WHERE workspace_id=$1 AND repo_name=$2`, testWorkspaceID, repo).Scan(&prID)
	issue := e.issue()
	if _, err := testHandler.Queries.LinkIssueToPullRequest(t.Context(), db.LinkIssueToPullRequestParams{IssueID: parseUUID(issue), PullRequestID: parseUUID(prID)}); err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, `DELETE FROM issue_pull_request WHERE pull_request_id=$1`, prID)
	e.accepted(issue)
}

// Off, nothing is asked of GitHub and nothing is refused.
func TestTransitionEvidenceOffAsksNothing(t *testing.T) {
	e := newEvidenceTest(t)
	setTransitionGateForTest(t, map[string]any{"enabled": false})
	issue := e.issue()
	repo, merge := e.mergedPR(issue, "live")
	merge()
	e.record(repo, "sha-off")
	e.sweep()
	e.accepted(issue)
	if e.ancestry.classified != 0 || e.ancestry.calls != 0 {
		t.Fatalf("gate off asked GitHub: %d classifications, %d ancestry checks", e.ancestry.classified, e.ancestry.calls)
	}
}

func TestTransitionEvidenceClassificationAndChecksStayInRepository(t *testing.T) {
	e := newEvidenceTest(t)
	repo, _ := e.mergedPR(e.issue(), "pipeline")
	other, mergeOther := e.mergedPR(e.issue(), "pipeline")
	setTransitionGateForTest(t, map[string]any{"enabled": true, "repository": "acme/" + repo})
	mergeOther() // Webhook classification honors scope too.
	e.sweep()    // Backfill classifies only the scoped repository.
	if e.ancestry.classified != 1 {
		t.Fatalf("classifications = %d, want 1", e.ancestry.classified)
	}
	dbfx.Exec(t, `UPDATE github_pull_request SET delivery_class = 'pipeline'
		WHERE workspace_id = $1 AND repo_name = $2`, testWorkspaceID, other)
	e.record(repo, "included")
	e.record(other, "other")
	e.sweep()
	if e.ancestry.classified != 1 || e.ancestry.calls != 1 {
		t.Fatalf("classifications = %d, deployment lookups = %d, want 1 each", e.ancestry.classified, e.ancestry.calls)
	}
}

func TestTransitionEvidenceSharesOneDeploymentCheckWithWakeup(t *testing.T) {
	e := newEvidenceTest(t)
	issue := deployTestIssue(t, "evidence and deployed wakeup")
	waited, mergeWaited := e.mergedPR(issue, "pipeline")
	evidence, mergeEvidence := e.mergedPR(e.issue(), "pipeline")
	deployedWaitForTest(t, issue, seededReadyAgentID(t))
	mergeWaited()
	mergeEvidence()
	e.record(waited, "waited-sha")
	e.record(evidence, "evidence-sha")

	rows, err := testHandler.Queries.ListStaleDeploymentChecks(t.Context(), pgtype.Timestamptz{Time: time.Now(), Valid: true})
	if err != nil {
		t.Fatal(err)
	}
	var repos []string
	for _, row := range rows {
		if row.RepoName == waited || row.RepoName == evidence {
			repos = append(repos, row.RepoName)
		}
	}
	if len(repos) != 2 || repos[0] != waited || repos[1] != evidence {
		t.Fatalf("deployment checks = %v, want [%s %s]", repos, waited, evidence)
	}
}
