package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// A sweep releases every deployed hold, not the first page of an unordered list.
func TestDeliveryReleaseReachesEveryDeployedHold(t *testing.T) {
	d := newDeliveryClassTest(t)
	ci := d.repo("ci", "pipeline")
	first := d.issue()
	pr := mergedPRForDeployTest(t, first, 1, ci, 1)
	issues := []string{first}
	for len(issues) <= deliveryWaitPage {
		issue := d.issue()
		if _, err := testHandler.Queries.LinkIssueToPullRequest(t.Context(), db.LinkIssueToPullRequestParams{IssueID: parseUUID(issue), PullRequestID: pr}); err != nil {
			t.Fatal(err)
		}
		issues = append(issues, issue)
	}
	for _, issue := range issues {
		testHandler.maybeAutoCompleteIssue(context.Background(), parseUUID(testWorkspaceID), parseUUID(issue), nil)
		d.held(issue, "pipeline")
	}
	d.deploy(ci, "new")
	for _, issue := range issues {
		d.expect(issue, "done", 0)
	}
}

// A refusal that needs someone to change something drops the hold, so the sweep
// stops asking; the reconcile endpoint picks the merge up once it is fixed.
func TestDeliveryReleaseDropsTheHoldOnAFinalRefusal(t *testing.T) {
	d := newDeliveryClassTest(t)
	web := d.repo("web", "live")
	issue := d.merge(web)
	dbfx.Exec(t, `UPDATE workspace SET attribution_fail_closed = true WHERE id = $1`, testWorkspaceID)
	dbfx.Cleanup(t, `UPDATE workspace SET attribution_fail_closed = false WHERE id = $1`, testWorkspaceID)
	// An agent-created issue names no accountable person for a system run.
	dbfx.Exec(t, `UPDATE issue SET creator_type = 'agent', creator_id = $2 WHERE id = $1`, issue, d.agent)

	d.deploy(web, "new")
	d.expect(issue, "in_review", 0)
	d.held(issue, "")

	dbfx.Exec(t, `UPDATE workspace SET attribution_fail_closed = false WHERE id = $1`, testWorkspaceID)
	wantOutcome(t, reconcile(t, "dry_run=false"), issue, "hold")
	d.sweep()
	d.expect(issue, "in_review", 1)
}

// With the evidence gate on, a merge that only lacks its deployment is held for
// it like any other, and finishes once deployed.
func TestReconcileDeliveryHoldsAnUndeployedPipelineMergeUnderTheEvidenceGate(t *testing.T) {
	d := newDeliveryClassTest(t)
	ci := d.repo("ci", "pipeline")
	issue := d.strand(ci)
	dbfx.Exec(t, `UPDATE github_pull_request SET delivery_class = 'pipeline' WHERE repo_name = $1`, ci)
	dbfx.Exec(t, `UPDATE workspace SET settings = settings || '{"transition_evidence_gate":{"enabled":true}}'::jsonb WHERE id = $1`, testWorkspaceID)
	dbfx.Cleanup(t, `UPDATE workspace SET settings = settings - 'transition_evidence_gate' WHERE id = $1`, testWorkspaceID)

	wantOutcome(t, reconcile(t, "dry_run=false"), issue, "hold")
	d.held(issue, "pipeline")
	d.deploy(ci, "new")
	d.expect(issue, "done", 0)
}

// A live pull request linked while the others are being classified still has to
// be deployed before the issue can finish.
func TestReconcileDeliveryDoesNotCloseAroundALateLink(t *testing.T) {
	d := newDeliveryClassTest(t)
	issue := d.strand(d.repo("docs", "none"))
	web := d.repo("web", "live")
	d.ancestry.onClassify = func() {
		d.ancestry.onClassify = nil
		mergedPRForDeployTest(t, issue, 1, web, 2)
	}

	wantOutcome(t, reconcile(t, "dry_run=false"), issue, "changed")
	d.expect(issue, "in_review", 0)
}

// A read that fails is not a refusal: reporting it as one would drop a held
// merge for good.
func TestSquadLeaderReadFailureIsNotAFinalRefusal(t *testing.T) {
	agent := seededReadyAgentID(t)
	var squad string
	dbfx.QueryRow(t, `INSERT INTO squad (workspace_id, name, description, leader_id, creator_id)
		VALUES ($1, $2, '', $3, $4) RETURNING id`, testWorkspaceID, "read failure "+workflowTestSuffix(), agent, testUserID).Scan(&squad)
	dbfx.Cleanup(t, `DELETE FROM squad WHERE id = $1`, squad)
	issue := db.Issue{ID: parseUUID(dbfx.Issue(t, "squad read failure", nil)), WorkspaceID: parseUUID(testWorkspaceID), AssigneeID: parseUUID(squad)}

	for _, query := range []string{"-- name: GetSquadInWorkspace ", "-- name: GetAgent "} {
		h := *testHandler
		h.Queries = db.New(failQueryDBTX{DBTX: testPool, failOn: query, err: errors.New("injected")})
		_, reason := h.enqueueSquadLeaderTask(t.Context(), issue, "system", "", service.RunActor{}, "", false)
		if reason != ReasonInternalError || finalDeliveryRefusal(reason) {
			t.Fatalf("%s: reason = %q, want %q", query, reason, ReasonInternalError)
		}
	}
}
