package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const closeGuardSecret = "close-guard-secret"

// fireCloseGuardPR delivers a GitHub pull_request event. state is open, draft,
// merged or closed; base is the branch the PR targets. Each event is newer than
// the last, so none is dropped as stale.
func fireCloseGuardPR(t *testing.T, inst int64, number int32, title, body, state, base string) {
	t.Helper()
	fireCloseGuardPRVia(t, testHandler, inst, number, title, body, state, base)
}

func fireCloseGuardPRVia(t *testing.T, h *Handler, inst int64, number int32, title, body, state, base string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	action, ghState, draft, merged := "edited", "open", state == "draft", state == "merged"
	var mergedAt, closedAt any
	if state == "merged" || state == "closed" {
		action, ghState, closedAt = "closed", "closed", now
		if merged {
			mergedAt = now
		}
	}
	raw, _ := json.Marshal(map[string]any{
		"action": action,
		"pull_request": map[string]any{
			"number": number, "html_url": fmt.Sprintf("https://github.com/acme/widget/pull/%d", number),
			"title": title, "body": body, "state": ghState, "draft": draft, "merged": merged,
			"merged_at": mergedAt, "closed_at": closedAt, "created_at": "2026-12-01T00:00:00Z", "updated_at": now,
			"head": map[string]any{"ref": fmt.Sprintf("fix/%d", number)}, "base": map[string]any{"ref": base},
			"user": map[string]any{"login": "octocat"},
		},
		"repository":   map[string]any{"name": "widget", "owner": map[string]any{"login": "acme"}},
		"installation": map[string]any{"id": inst},
	})
	mac := hmac.New(sha256.New, []byte(closeGuardSecret))
	mac.Write(raw)
	req := httptest.NewRequest("POST", "/api/webhooks/github", bytes.NewReader(raw))
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	testutil.Call(t, h.HandleGitHubWebhook, req).Want(http.StatusAccepted)
}

// closeGuardIssue creates an in-progress issue with four open links: #1 closes
// it in the title, #2 in the body, #3 only names it, and #4 is a draft that
// closes it. Only #1 and #2 may block Done.
func closeGuardIssue(t *testing.T, title string, inst int64) IssueResponse {
	t.Helper()
	t.Setenv("GITHUB_WEBHOOK_SECRET", closeGuardSecret)
	issue := prAutoCompleteTestIssue(t, title, inst)
	fireCloseGuardPR(t, inst, 1, "Closes "+issue.Identifier, "", "open", "main")
	fireCloseGuardPR(t, inst, 2, "Fix filters", "Fixes "+issue.Identifier, "open", "main")
	fireCloseGuardPR(t, inst, 3, issue.Identifier+" follow-up", "", "open", "main")
	fireCloseGuardPR(t, inst, 4, "Draft for "+issue.Identifier, "Closes "+issue.Identifier, "draft", "main")
	if n := linkedPRCountForTest(t, issue.ID); n != 4 {
		t.Fatalf("want 4 linked PRs, got %d", n)
	}
	return issue
}

func patchIssueAs(t *testing.T, userID, workspaceID, issueID string, body map[string]any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := newRequestAs(userID, "PATCH", "/api/issues/"+issueID, body)
	req.Header.Set("X-Workspace-ID", workspaceID)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	testHandler.UpdateIssue(w, withURLParam(req, "id", issueID))
	return w
}

func setStatusAs(t *testing.T, userID, issueID, status string) *httptest.ResponseRecorder {
	t.Helper()
	return patchIssueAs(t, userID, testWorkspaceID, issueID, map[string]any{"status": status}, nil)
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
	if body.Code != "open_pull_requests" || len(body.PullRequests) != len(wantNumbers) {
		t.Fatalf("refusal = %s, want PRs %v", w.Body.String(), wantNumbers)
	}
	for i, n := range wantNumbers {
		if body.PullRequests[i].Number != n || body.PullRequests[i].URL == "" || body.PullRequests[i].ID == "" {
			t.Fatalf("PR %d = %+v, want #%d with id and url", i, body.PullRequests[i], n)
		}
	}
	return body
}

func wantStatus(t *testing.T, w *httptest.ResponseRecorder, code int) {
	t.Helper()
	if w.Code != code {
		t.Fatalf("status = %d, want %d: %s", w.Code, code, w.Body.String())
	}
}

