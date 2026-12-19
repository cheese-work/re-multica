package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// closeGuardIssue creates an in-progress issue with an open PR that closes it
// (#1) and an open PR that only names it (#2).
func closeGuardIssue(t *testing.T, title string, installationID int64) (IssueResponse, string) {
	t.Helper()
	secret := "close-guard-secret"
	t.Setenv("GITHUB_WEBHOOK_SECRET", secret)
	issue := prAutoCompleteTestIssue(t, title, installationID)
	firePRWebhook(t, secret, installationID, 1, "Closes "+issue.Identifier, "", "fix/a", "opened")
	firePRWebhook(t, secret, installationID, 2, issue.Identifier+" follow-up", "", "fix/b", "opened")
	if n := linkedPRCountForTest(t, issue.ID); n != 2 {
		t.Fatalf("want 2 linked PRs, got %d", n)
	}
	return issue, secret
}

func patchIssueAs(t *testing.T, userID, issueID string, body map[string]any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := newRequestAs(userID, "PATCH", "/api/issues/"+issueID, body)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	testHandler.UpdateIssue(w, withURLParam(req, "id", issueID))
	return w
}

type closeGuardRefusal struct {
	Code         string `json:"code"`
	PullRequests []struct {
		ID     string `json:"id"`
		Number int32  `json:"number"`
		URL    string `json:"url"`
	} `json:"pull_requests"`
}

func wantCloseRefused(t *testing.T, w *httptest.ResponseRecorder, wantNumbers ...int32) closeGuardRefusal {
	t.Helper()
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", w.Code, w.Body.String())
	}
	var body closeGuardRefusal
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode refusal: %v", err)
	}
	if body.Code != "open_pull_requests" {
		t.Fatalf("code = %q, want open_pull_requests", body.Code)
	}
	if len(body.PullRequests) != len(wantNumbers) {
		t.Fatalf("listed %d PRs, want %v: %s", len(body.PullRequests), wantNumbers, w.Body.String())
	}
	for i, n := range wantNumbers {
		if body.PullRequests[i].Number != n || body.PullRequests[i].URL == "" || body.PullRequests[i].ID == "" {
			t.Fatalf("PR %d = %+v, want #%d with id and url", i, body.PullRequests[i], n)
		}
	}
	return body
}

func waiverCountForTest(t *testing.T, issueID string) int {
	t.Helper()
	return dbfx.Count(t, `SELECT count(*) FROM activity_log WHERE issue_id = $1 AND action = 'close_guard_waived'`, issueID)
}

// A done-category status is refused while a linked PR is open, the issue keeps
// its status, and other moves still work.
func TestCloseGuard_RefusesDoneWhileLinkedPROpen(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	issue, _ := closeGuardIssue(t, "close guard refuses", 8797001)

	wantCloseRefused(t, patchIssueAs(t, testUserID, issue.ID, map[string]any{"status": "done"}, nil), 1, 2)
	if got := issueStatusForTest(t, issue.ID); got != "in_progress" {
		t.Fatalf("status after refusal = %s, want in_progress", got)
	}
	if w := patchIssueAs(t, testUserID, issue.ID, map[string]any{"status": "in_review"}, nil); w.Code != http.StatusOK {
		t.Fatalf("non-done move = %d: %s", w.Code, w.Body.String())
	}
	if w := patchIssueAs(t, testUserID, issue.ID, map[string]any{"status": "cancelled"}, nil); w.Code != http.StatusOK {
		t.Fatalf("cancel = %d: %s", w.Code, w.Body.String())
	}
}

// Retry after merge: once each linked PR is merged or closed, done passes.
func TestCloseGuard_RetryAfterMergeSucceeds(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797002
	issue, secret := closeGuardIssue(t, "close guard retry", inst)

	firePRWebhook(t, secret, inst, 1, "Closes "+issue.Identifier, "", "fix/a", "merged")
	wantCloseRefused(t, patchIssueAs(t, testUserID, issue.ID, map[string]any{"status": "done"}, nil), 2)

	firePRWebhook(t, secret, inst, 2, issue.Identifier+" follow-up", "", "fix/b", "closed")
	if w := patchIssueAs(t, testUserID, issue.ID, map[string]any{"status": "done"}, nil); w.Code != http.StatusOK {
		t.Fatalf("retry after merge = %d: %s", w.Code, w.Body.String())
	}
	if got := issueStatusForTest(t, issue.ID); got != "done" {
		t.Fatalf("status = %s, want done", got)
	}
}

