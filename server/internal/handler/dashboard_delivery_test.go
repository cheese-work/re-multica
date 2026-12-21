package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// TestDashboardDeliveryDailyCountsAgentMergedPRs pins what the dashboard's
// cost-per-merged-PR and runs-per-merged-PR tiles divide by: merged pull
// requests in the window whose linked issue had at least one agent run, under
// the same project filter as the run and cost rollups beside them.
//
// Each excluded row stands for one way the denominator could inflate and make
// delivery look cheaper than it is: a PR linked to two issues counted twice,
// an open PR, a PR on an issue no agent ever worked, a merge outside the
// window, and a merge whose only run is not one the Runs tile counts (never
// started, or finished before the window).
func TestDashboardDeliveryDailyCountsAgentMergedPRs(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}

	var runtimeID, agentID string
	dbfx.QueryRow(t, `SELECT id FROM agent_runtime WHERE workspace_id = $1 LIMIT 1`, testWorkspaceID).Scan(&runtimeID)
	dbfx.QueryRow(t, `SELECT id FROM agent WHERE workspace_id = $1 LIMIT 1`, testWorkspaceID).Scan(&agentID)

	// A fresh project scopes the request, so rows other tests leave in the
	// shared fixture workspace cannot move the count.
	projectID := dbfx.Project(t, "delivery-daily project")
	agentIssue := dbfx.Issue(t, "delivery agent issue", testutil.Cols{"project_id": projectID})
	humanIssue := dbfx.Issue(t, "delivery human-only issue", testutil.Cols{"project_id": projectID})
	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":     agentIssue,
		"runtime_id":   runtimeID,
		"status":       "completed",
		"started_at":   testutil.Raw("now() - interval '20 minutes'"),
		"completed_at": testutil.Raw("now() - interval '10 minutes'"),
	})

	pr := func(number int, state, mergedAt string) string {
		cols := testutil.Cols{
			"workspace_id":    testWorkspaceID,
			"installation_id": 1,
			"repo_owner":      "cheese-work",
			"repo_name":       "delivery-daily",
			"pr_number":       number,
			"title":           "delivery PR",
			"state":           state,
			"html_url":        "https://example.test/pr",
			"pr_created_at":   testutil.Raw("now() - interval '90 days'"),
			"pr_updated_at":   testutil.Raw("now()"),
		}
		if mergedAt != "" {
			cols["merged_at"] = testutil.Raw(mergedAt)
		}
		return dbfx.Insert(t, "github_pull_request", cols)
	}
	link := func(issueID, prID string) {
		dbfx.InsertNoID(t, "issue_pull_request", testutil.Cols{
			"issue_id":        issueID,
			"pull_request_id": prID,
		}, "issue_id = $1 AND pull_request_id = $2", issueID, prID)
	}

	counted := pr(1, "merged", "now() - interval '5 minutes'")
	link(agentIssue, counted)
	// The same PR linked to a second issue must not count twice.
	link(humanIssue, counted)
	secondAgentIssue := dbfx.Issue(t, "delivery second agent issue", testutil.Cols{"project_id": projectID})
	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":     secondAgentIssue,
		"runtime_id":   runtimeID,
		"status":       "completed",
		"started_at":   testutil.Raw("now() - interval '20 minutes'"),
		"completed_at": testutil.Raw("now() - interval '10 minutes'"),
	})
	link(secondAgentIssue, counted)

	// Runs the Runs tile does not count must not qualify a merge either.
	cancelledIssue := dbfx.Issue(t, "delivery never-started issue", testutil.Cols{"project_id": projectID})
	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":     cancelledIssue,
		"runtime_id":   runtimeID,
		"status":       "cancelled",
		"started_at":   nil,
		"completed_at": testutil.Raw("now() - interval '10 minutes'"),
	})
	link(cancelledIssue, pr(6, "merged", "now() - interval '5 minutes'"))
	staleRunIssue := dbfx.Issue(t, "delivery stale-run issue", testutil.Cols{"project_id": projectID})
	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":     staleRunIssue,
		"runtime_id":   runtimeID,
		"status":       "completed",
		"started_at":   testutil.Raw("now() - interval '60 days' - interval '10 minutes'"),
		"completed_at": testutil.Raw("now() - interval '60 days'"),
	})
	link(staleRunIssue, pr(7, "merged", "now() - interval '5 minutes'"))

	link(agentIssue, pr(3, "open", ""))
	link(humanIssue, pr(4, "merged", "now() - interval '5 minutes'"))
	link(agentIssue, pr(5, "merged", "now() - interval '60 days'"))

	read := func(query string) int {
		t.Helper()
		w := httptest.NewRecorder()
		testHandler.GetDashboardDeliveryDaily(w, newRequest("GET", "/api/dashboard/delivery/daily?"+query, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d: %s", query, w.Code, w.Body.String())
		}
		var rows []struct {
			Date          string `json:"date"`
			MergedPRCount int    `json:"merged_pr_count"`
		}
		if err := json.NewDecoder(w.Body).Decode(&rows); err != nil {
			t.Fatalf("%s: decode: %v", query, err)
		}
		total := 0
		for _, r := range rows {
			if r.Date == "" {
				t.Errorf("%s: row without a date: %+v", query, r)
			}
			total += r.MergedPRCount
		}
		return total
	}

	if got := read("days=30&tz=UTC&project_id=" + projectID); got != 1 {
		t.Errorf("merged PR count = %d, want 1 (only the agent-worked, closing, in-window merge)", got)
	}
	// The other project filter must not see this project's merge.
	otherProject := dbfx.Project(t, "delivery-daily other project")
	if got := read("days=30&tz=UTC&project_id=" + otherProject); got != 0 {
		t.Errorf("other project merged PR count = %d, want 0", got)
	}
}