func waiverCountForTest(t *testing.T, issueID string) int {
	t.Helper()
	return dbfx.Count(t, `SELECT count(*) FROM activity_log WHERE issue_id = $1 AND action = 'close_guard_waived'`, issueID)
}

// Done is refused while an open PR closes the issue; references and drafts do
// not count, the issue keeps its status, and other moves still work.
func TestCloseGuard_RefusesDoneWhileClosingPROpen(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	issue := closeGuardIssue(t, "close guard refuses", 8797001)

	wantCloseRefused(t, setStatusAs(t, testUserID, issue.ID, "done"), 1, 2)
	if got := issueStatusForTest(t, issue.ID); got != "in_progress" {
		t.Fatalf("status after refusal = %s, want in_progress", got)
	}
	wantStatus(t, setStatusAs(t, testUserID, issue.ID, "in_review"), http.StatusOK)
	wantStatus(t, setStatusAs(t, testUserID, issue.ID, "cancelled"), http.StatusOK)
}

// Retry after merge: once both closing PRs merge, Done passes although the
// reference and the draft stay open. #2 merges into a stacked parent branch.
func TestCloseGuard_RetryAfterMergeSucceeds(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797002
	issue := closeGuardIssue(t, "close guard retry", inst)

	fireCloseGuardPR(t, inst, 1, "Closes "+issue.Identifier, "", "merged", "main")
	wantCloseRefused(t, setStatusAs(t, testUserID, issue.ID, "done"), 2)

	fireCloseGuardPR(t, inst, 2, "Fix filters", "Fixes "+issue.Identifier, "merged", "feat/parent")
	wantStatus(t, setStatusAs(t, testUserID, issue.ID, "done"), http.StatusOK)
	if got := issueStatusForTest(t, issue.ID); got != "done" {
		t.Fatalf("status = %s, want done", got)
	}
}

// Editing the closing keyword out of an open PR stops it blocking; the link
// stays as a reference.
func TestCloseGuard_KeywordEditClearsIntent(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797005
	issue := closeGuardIssue(t, "close guard edit", inst)

	fireCloseGuardPR(t, inst, 1, issue.Identifier+" filters", "", "open", "main")
	fireCloseGuardPR(t, inst, 2, "Fix filters "+issue.Identifier, "Related to the timeout", "open", "main")
	if n := linkedPRCountForTest(t, issue.ID); n != 4 {
		t.Fatalf("want 4 linked PRs after edits, got %d", n)
	}
	wantStatus(t, setStatusAs(t, testUserID, issue.ID, "done"), http.StatusOK)
}

// setWorkspaceGitHubSettingForTest merges one GitHub setting into the test
// workspace and restores the settings after the test.
func setWorkspaceGitHubSettingForTest(t *testing.T, key string, value bool) {
	t.Helper()
	var previous []byte
	dbfx.QueryRow(t, `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&previous)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings = $1 WHERE id = $2`, previous, testWorkspaceID)
	})
	dbfx.Exec(t, `UPDATE workspace SET settings = COALESCE(settings, '{}'::jsonb) || jsonb_build_object($1::text, $2::boolean) WHERE id = $3`, key, value, testWorkspaceID)
}

// With auto-linking off, editing the closing keyword on an existing link still
// moves the guard both ways, and links neither appear nor disappear. With the
// GitHub master switch off, edits change nothing.
func TestCloseGuard_KeywordEditWithAutoLinkOff(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797007
	issue := closeGuardIssue(t, "close guard auto-link off", inst)
	setWorkspaceGitHubSettingForTest(t, "github_auto_link_prs_enabled", false)

	fireCloseGuardPR(t, inst, 3, "Closes "+issue.Identifier, "", "open", "main")
	fireCloseGuardPR(t, inst, 1, issue.Identifier+" filters", "", "open", "main")
	fireCloseGuardPR(t, inst, 5, "Closes "+issue.Identifier, "", "open", "main")
	if n := linkedPRCountForTest(t, issue.ID); n != 4 {
		t.Fatalf("want the 4 existing links only, got %d", n)
	}
	wantCloseRefused(t, setStatusAs(t, testUserID, issue.ID, "done"), 2, 3)

	setWorkspaceGitHubSettingForTest(t, "github_enabled", false)
	fireCloseGuardPR(t, inst, 2, "Fix filters", "", "open", "main")
	wantCloseRefused(t, setStatusAs(t, testUserID, issue.ID, "done"), 2, 3)

	setWorkspaceGitHubSettingForTest(t, "github_enabled", true)
	fireCloseGuardPR(t, inst, 2, "Fix filters", "", "open", "main")
	fireCloseGuardPR(t, inst, 3, issue.Identifier+" follow-up", "", "open", "main")
	if n := linkedPRCountForTest(t, issue.ID); n != 4 {
		t.Fatalf("want the 4 existing links only, got %d", n)
	}
	wantStatus(t, setStatusAs(t, testUserID, issue.ID, "done"), http.StatusOK)
}

