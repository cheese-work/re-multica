package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// Stranded merges (RC-308): issues left in the merge status with every linked
// pull request merged, no deployment hold and no run.

type reconciled struct {
	Class   string `json:"class"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail"`
}

// reconcile runs the endpoint over every page and returns the items by issue.
func reconcile(t *testing.T, query string) map[string]reconciled {
	t.Helper()
	items := map[string]reconciled{}
	for after := ""; ; {
		var page struct {
			Issues []struct {
				ID string `json:"id"`
				reconciled
			} `json:"issues"`
			NextAfter string `json:"next_after"`
		}
		req := newRequest("POST", "/api/workspaces/"+testWorkspaceID+"/delivery/reconcile?"+query+"&after="+after, nil)
		testutil.Call(t, testHandler.ReconcileDelivery, withURLParam(req, "id", testWorkspaceID)).Want(http.StatusOK).JSON(&page)
		for _, item := range page.Issues {
			items[item.ID] = item.reconciled
		}
		if after = page.NextAfter; after == "" {
			return items
		}
	}
}

func wantOutcome(t *testing.T, items map[string]reconciled, issue, outcome string) {
	t.Helper()
	if got := items[issue].Outcome; got != outcome {
		t.Fatalf("outcome = %q (%+v), want %q", got, items[issue], outcome)
	}
}

// strand merges with the gate off, which only writes the merge status.
func (d deliveryClassTest) strand(repo string) string {
	d.t.Helper()
	setDeliveryGateForTest(d.t, false)
	issue := d.merge(repo)
	setDeliveryGateForTest(d.t, true)
	d.expect(issue, "in_review", 0)
	return issue
}

func TestReconcileDeliveryDryRunsByDefaultAndDrainsWithoutARunBeforeDeploy(t *testing.T) {
	d := newDeliveryClassTest(t)
	ci, web := d.repo("ci", "pipeline"), d.repo("web", "live")
	none := d.strand(d.repo("docs", "none"))
	pipeline, live := d.strand(ci), d.strand(web)
	unclassified := d.strand(d.repo("plain", ""))
	untouched := func() {
		t.Helper()
		for _, issue := range []string{none, pipeline, live, unclassified} {
			d.expect(issue, "in_review", 0)
			d.held(issue, "")
		}
	}

	setDeliveryGateForTest(t, false)
	items := reconcile(t, "")
	wantOutcome(t, items, none, "complete")
	req := newRequest("POST", "/api/workspaces/"+testWorkspaceID+"/delivery/reconcile?dry_run=false", nil)
	testutil.Call(t, testHandler.ReconcileDelivery, withURLParam(req, "id", testWorkspaceID)).Want(http.StatusConflict)
	untouched()
	setDeliveryGateForTest(t, true)

	for _, query := range []string{"", "dry_run=true", "dry_run=0"} {
		items = reconcile(t, query)
		wantOutcome(t, items, none, "complete")
		wantOutcome(t, items, pipeline, "hold")
		wantOutcome(t, items, live, "hold")
		wantOutcome(t, items, unclassified, "unclassified")
		untouched()
	}

	reconcile(t, "dry_run=false")
	d.expect(none, "done", 0)
	d.expect(pipeline, "in_review", 0)
	d.held(pipeline, "pipeline")
	d.expect(live, "in_review", 0)
	d.held(live, "live")
	if _, _, assignee := issueStatusAndAssignee(t, live); assignee != d.agent {
		t.Fatalf("assignee = %s, want the step's handler %s", assignee, d.agent)
	}
	d.expect(unclassified, "in_review", 0)

	items = reconcile(t, "dry_run=false")
	wantOutcome(t, items, pipeline, "waiting_for_deploy")
	wantOutcome(t, items, live, "waiting_for_deploy")

	d.deploy(ci, "new")
	d.expect(pipeline, "done", 0)
	d.deploy(web, "new")
	d.expect(live, "in_review", 1)
	wantOutcome(t, reconcile(t, "dry_run=false"), live, "has_run")
	d.sweep()
	d.expect(live, "in_review", 1)
}

