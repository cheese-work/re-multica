package handler

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestMergeStallCandidate(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	const head = "5040000000000000000000000000000000000001"
	const base = "5040000000000000000000000000000000000002"
	runtime := dbfx.Runtime(t, "merge runtime")
	agent := dbfx.Agent(t, "merge worker", runtime)
	issueID := parseUUID(dbfx.Issue(t, "green PR #704", testutil.Cols{
		"status": "in_review", "assignee_id": agent, "assignee_type": "agent",
	}))
	review := parseUUID(dbfx.Task(t, agent, testutil.Cols{
		"issue_id": issueID, "runtime_id": runtime, "status": "completed",
	}))
	pr, err := testHandler.Queries.UpsertGitHubPullRequest(ctx, db.UpsertGitHubPullRequestParams{
		WorkspaceID: parseUUID(testWorkspaceID), InstallationID: 8758199, RepoOwner: "acme", RepoName: "merge-ci",
		PrNumber: 704, State: "draft", HeadSha: head,
		PrCreatedAt: pgtype.Timestamptz{Time: now, Valid: true}, PrUpdatedAt: pgtype.Timestamptz{Time: now, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, "DELETE FROM github_pull_request WHERE id=$1", pr.ID)
	dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE pull_request_id=$1", pr.ID)
	dbfx.Cleanup(t, "DELETE FROM agent_review_pass WHERE pull_request_id=$1", pr.ID)
	dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id, pull_request_id) VALUES ($1,$2)", issueID, pr.ID)
	dbfx.Exec(t, "UPDATE github_pull_request SET snapshot_head_sha=$2, checks_rollup_state='SUCCESS' WHERE id=$1", pr.ID, head)
	_, err = testHandler.Queries.UpsertAgentReviewPass(ctx, db.UpsertAgentReviewPassParams{
		WorkspaceID: parseUUID(testWorkspaceID), PullRequestID: pr.ID, IssueID: issueID, TaskID: review,
		ReviewerAgentID: parseUUID(agent), ReviewerLab: "anthropic", HeadSha: head, BaseSha: base, Labels: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	dbfx.Exec(t, "UPDATE agent_review_pass SET last_status_key=$2 WHERE pull_request_id=$1", pr.ID, head+" success reviewed")
	check := func(t *testing.T, want int) mergeStallCandidate {
		t.Helper()
		rows, err := testPool.Query(ctx, "SELECT * FROM ("+mergeStallCandidates+") candidate WHERE candidate.id=$3", now.Add(-30*time.Minute), false, pr.ID)
		if err != nil {
			t.Fatal(err)
		}
		matches, err := pgx.CollectRows(rows, pgx.RowToStructByPos[mergeStallCandidate])
		if err != nil || len(matches) != want {
			t.Fatalf("candidates = %v, err = %v, want %d", matches, err, want)
		}
		if want == 1 {
			return matches[0]
		}
		return mergeStallCandidate{}
	}
	check(t, 0)
	dbfx.Exec(t, "UPDATE agent_review_pass SET created_at=$2 WHERE pull_request_id=$1", pr.ID, now.Add(-31*time.Minute))
	candidate := check(t, 1)
	live := &ghsnapshot.PRSnapshot{
		HeadSHA: head, BaseSHA: base, HasChecks: true,
		Lifecycle: &ghsnapshot.PRLifecycle{State: "draft"}, Labels: []struct{ Name string }{},
		Contexts: []ghsnapshot.CheckContext{{Name: "backend", Status: "completed", Conclusion: "success"}},
	}
	if !mergeStallEvidence(live, candidate, true) {
		t.Fatal("current PASS and green CI must produce a merge candidate")
	}
	live.Contexts[0].Name = "agent-review"
	if mergeStallEvidence(live, candidate, true) {
		t.Fatal("the review status alone is not evidence of green CI")
	}
	live.Contexts[0].Name = "backend"
	live.Labels = append(live.Labels, struct{ Name string }{"hold"})
	if mergeStallEvidence(live, candidate, true) {
		t.Fatal("hold must suppress the merge candidate")
	}
	live.Labels = live.Labels[:0]
	live.BaseSHA = head
	if mergeStallEvidence(live, candidate, true) {
		t.Fatal("changed base must invalidate the PASS")
	}
	dbfx.Exec(t, "UPDATE agent_task_queue SET context=jsonb_build_object('merge_stall_heads',jsonb_build_object($2::text,true)) WHERE id=$1", review, head)
	check(t, 0)

	fixture, _ := newGitHubFixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"ghs_test","permissions":{"pull_requests":"read","checks":"read","statuses":"read"}}`)
		case strings.HasSuffix(r.URL.Path, "/pulls/704"):
			fmt.Fprintf(w, `{"head":{"sha":%q},"base":{"sha":%q,"ref":"main"},"mergeable":true,"state":"open","draft":true,"merged":false,"labels":[],"updated_at":%q}`, head, base, now.UTC().Format(time.RFC3339))
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			fmt.Fprintf(w, `{"total_count":1,"check_runs":[{"id":1,"head_sha":%q,"name":"backend","status":"completed","conclusion":"success"}]}`, head)
		case strings.HasSuffix(r.URL.Path, "/rules/branches/main"):
			fmt.Fprint(w, `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"backend"}]}}]`)
		case strings.HasSuffix(r.URL.Path, "/branches/main"):
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/status"):
			fmt.Fprint(w, `{"total_count":0,"statuses":[]}`)
		default:
			http.NotFound(w, r)
		}
	})
	_, key := generateTestRSAKeyPEM(t)
	old := testHandler.PRRefresh
	testHandler.PRRefresh = testHandler.newPRRefresh(ghsnapshot.NewClient("424242", key, "https://api.github.com", fixture))
	t.Cleanup(func() { testHandler.PRRefresh = old })
	t.Setenv("MULTICA_FLOW_RECOVERY", "enabled")
	dbfx.ExerciseRecoveryStops(t, uuidToString(issueID), agent, runtime, nil, func(t *testing.T, allow bool) {
		dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id=$1 AND handoff_note LIKE 'Check merge readiness%'"), issueID)
		if err := testHandler.observeMergeStalls(t.Context()); err != nil {
			t.Fatal(err)
		}
		var sent bool
		dbfx.QueryRow(t, "SELECT EXISTS (SELECT 1 FROM agent_task_queue WHERE issue_id=$1 AND handoff_note LIKE 'Check merge readiness%')", issueID).Scan(&sent)
		if sent != allow {
			t.Fatalf("merge recovery queued = %t, want %t", sent, allow)
		}
	})
	for range 2 {
		if err := testHandler.observeMergeStalls(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var dispatches int
	dbfx.QueryRow(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND handoff_note LIKE 'Check merge readiness%'",
		issueID, agent).Scan(&dispatches)
	if dispatches != 1 {
		t.Fatalf("passed draft started %d merge follow-ups, want 1", dispatches)
	}
}