// With auto-linking off and an installation bound to a second workspace, a
// closing keyword counts on an existing link only when the identifier names an
// issue in this workspace alone. (The other workspace auto-links its own issue
// under the existing link policy; that is not this workspace's link.)
func TestCloseGuard_AutoLinkOffSharedInstallation(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797008
	setWorkspaceIssuePrefixForTest(t, "CGS")
	issue := closeGuardIssue(t, "close guard shared installation", inst)
	otherWS := dbfx.Workspace(t, "Close Guard Shared", "close-guard-shared", testutil.Cols{"issue_prefix": "CGS"})
	dbfx.Exec(t, `INSERT INTO github_installation (workspace_id, installation_id, account_login, account_type) VALUES ($1, $2, 'acme', 'User')`, otherWS, inst)
	t.Cleanup(func() {
		bg := context.Background()
		testPool.Exec(bg, `DELETE FROM github_pull_request WHERE workspace_id = $1`, otherWS)
		testPool.Exec(bg, `DELETE FROM github_installation WHERE workspace_id = $1`, otherWS)
	})
	setWorkspaceGitHubSettingForTest(t, "github_auto_link_prs_enabled", false)

	// Only this workspace has the issue: the keyword counts.
	fireCloseGuardPR(t, inst, 3, "Closes "+issue.Identifier, "", "open", "main")
	wantCloseRefused(t, setStatusAs(t, testUserID, issue.ID, "done"), 1, 2, 3)

	// The other workspace gains an issue at the same number: the identifier is
	// ambiguous, so it closes nothing here.
	dbfx.Issue(t, "same number elsewhere", testutil.Cols{"workspace_id": otherWS, "number": issue.Number, "status": "in_progress"})
	fireCloseGuardPR(t, inst, 1, "Closes "+issue.Identifier, "", "open", "main")
	fireCloseGuardPR(t, inst, 2, "Fix filters", "Fixes "+issue.Identifier, "open", "main")
	fireCloseGuardPR(t, inst, 3, "Closes "+issue.Identifier, "", "open", "main")
	if n := linkedPRCountForTest(t, issue.ID); n != 4 {
		t.Fatalf("want the 4 existing links only, got %d", n)
	}
	wantStatus(t, setStatusAs(t, testUserID, issue.ID, "done"), http.StatusOK)
}

// failReadDBTX fails one named single-row read when match accepts its
// arguments: a transient read error among reads that otherwise work.
type failReadDBTX struct {
	db.DBTX
	query string
	match func(args []any) bool
}

func (f failReadDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "-- name: "+f.query+" :one") && f.match(args) {
		return errRow{err: errors.New("database unavailable")}
	}
	return f.DBTX.QueryRow(ctx, sql, args...)
}

// handlerFailingRead is the test handler with one read failing as failReadDBTX.
func handlerFailingRead(query string, match func(args []any) bool) *Handler {
	h := *testHandler
	h.Queries = db.New(failReadDBTX{DBTX: testPool, query: query, match: match})
	return &h
}