// A failed verification run, and a merge after the run that verified the
// issue, both owe another run.
func TestReconcileDeliveryOwesARunAfterAFailureOrALaterMerge(t *testing.T) {
	d := newDeliveryClassTest(t)
	web, more := d.repo("web", "live"), d.repo("more", "live")
	issue := d.strand(web)
	reconcile(t, "dry_run=false")
	d.deploy(web, "new")
	d.expect(issue, "in_review", 1)

	dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'failed' WHERE issue_id = $1`, issue)
	wantOutcome(t, reconcile(t, "dry_run=false"), issue, "hold")
	d.sweep()
	d.expect(issue, "in_review", 2)
	wantOutcome(t, reconcile(t, "dry_run=false"), issue, "has_run")

	dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed' WHERE issue_id = $1 AND status <> 'failed'`, issue)
	wantOutcome(t, reconcile(t, "dry_run=false"), issue, "has_run")
	mergedPRForDeployTest(t, issue, 1, more, 7)
	wantOutcome(t, reconcile(t, "dry_run=true"), issue, "hold")
}

func TestReconcileDeliveryReportsARefusedMove(t *testing.T) {
	d := newDeliveryClassTest(t)
	issue := d.strand(d.repo("docs", "none"))
	dbfx.Exec(t, `UPDATE workspace SET settings = settings || '{"transition_evidence_gate":{"enabled":true}}'::jsonb WHERE id = $1`, testWorkspaceID)

	items := reconcile(t, "dry_run=false")
	wantOutcome(t, items, issue, "refused")
	if !strings.Contains(items[issue].Detail, "transition_evidence_gate") {
		t.Fatalf("detail = %q, want the gate's refusal", items[issue].Detail)
	}
	d.expect(issue, "in_review", 0)
}

func TestReconcileDeliveryRequiresAHumanOwnerOrAdmin(t *testing.T) {
	member := dbfx.User(t, "Reconcile member", "reconcile-member-"+workflowTestSuffix()+"@multica.ai")
	dbfx.Member(t, testWorkspaceID, member, "member")
	for name, c := range map[string]struct{ user, source string }{
		"member": {member, ""}, "agent run of the owner": {testUserID, "task_token"},
	} {
		req := newRequestAs(c.user, "POST", "/api/workspaces/"+testWorkspaceID+"/delivery/reconcile", nil)
		req.Header.Set("X-Actor-Source", c.source)
		if code := testutil.Call(t, testHandler.ReconcileDelivery, withURLParam(req, "id", testWorkspaceID)).Code; code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403", name, code)
		}
	}
}

// The release claims the hold before the run is queued, so a run that cannot
// be queued puts the hold back for the next sweep.
func TestDeliveryReleaseKeepsTheHoldWhenTheRunIsNotQueued(t *testing.T) {
	d := newDeliveryClassTest(t)
	web := d.repo("web", "live")
	issue := d.merge(web)
	name := "fail_delivery_run_" + d.suffix
	drop := func() {
		testutil.ExecDDL(context.Background(), testPool, `DROP TRIGGER IF EXISTS `+name+` ON agent_task_queue; DROP FUNCTION IF EXISTS `+name+`()`)
	}
	t.Cleanup(drop)
	if err := testutil.ExecDDL(t.Context(), testPool, `CREATE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected'; END $$;
		CREATE TRIGGER `+name+` BEFORE INSERT ON agent_task_queue FOR EACH ROW WHEN (NEW.issue_id = '`+issue+`') EXECUTE FUNCTION `+name+`()`); err != nil {
		t.Fatal(err)
	}

	d.deploy(web, "new")
	d.expect(issue, "in_review", 0)
	d.held(issue, "live")
	drop()
	d.sweep()
	d.expect(issue, "in_review", 1)
	d.held(issue, "")
}
