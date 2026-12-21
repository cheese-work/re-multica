package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func postGitHubWebhook(t *testing.T, url, secret, event string, payload map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	req, _ := http.NewRequest("POST", url+"/api/webhooks/github", bytes.NewReader(raw))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("webhook: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202", resp.StatusCode)
	}
}

// feedbackServer serves the real router with the subscriber and notification
// listeners main.go registers, with mirroring on, and links one open PR
// (acme/<repo>#5, App installation base) to every issue given.
func feedbackServer(t *testing.T, base int64, issueIDs ...string) (url, secret string, repo map[string]any) {
	t.Helper()
	ctx := context.Background()
	queries := db.New(testPool)
	hub := realtime.NewHub()
	go hub.Run()
	flags := featureflag.NewStaticProvider()
	flags.Set(featureflags.GitHubPRFeedback, featureflag.Rule{Default: true})
	router, _ := NewRouterWithOptions(testPool, hub, newNotificationBus(t, queries), analytics.NoopClient{}, nil, RouterOptions{FeatureFlags: featureflag.NewService(flags)})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	secret = "gh-feedback-notify-secret"
	t.Setenv("GITHUB_WEBHOOK_SECRET", secret)
	name := fmt.Sprintf("notify-%d", base)

	ws := util.MustParseUUID(testWorkspaceID)
	if _, err := queries.CreateGitHubInstallation(ctx, db.CreateGitHubInstallationParams{
		WorkspaceID: ws, InstallationID: base, AccountLogin: "acme", AccountType: "Organization",
	}); err != nil {
		t.Fatalf("CreateGitHubInstallation: %v", err)
	}
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	pr, err := queries.UpsertGitHubPullRequest(ctx, db.UpsertGitHubPullRequestParams{
		WorkspaceID: ws, InstallationID: base, RepoOwner: "acme", RepoName: name, PrNumber: 5,
		Title: "Fix filters", State: "open", HtmlUrl: "https://github.com/acme/" + name + "/pull/5",
		PrCreatedAt: now, PrUpdatedAt: now, HeadSha: "abc123",
	})
	if err != nil {
		t.Fatalf("UpsertGitHubPullRequest: %v", err)
	}
	for _, issueID := range issueIDs {
		if _, err := queries.LinkIssueToPullRequest(ctx, db.LinkIssueToPullRequestParams{IssueID: util.MustParseUUID(issueID), PullRequestID: pr.ID}); err != nil {
			t.Fatalf("LinkIssueToPullRequest: %v", err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		for _, issueID := range issueIDs {
			cleanupInboxForIssue(t, issueID)
			testPool.Exec(bg, `DELETE FROM comment WHERE issue_id = $1`, issueID)
			testPool.Exec(bg, `DELETE FROM comment_idempotency_receipt WHERE issue_id = $1`, issueID)
			testPool.Exec(bg, `DELETE FROM issue_subscriber WHERE issue_id = $1`, issueID)
		}
		testPool.Exec(bg, `DELETE FROM issue_pull_request WHERE pull_request_id = $1`, pr.ID)
		testPool.Exec(bg, `DELETE FROM github_pull_request WHERE id = $1`, pr.ID)
		testPool.Exec(bg, `DELETE FROM github_installation WHERE installation_id = $1`, base)
	})
	return server.URL, secret, map[string]any{"name": name, "owner": map[string]any{"login": "acme"}}
}

// A mirrored GitHub review runs through the real webhook route and listeners:
// its mention markup notifies nobody, a linked member's review still reaches
// subscribers as an ordinary comment, and an External comment creates no
// inbox rows at all.
func TestGitHubFeedback_NotifiesSubscribersButNeverMentions(t *testing.T) {
	ctx := context.Background()
	queries := db.New(testPool)
	base := 72000000 + time.Now().UnixNano()%1000000

	stamp := time.Now().UnixNano()
	reviewerEmail := fmt.Sprintf("gh-notify-reviewer-%d@multica.ai", stamp)
	targetEmail := fmt.Sprintf("gh-notify-target-%d@multica.ai", stamp)
	otherEmail := fmt.Sprintf("gh-notify-other-%d@multica.ai", stamp)
	reviewer := createNotificationMember(t, reviewerEmail)
	target := createNotificationMember(t, targetEmail)
	other := createNotificationMember(t, otherEmail)
	for _, e := range []string{reviewerEmail, targetEmail, otherEmail} {
		t.Cleanup(func() { cleanupTestUser(t, e) })
	}
	if _, err := testPool.Exec(ctx, `UPDATE "user" SET github_user_id = $2 WHERE id = $1`, reviewer, base+1); err != nil {
		t.Fatalf("verify reviewer github account: %v", err)
	}

	issueID := createTestIssue(t, testWorkspaceID, testUserID)
	t.Cleanup(func() { cleanupTestIssue(t, issueID) })
	url, secret, repoJSON := feedbackServer(t, base, issueID)
	addTestSubscriber(t, issueID, "member", target, "commenter")
	addTestSubscriber(t, issueID, "member", other, "commenter")

	link := "(mention://member/" + target + ")"
	postGitHubWebhook(t, url, secret, "pull_request_review", map[string]any{
		"action": "submitted", "pull_request": map[string]any{"number": 5}, "repository": repoJSON,
		"installation": map[string]any{"id": base},
		"review": map[string]any{"id": base + 10, "state": "changes_requested",
			"body": "Ping [[@x]" + link + "]" + link + " and [[[@all](mention://all/all)](mention://all/all)](mention://all/all)\x00 now.",
			"user": map[string]any{"id": base + 1, "login": "nia-c", "type": "User"}},
	})
	postGitHubWebhook(t, url, secret, "issue_comment", map[string]any{
		"action": "created", "repository": repoJSON, "installation": map[string]any{"id": base},
		"issue":   map[string]any{"number": 5, "pull_request": map[string]any{"url": "https://api.github.com/x"}},
		"comment": map[string]any{"id": base + 11, "body": "[@T]" + link + " see this", "user": map[string]any{"id": base + 2, "login": "river-7", "type": "User"}},
	})

	var mirrored int
	testPool.QueryRow(ctx, `SELECT count(*) FROM comment WHERE issue_id = $1 AND actor_source = 'github'`, issueID).Scan(&mirrored)
	if mirrored != 2 {
		t.Fatalf("mirrored %d comments, want 2", mirrored)
	}
	var mentions int
	testPool.QueryRow(ctx, `SELECT count(*) FROM inbox_item WHERE issue_id = $1 AND type = 'mentioned'`, issueID).Scan(&mentions)
	if mentions != 0 {
		t.Errorf("mirrored feedback created %d mention notifications, want 0", mentions)
	}
	for name, id := range map[string]string{"would-be mention target": target, "other subscriber": other} {
		items := inboxItemsForRecipient(t, queries, id)
		if len(items) != 1 || items[0].Type != "new_comment" || util.UUIDToString(items[0].IssueID) != issueID {
			t.Errorf("%s: want one new_comment for the member's review only, got %+v", name, items)
		}
	}
	if items := inboxItemsForRecipient(t, queries, reviewer); len(items) != 0 {
		t.Errorf("reviewer must not be notified of their own review, got %+v", items)
	}
}

// One PR linked to issues in two private projects, of which the reviewer
// belongs to one: the hidden issue shows the review as External and never
// subscribes the reviewer, so nothing about it reaches them.
func TestGitHubFeedback_PrivateProjectTheReviewerCannotSeeShowsExternal(t *testing.T) {
	ctx := context.Background()
	fx := workspaceFixture(t)
	base := 73000000 + time.Now().UnixNano()%1000000
	email := fmt.Sprintf("gh-private-reviewer-%d@multica.ai", time.Now().UnixNano())
	reviewer := createNotificationMember(t, email)
	t.Cleanup(func() { cleanupTestUser(t, email) })
	if _, err := testPool.Exec(ctx, `UPDATE "user" SET github_user_id = $2 WHERE id = $1`, reviewer, base+1); err != nil {
		t.Fatalf("verify reviewer github account: %v", err)
	}
	seen := fx.Project(t, "Feedback seen", testutil.Cols{"visibility": "private"})
	hidden := fx.Project(t, "Feedback hidden", testutil.Cols{"visibility": "private"})
	fx.InsertNoID(t, "project_member", testutil.Cols{"workspace_id": testWorkspaceID, "project_id": seen, "user_id": reviewer},
		"project_id = $1", seen)
	seenIssue := fx.Issue(t, "Seen", testutil.Cols{"project_id": seen})
	hiddenIssue := fx.Issue(t, "Hidden", testutil.Cols{"project_id": hidden})
	url, secret, repoJSON := feedbackServer(t, base, seenIssue, hiddenIssue)

	postGitHubWebhook(t, url, secret, "pull_request_review", map[string]any{
		"action": "submitted", "pull_request": map[string]any{"number": 5}, "repository": repoJSON,
		"installation": map[string]any{"id": base},
		"review":       map[string]any{"id": base + 10, "state": "approved", "body": "Looks good.", "user": map[string]any{"id": base + 1, "login": "nia-c", "type": "User"}},
	})

	for issueID, want := range map[string]string{seenIssue: "member", hiddenIssue: "system"} {
		var authorType string
		fx.QueryRow(t, `SELECT author_type FROM comment WHERE issue_id = $1 AND actor_source = 'github'`, issueID).Scan(&authorType)
		if authorType != want {
			t.Errorf("issue %s: author_type = %q, want %q", issueID, authorType, want)
		}
	}
	for issueID, want := range map[string]int{seenIssue: 1, hiddenIssue: 0} {
		if got := fx.Count(t, `SELECT count(*) FROM issue_subscriber WHERE issue_id = $1 AND user_id = $2`, issueID, reviewer); got != want {
			t.Errorf("issue %s: reviewer subscriptions = %d, want %d", issueID, got, want)
		}
	}
	if items := inboxItemsForRecipient(t, db.New(testPool), reviewer); len(items) != 0 {
		t.Errorf("reviewer must not be notified, got %+v", items)
	}
}