// A PR closes three issues: first and second are linked already, fresh is new
// to it (auto-linking on) or linked without intent (off). When the lookup of
// second fails during an edit, fresh is blocked at once and no issue loses its
// intent or link; a later edit that really drops second's keyword clears it.
func TestCloseGuard_LookupFailureKeepsIntent(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	for i, autoLink := range []bool{true, false} {
		t.Run(fmt.Sprintf("auto-link %v", autoLink), func(t *testing.T) {
			inst := int64(8797010 + i)
			first := closeGuardIssue(t, "close guard lookup failure", inst)
			second := prAutoCompleteTestIssue(t, "close guard lookup failure, second", 0)
			fresh := prAutoCompleteTestIssue(t, "close guard lookup failure, fresh", 0)
			fireCloseGuardPR(t, inst, 6, "Closes "+first.Identifier, "Closes "+second.Identifier, "open", "main")
			wantCloseRefused(t, setStatusAs(t, testUserID, second.ID, "done"), 6)
			setWorkspaceGitHubSettingForTest(t, "github_auto_link_prs_enabled", autoLink)
			if !autoLink {
				dbfx.Exec(t, `INSERT INTO issue_pull_request (issue_id, pull_request_id, linked_by_type) VALUES ($1, $2, 'member')`,
					fresh.ID, githubPRIDForTest(t, "widget", 6))
			}

			failing := handlerFailingRead("GetIssueByNumber", func(args []any) bool { return len(args) == 2 && args[1] == second.Number })
			fireCloseGuardPRVia(t, failing, inst, 6, "Closes "+first.Identifier, "Closes "+second.Identifier+"\nCloses "+fresh.Identifier, "open", "main")
			wantCloseRefused(t, setStatusAs(t, testUserID, fresh.ID, "done"), 6)
			wantCloseRefused(t, setStatusAs(t, testUserID, first.ID, "done"), 1, 2, 6)
			wantCloseRefused(t, setStatusAs(t, testUserID, second.ID, "done"), 6)

			fireCloseGuardPR(t, inst, 6, "Closes "+first.Identifier, "Related to "+second.Identifier+"\nCloses "+fresh.Identifier, "open", "main")
			wantCloseRefused(t, setStatusAs(t, testUserID, fresh.ID, "done"), 6)
			wantCloseRefused(t, setStatusAs(t, testUserID, first.ID, "done"), 1, 2, 6)
			wantStatus(t, setStatusAs(t, testUserID, second.ID, "done"), http.StatusOK)
		})
	}
}

// A stale automatic link whose identifier became ambiguous across bound
// workspaces is dropped before a merge is evaluated, even when the exclusion
// read of another, unique reference fails. The ambiguous issue keeps its
// status on that delivery and on a retry.
func TestCloseGuard_AmbiguousLinkDroppedOnPartialReadFailure(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8797012
	t.Setenv("GITHUB_WEBHOOK_SECRET", closeGuardSecret)
	setWorkspaceIssuePrefixForTest(t, "CGA")
	ambiguous := prAutoCompleteTestIssue(t, "close guard ambiguous", inst)
	unique := prAutoCompleteTestIssue(t, "close guard unique", 0)
	otherWS := dbfx.Workspace(t, "Close Guard Ambiguous", "close-guard-ambiguous", testutil.Cols{"issue_prefix": "CGA"})
	dbfx.Exec(t, `INSERT INTO github_installation (workspace_id, installation_id, account_login, account_type) VALUES ($1, $2, 'acme', 'User')`, otherWS, inst)
	t.Cleanup(func() {
		bg := context.Background()
		testPool.Exec(bg, `DELETE FROM github_pull_request WHERE workspace_id = $1`, otherWS)
		testPool.Exec(bg, `DELETE FROM github_installation WHERE workspace_id = $1`, otherWS)
	})
	dbfx.Issue(t, "same number elsewhere", testutil.Cols{"workspace_id": otherWS, "number": ambiguous.Number, "status": "in_progress"})

	title := "Fix " + ambiguous.Identifier + " and " + unique.Identifier
	fireCloseGuardPR(t, inst, 7, title, "", "open", "main")
	if n := linkedPRCountForTest(t, ambiguous.ID); n != 0 {
		t.Fatalf("ambiguous identifier linked %d PRs", n)
	}
	dbfx.Exec(t, `INSERT INTO issue_pull_request (issue_id, pull_request_id, linked_by_type) VALUES ($1, $2, 'system')`,
		ambiguous.ID, githubPRIDForTest(t, "widget", 7))

	failing := handlerFailingRead("IsPullRequestExcludedFromIssue", func(args []any) bool { return len(args) == 2 && args[0] == parseUUID(unique.ID) })
	for _, h := range []*Handler{failing, testHandler} {
		fireCloseGuardPRVia(t, h, inst, 7, title, "", "merged", "main")
		if n := linkedPRCountForTest(t, ambiguous.ID); n != 0 {
			t.Fatalf("the stale ambiguous link survived the merge: %d links", n)
		}
		if got := issueStatusForTest(t, ambiguous.ID); got != "in_progress" {
			t.Fatalf("ambiguous issue status = %s after merge, want in_progress", got)
		}
	}
}