// Only a human owner or admin can waive, with a reason, covering every open PR.
// The waiver writes one activity row.
func TestCloseGuard_Waiver(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	issue, _ := closeGuardIssue(t, "close guard waiver", 8797003)
	refusal := wantCloseRefused(t, patchIssueAs(t, testUserID, issue.ID, map[string]any{"status": "done"}, nil), 1, 2)
	allIDs := []string{refusal.PullRequests[0].ID, refusal.PullRequests[1].ID}
	waive := func(reason string, ids []string) map[string]any {
		return map[string]any{"status": "done", "close_waiver": map[string]any{"reason": reason, "pull_request_ids": ids}}
	}

	if w := patchIssueAs(t, testUserID, issue.ID, waive("   ", allIDs), nil); w.Code != http.StatusBadRequest {
		t.Fatalf("blank reason = %d, want 400: %s", w.Code, w.Body.String())
	}

	memberID := dbfx.User(t, "Close Guard Member", "close-guard-member@multica.test")
	dbfx.Member(t, testWorkspaceID, memberID, "member")
	if w := patchIssueAs(t, memberID, issue.ID, waive("shipped elsewhere", allIDs), nil); w.Code != http.StatusForbidden {
		t.Fatalf("plain member waiver = %d, want 403: %s", w.Code, w.Body.String())
	}

	agentID := createHandlerTestAgent(t, "close-guard-agent", nil)
	taskID := createHandlerTestTaskForAgentOnIssue(t, agentID, issue.ID)
	agentHeaders := map[string]string{"X-Agent-ID": agentID, "X-Task-ID": taskID}
	if w := patchIssueAs(t, testUserID, issue.ID, waive("shipped elsewhere", allIDs), agentHeaders); w.Code != http.StatusForbidden {
		t.Fatalf("agent waiver = %d, want 403: %s", w.Code, w.Body.String())
	}

	// The waiver named only #1, so #2 is new to the caller: refuse with the list.
	wantCloseRefused(t, patchIssueAs(t, testUserID, issue.ID, waive("shipped elsewhere", allIDs[:1]), nil), 1, 2)
	if n := waiverCountForTest(t, issue.ID); n != 0 {
		t.Fatalf("refused waivers wrote %d activity rows", n)
	}
	if got := issueStatusForTest(t, issue.ID); got != "in_progress" {
		t.Fatalf("status after refused waivers = %s, want in_progress", got)
	}

	if w := patchIssueAs(t, testUserID, issue.ID, waive("  shipped in the hotfix branch  ", allIDs), nil); w.Code != http.StatusOK {
		t.Fatalf("owner waiver = %d: %s", w.Code, w.Body.String())
	}
	if got := issueStatusForTest(t, issue.ID); got != "done" {
		t.Fatalf("status after waiver = %s, want done", got)
	}
	if n := waiverCountForTest(t, issue.ID); n != 1 {
		t.Fatalf("waiver activity rows = %d, want 1", n)
	}
	var actorType, actorID, reason string
	var numbers int
	dbfx.QueryRow(t, `SELECT actor_type, actor_id::text, details->>'reason', jsonb_array_length(details->'pull_requests')
		FROM activity_log WHERE issue_id = $1 AND action = 'close_guard_waived'`, issue.ID).Scan(&actorType, &actorID, &reason, &numbers)
	if actorType != "member" || actorID != testUserID || reason != "shipped in the hotfix branch" || numbers != 2 {
		t.Fatalf("waiver row = %s %s %q %d PRs", actorType, actorID, reason, numbers)
	}
}

// A batch move to done skips a guarded issue instead of failing the batch.
func TestCloseGuard_BatchSkipsGuardedIssue(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	issue, _ := closeGuardIssue(t, "close guard batch", 8797004)
	req := newRequest("POST", "/api/issues/batch-update", map[string]any{
		"issue_ids": []string{issue.ID},
		"updates":   map[string]any{"status": "done"},
	})
	w := httptest.NewRecorder()
	testHandler.BatchUpdateIssues(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("batch = %d: %s", w.Code, w.Body.String())
	}
	var body struct {
		Results []batchIssueResult `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Results) != 1 || body.Results[0].Outcome != batchOutcomeSkipped || body.Results[0].Code != "open_pull_requests" {
		t.Fatalf("batch results = %+v", body.Results)
	}
	if got := issueStatusForTest(t, issue.ID); got != "in_progress" {
		t.Fatalf("status = %s, want in_progress", got)
	}
}
