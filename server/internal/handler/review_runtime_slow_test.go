package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

const slowReviewAnswer = 250 * time.Millisecond

// addReviewBaseMerges appends count clean merges of the base branch. Every
// merge needs its own GitHub reads before its author can be left out.
func addReviewBaseMerges(g *fakeReviewGitHub, count int) {
	oid := func(kind, i int) string { return fmt.Sprintf("%038x%02x", kind, i) }
	blob, tree := oid(1, 0), oid(2, 0)
	objects := map[string]any{}
	object := func(sha string) map[string]any {
		return map[string]any{"sha": sha, "tree": map[string]string{"sha": tree}}
	}
	objects["git/trees/"+tree] = map[string]any{"sha": tree, "truncated": false, "tree": []any{
		map[string]string{"path": "docs/guide.md", "mode": "100644", "type": "blob", "sha": blob}}}
	for i := range count {
		head, incoming := oid(3, i), oid(4, i)
		objects["compare/"+incoming+"..."+reviewBaseB] = map[string]any{"merge_base_commit": map[string]string{"sha": incoming}}
		objects["compare/"+head+"..."+incoming] = map[string]any{"merge_base_commit": map[string]any{"sha": tree, "commit": object(tree)}}
		objects["git/commits/"+head], objects["git/commits/"+incoming] = object(head), object(incoming)
		g.commits = append(g.commits, map[string]any{
			"sha": oid(5, i), "author": map[string]string{"login": "acme-app[bot]", "type": "Bot"},
			"committer": map[string]string{"login": "web-flow"},
			"parents":   []any{map[string]string{"sha": head}, map[string]string{"sha": incoming}},
			"commit": map[string]any{"author": map[string]string{"name": "acme-app[bot]"}, "tree": map[string]string{"sha": tree},
				"verification": map[string]any{"verified": true}},
		})
	}
	if g.objects == nil {
		g.objects = map[string]any{}
	}
	maps.Copy(g.objects, objects)
}

// queueReviewCopies queues the fixture's review on more issues, each with its
// own pull request, and returns every queued review.
func (f reviewQueueFixture) queueReviewCopies(t *testing.T, count int) []string {
	t.Helper()
	reviews := []string{f.review}
	for i := range count {
		issue := dbfx.Issue(t, fmt.Sprintf("slow review %d", i))
		dbfx.Exec(t, `UPDATE issue SET project_id=s.project_id,status=s.status,assignee_type=s.assignee_type,assignee_id=s.assignee_id
			FROM issue s WHERE issue.id=$1 AND s.id=$2`, issue, f.issueID)
		var pr string
		dbfx.QueryRow(t, `INSERT INTO github_pull_request (workspace_id,installation_id,repo_owner,repo_name,pr_number,title,state,html_url,head_sha,pr_created_at,pr_updated_at)
			SELECT workspace_id,installation_id,repo_owner,repo_name,$2::int,title,state,html_url||($2::int)::text,head_sha,pr_created_at,pr_updated_at
			FROM github_pull_request WHERE id=$1 RETURNING id`, f.prID, 100+i).Scan(&pr)
		dbfx.Cleanup(t, "DELETE FROM github_pull_request WHERE id=$1", pr)
		dbfx.Exec(t, "INSERT INTO issue_pull_request (issue_id,pull_request_id) VALUES ($1,$2)", issue, pr)
		dbfx.Cleanup(t, "DELETE FROM issue_pull_request WHERE pull_request_id=$1", pr)
		run := dbfx.Task(t, f.authorID, testutil.Cols{"status": "completed", "issue_id": issue, "runtime_id": f.codex,
			"started_at": reviewCommitTime, "completed_at": reviewCommitTime.Add(2 * time.Minute), "workflow_step": "in_progress"})
		putQueueReceipt(t, run, issue, queueAuthorCodex)
		reviews = append(reviews, dbfx.Task(t, f.reviewerID, testutil.Cols{"issue_id": issue, "runtime_id": f.claude, "workflow_step": "agent_review",
			// A rerun skips the CI check, which is not under test.
			"trigger_evidence_kind": "rerun"}))
	}
	dbfx.Exec(t, "UPDATE agent_task_queue SET trigger_evidence_kind='rerun' WHERE id=$1", f.review)
	dbfx.Exec(t, "UPDATE agent SET max_concurrent_tasks=20 WHERE id=$1", f.reviewerID)
	dbfx.Exec(t, "UPDATE agent_runtime SET max_concurrent_tasks=NULL WHERE id=$1", f.claude)
	return reviews
}

// claimReviewBatch polls count times as a daemon does. Each poll has a five-second
// budget and hands out one run for each agent.
func (f reviewQueueFixture) claimReviewBatch(t *testing.T, count int, heldTaskIDs []string) map[string]bool {
	t.Helper()
	request := map[string]any{"daemon_id": batchClaimTestDaemonID, "runtime_ids": []string{f.claude}, "max_tasks": count}
	// An explicit empty inventory allows immediate redelivery. A nil inventory
	// omits the field, leaving dispatched tasks to the stale-claim timeout.
	if heldTaskIDs != nil {
		request["held_task_ids"] = heldTaskIDs
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	claimed := map[string]bool{}
	for range count {
		w := httptest.NewRecorder()
		testHandler.ClaimTasksByRuntime(w, asRuntimeOwner(httptest.NewRequest(http.MethodPost, "/api/daemon/tasks/claim", bytes.NewReader(body))))
		var response batchClaimResponse
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK {
			t.Fatalf("batch claim: code=%d err=%v body=%s", w.Code, err, w.Body)
		}
		for _, task := range response.Tasks {
			claimed[task.ID] = true
		}
	}
	return claimed
}

// The measured failure: each queued review read all its evidence again in the
// claim, which used up the claim budget, so no review started.
func TestReviewRuntimeSlowGitHubReviewsAllGetClaimed(t *testing.T) {
	t.Setenv("GITHUB_APP_SLUG", "acme-app")
	f := newReviewQueueFixture(t, 1, 0, 0)
	f.gh.set(func(g *fakeReviewGitHub) { addReviewBaseMerges(g, 2) })
	reviews := f.queueReviewCopies(t, 5)
	f.gh.delay.Store(int64(slowReviewAnswer))
	if err := testHandler.routeQueuedReviews(t.Context()); err != nil {
		t.Fatal(err)
	}
	swept := f.gh.calls.Load()
	claimed := f.claimReviewBatch(t, len(reviews), nil)
	t.Logf("%d reviews: %d GitHub calls in the sweep, %d in the claim", len(reviews), swept, f.gh.calls.Load()-swept)
	for _, review := range reviews {
		var context string
		dbfx.QueryRow(t, "SELECT COALESCE(context::text,'') FROM agent_task_queue WHERE id=$1", review).Scan(&context)
		if !claimed[review] || strings.Contains(context, "claim_source_failures") {
			t.Errorf("review %s: claimed=%v context=%s", review, claimed[review], context)
		}
	}
}