// Self-hosted providers follow the same rule.
func TestCloseGuard_SelfHostedProvider(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	ctx := context.Background()
	connID := seedVCSConnection(t, ctx, withVCSBox(t), "forgejo", "https://forgejo.test")
	issue := newVCSIssue(t, "close guard forgejo")
	t.Cleanup(func() { cleanupVCS(ctx, issue.ID) })
	deliver := func(body string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"action": "edited",
			"pull_request": map[string]any{
				"number": 9, "html_url": "https://forgejo.test/acme/widget/pulls/9",
				"title": "Fix login " + issue.Identifier, "body": body, "state": "open",
				"created_at": "2026-12-01T00:00:00Z", "updated_at": time.Now().UTC().Format(time.RFC3339Nano),
				"head": map[string]any{"ref": "fix/login", "sha": "abc"}, "user": map[string]any{"username": "octo"},
			},
			"repository": map[string]any{"name": "widget", "owner": map[string]any{"username": "acme"}},
		})
		w := httptest.NewRecorder()
		testHandler.HandleVCSWebhook(w, vcsWebhookReq(connID, map[string]string{
			"X-Gitea-Event": "pull_request", "X-Gitea-Signature": giteaSig(raw),
		}, raw))
		wantStatus(t, w, http.StatusAccepted)
	}

	deliver("Closes " + issue.Identifier)
	wantCloseRefused(t, setStatusAs(t, testUserID, issue.ID, "done"), 9)
	deliver("Follow-up for the login fix")
	wantStatus(t, setStatusAs(t, testUserID, issue.ID, "done"), http.StatusOK)
}

// Only a human owner or admin can waive, with a reason, covering every open
// closing PR. The waiver writes one activity row.
func TestCloseGuard_Waiver(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	issue := closeGuardIssue(t, "close guard waiver", 8797003)
	refusal := wantCloseRefused(t, setStatusAs(t, testUserID, issue.ID, "done"), 1, 2)
	allIDs := []string{refusal.PullRequests[0].ID, refusal.PullRequests[1].ID}
	waive := func(reason string, ids []string) map[string]any {
		return map[string]any{"status": "done", "close_waiver": map[string]any{"reason": reason, "pull_request_ids": ids}}
	}

	wantStatus(t, patchIssueAs(t, testUserID, testWorkspaceID, issue.ID, waive("   ", allIDs), nil), http.StatusBadRequest)

	memberID := dbfx.User(t, "Close Guard Member", "close-guard-member@multica.test")
	dbfx.Member(t, testWorkspaceID, memberID, "member")
	wantStatus(t, patchIssueAs(t, memberID, testWorkspaceID, issue.ID, waive("shipped elsewhere", allIDs), nil), http.StatusForbidden)

	agentID := createHandlerTestAgent(t, "close-guard-agent", nil)
	agentHeaders := map[string]string{"X-Agent-ID": agentID, "X-Task-ID": createHandlerTestTaskForAgentOnIssue(t, agentID, issue.ID)}
	wantStatus(t, patchIssueAs(t, testUserID, testWorkspaceID, issue.ID, waive("shipped elsewhere", allIDs), agentHeaders), http.StatusForbidden)

	// The waiver named only #1, so #2 is new to the caller: refuse with the list.
	wantCloseRefused(t, patchIssueAs(t, testUserID, testWorkspaceID, issue.ID, waive("shipped elsewhere", allIDs[:1]), nil), 1, 2)
	if n := waiverCountForTest(t, issue.ID); n != 0 {
		t.Fatalf("refused waivers wrote %d activity rows", n)
	}
	if got := issueStatusForTest(t, issue.ID); got != "in_progress" {
		t.Fatalf("status after refused waivers = %s, want in_progress", got)
	}

	wantStatus(t, patchIssueAs(t, testUserID, testWorkspaceID, issue.ID, waive("  shipped in the hotfix branch  ", allIDs), nil), http.StatusOK)
	if got := issueStatusForTest(t, issue.ID); got != "done" {
		t.Fatalf("status after waiver = %s, want done", got)
	}
	if n := waiverCountForTest(t, issue.ID); n != 1 {
		t.Fatalf("waiver activity rows = %d, want 1", n)
	}
	var actorType, actorID, reason string
	var prs int
	dbfx.QueryRow(t, `SELECT actor_type, actor_id::text, details->>'reason', jsonb_array_length(details->'pull_requests')
		FROM activity_log WHERE issue_id = $1 AND action = 'close_guard_waived'`, issue.ID).Scan(&actorType, &actorID, &reason, &prs)
	if actorType != "member" || actorID != testUserID || reason != "shipped in the hotfix branch" || prs != 2 {
		t.Fatalf("waiver row = %s %s %q %d PRs", actorType, actorID, reason, prs)
	}
}

