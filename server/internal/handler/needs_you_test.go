package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/testutil"
)

const (
	needsYouHead  = "1111111111111111111111111111111111111111"
	needsYouStale = "2222222222222222222222222222222222222222"
)

// needsYouFor reads the lens as a signed-in user, keyed by issue.
func needsYouFor(t *testing.T, userID string) map[string][]NeedsYouResponse {
	t.Helper()
	pat := "mul_" + uuid.NewString()
	dbfx.Insert(t, "personal_access_token", testutil.Cols{"user_id": userID, "name": "Needs you test",
		"token_hash": auth.HashToken(pat), "token_prefix": pat[:12]})
	lens := inboxOwnerRead{path: "/api/inbox/needs-you", handler: (*Handler).ListNeedsYou}
	var items []NeedsYouResponse
	testutil.Call(t, lens.serve(testHandler), lens.request(pat, testWorkspaceID)).Want(http.StatusOK).JSON(&items)
	byIssue := map[string][]NeedsYouResponse{}
	for _, item := range items {
		byIssue[item.IssueID] = append(byIssue[item.IssueID], item)
	}
	return byIssue
}

func needsYouQuestion(t *testing.T, issueID string) string {
	t.Helper()
	id := dbfx.Comment(t, issueID, "Which one?")
	dbfx.Exec(t, `UPDATE comment SET question = '{"questions":[{"question":"Ship it?"}]}'::jsonb WHERE id = $1`, id)
	return id
}

func needsYouReview(t *testing.T, issueID, state, headSHA string) {
	t.Helper()
	repo := "needs-you-" + uuid.NewString()
	now := time.Now()
	prID := dbfx.Insert(t, "github_pull_request", testutil.Cols{"workspace_id": testWorkspaceID, "installation_id": 0,
		"repo_owner": "acme", "repo_name": repo, "pr_number": 7, "title": "Add the lens", "state": state,
		"html_url": "https://github.com/acme/" + repo + "/pull/7", "head_sha": headSHA,
		"pr_created_at": now, "pr_updated_at": now})
	dbfx.Exec(t, `INSERT INTO issue_pull_request (issue_id, pull_request_id) VALUES ($1, $2)`, issueID, prID)
	dbfx.Cleanup(t, `DELETE FROM issue_pull_request WHERE pull_request_id = $1`, prID)
	dbfx.Exec(t, `INSERT INTO agent_review_pass (workspace_id, pull_request_id, issue_id, task_id, reviewer_agent_id,
		reviewer_lab, head_sha, base_sha, labels) VALUES ($1, $2, $3, gen_random_uuid(), gen_random_uuid(), 'openai', $4, $4, '{}')`,
		testWorkspaceID, prID, issueID, needsYouHead)
	dbfx.Cleanup(t, `DELETE FROM agent_review_pass WHERE pull_request_id = $1`, prID)
}

func TestNeedsYouArchiveCannotHideAGate(t *testing.T) {
	parent := dbfx.Issue(t, "needs you parent")
	issue := dbfx.Issue(t, "needs you child", testutil.Cols{"parent_issue_id": parent})
	question := needsYouQuestion(t, issue)
	dbfx.Insert(t, "inbox_item", testutil.Cols{"workspace_id": testWorkspaceID, "issue_id": issue, "archived": true,
		"recipient_type": "member", "recipient_id": testUserID, "type": "agent_question", "severity": "info", "title": "Archived"})

	got := needsYouFor(t, testUserID)[issue]
	if len(got) != 1 || got[0].Kind != "question" || got[0].ID != question || got[0].Summary != "Ship it?" {
		t.Fatalf("archived notification hid the open question: %+v", got)
	}
	if got[0].ParentIssueID == nil || *got[0].ParentIssueID != parent || *got[0].ParentTitle != "needs you parent" {
		t.Fatalf("gate is not grouped by its parent: %+v", got[0])
	}

	dbfx.Exec(t, `UPDATE comment SET question_answered_at = now() WHERE id = $1`, question)
	if got := needsYouFor(t, testUserID)[issue]; len(got) != 0 {
		t.Fatalf("answered question still listed: %+v", got)
	}
}

func TestNeedsYouReviewRevisionAndLab(t *testing.T) {
	current := dbfx.Issue(t, "needs you current review")
	needsYouReview(t, current, "open", needsYouHead)
	stale := dbfx.Issue(t, "needs you stale review")
	needsYouReview(t, stale, "draft", needsYouStale)
	merged := dbfx.Issue(t, "needs you merged review")
	needsYouReview(t, merged, "merged", needsYouHead)

	got := needsYouFor(t, testUserID)
	if g := got[current]; len(g) != 1 || g[0].Stale || g[0].ReviewerLab != "openai" || g[0].ReviewedSHA != needsYouHead || g[0].EvidenceURL == "" {
		t.Fatalf("current review: %+v", g)
	}
	if g := got[stale]; len(g) != 1 || !g[0].Stale || g[0].ReviewedSHA != needsYouHead || g[0].HeadSHA != needsYouStale {
		t.Fatalf("a moved head must read stale: %+v", g)
	}
	if g := got[merged]; len(g) != 0 {
		t.Fatalf("merged pull request is not an open gate: %+v", g)
	}
}

func TestNeedsYouScope(t *testing.T) {
	f := newPrivateProjectFixture(t)
	needsYouQuestion(t, f.secretIssue)
	child := dbfx.Issue(t, f.marker+" public child", testutil.Cols{"parent_issue_id": f.secretIssue, "number": 990000 + int(time.Now().UnixNano()%9000)})
	needsYouQuestion(t, child)
	closed := dbfx.Issue(t, f.marker+" closed", testutil.Cols{"status": "done", "number": 980000 + int(time.Now().UnixNano()%9000)})
	needsYouQuestion(t, closed)
	for _, id := range []string{f.secretIssue, child, closed} {
		dbfx.Exec(t, `INSERT INTO issue_subscriber (issue_id, user_type, user_id, reason) VALUES ($1, 'member', $2, 'manual')
			ON CONFLICT DO NOTHING`, id, f.outsider)
		dbfx.Cleanup(t, `DELETE FROM issue_subscriber WHERE issue_id = $1`, id)
	}

	got := needsYouFor(t, f.outsider)
	if len(got[f.secretIssue]) != 0 {
		t.Fatalf("private-project gate leaked: %+v", got[f.secretIssue])
	}
	if g := got[child]; len(g) != 1 || g[0].ParentIssueID != nil || g[0].ParentTitle != nil {
		t.Fatalf("private parent leaked or visible child missing: %+v", g)
	}
	if len(got[closed]) != 0 {
		t.Fatalf("done-category issue still has a gate: %+v", got[closed])
	}
	if got := needsYouFor(t, f.insider); len(got[child]) != 0 {
		t.Fatalf("a member unrelated to the issue was asked: %+v", got[child])
	}
}