// An admin demoted after the request's precheck is refused by the role read
// inside the write's transaction.
func TestCloseGuard_WaiverRoleLostMidRequest(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	issue := closeGuardIssue(t, "close guard role loss", 8797006)
	refusal := wantCloseRefused(t, setStatusAs(t, testUserID, issue.ID, "done"), 1, 2)
	adminID := dbfx.User(t, "Close Guard Admin", "close-guard-admin@multica.test")
	dbfx.Member(t, testWorkspaceID, adminID, "admin")

	original := testHandler.TxStarter
	t.Cleanup(func() { testHandler.TxStarter = original })
	testHandler.TxStarter = hookedTxStarter{base: original, hook: func() error {
		testHandler.TxStarter = original
		_, err := testPool.Exec(context.Background(), `UPDATE member SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`, testWorkspaceID, adminID)
		return err
	}}
	body := map[string]any{"status": "done", "close_waiver": map[string]any{
		"reason": "shipped elsewhere", "pull_request_ids": []string{refusal.PullRequests[0].ID, refusal.PullRequests[1].ID},
	}}
	wantStatus(t, patchIssueAs(t, adminID, testWorkspaceID, issue.ID, body, nil), http.StatusForbidden)
	if got, n := issueStatusForTest(t, issue.ID), waiverCountForTest(t, issue.ID); got != "in_progress" || n != 0 {
		t.Fatalf("after role loss: status %s, %d waiver rows", got, n)
	}
}

// A waiver cannot reach an issue in another workspace.
func TestCloseGuard_WaiverWorkspaceIsolation(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	otherWS := dbfx.Workspace(t, "Close Guard Other", "close-guard-other", testutil.Cols{"issue_prefix": "CGO"})
	otherIssue := dbfx.Issue(t, "other workspace issue", testutil.Cols{"workspace_id": otherWS, "status": "in_progress"})
	body := map[string]any{"status": "done", "close_waiver": map[string]any{"reason": "shipped elsewhere", "pull_request_ids": []string{}}}
	for _, ws := range []string{testWorkspaceID, otherWS} {
		w := patchIssueAs(t, testUserID, ws, otherIssue, body, nil)
		if w.Code != http.StatusNotFound && w.Code != http.StatusForbidden {
			t.Fatalf("X-Workspace-ID %s: status = %d, want 404 or 403: %s", ws, w.Code, w.Body.String())
		}
	}
	if got, n := issueStatusForTest(t, otherIssue), waiverCountForTest(t, otherIssue); got != "in_progress" || n != 0 {
		t.Fatalf("other workspace issue: status %s, %d waiver rows", got, n)
	}
}

// A batch move to done skips a guarded issue instead of failing the batch.
func TestCloseGuard_BatchSkipsGuardedIssue(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	issue := closeGuardIssue(t, "close guard batch", 8797004)
	req := newRequest("POST", "/api/issues/batch-update", map[string]any{
		"issue_ids": []string{issue.ID},
		"updates":   map[string]any{"status": "done"},
	})
	w := httptest.NewRecorder()
	testHandler.BatchUpdateIssues(w, req)
	wantStatus(t, w, http.StatusOK)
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
