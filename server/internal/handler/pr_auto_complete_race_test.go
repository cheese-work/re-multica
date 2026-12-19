package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// hookedTxStarter runs hook before starting a transaction, to schedule work
// inside a handler's decision→write window.
type hookedTxStarter struct {
	base txStarter
	hook func() error
}

func (h hookedTxStarter) Begin(ctx context.Context) (pgx.Tx, error) {
	if err := h.hook(); err != nil {
		return nil, err
	}
	return h.base.Begin(ctx)
}

// A PR linked between the auto-complete decision and the status write must
// keep the issue open: the write re-checks the linked PRs (MUL-7429 review).
func TestPRAutoComplete_PRLinkedDuringCompletionKeepsIssueOpen(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	secret := "pr-linked-during-completion"
	t.Setenv("GITHUB_WEBHOOK_SECRET", secret)
	const inst int64 = 8758002
	issue := prAutoCompleteTestIssue(t, "PR linked during completion", inst)
	firePRWebhook(t, secret, inst, 1, "Closes "+issue.Identifier, "", "fix/a", "opened")
	original := testHandler.TxStarter
	t.Cleanup(func() { testHandler.TxStarter = original })
	// Schedule the second webhook after the first decision but before its write.
	testHandler.TxStarter = hookedTxStarter{base: original, hook: func() error {
		testHandler.TxStarter = original
		firePRWebhook(t, secret, inst, 2, issue.Identifier, "", "fix/b", "opened")
		return nil
	}}
	firePRWebhook(t, secret, inst, 1, "Closes "+issue.Identifier, "", "fix/a", "merged")
	if n := linkedPRCountForTest(t, issue.ID); n != 2 {
		t.Fatalf("want 2 linked PRs, got %d", n)
	}
	if got := issueStatusForTest(t, issue.ID); got != "in_progress" {
		t.Fatalf("completed with linked open PR: got %s, want in_progress", got)
	}
}

// fireTimedPRWebhook delivers a pull_request event that closes identifier,
// with an explicit updated_at.
func fireTimedPRWebhook(t *testing.T, inst int64, identifier, state, timestamp string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"action":       "edited",
		"installation": map[string]any{"id": inst},
		"repository":   map[string]any{"name": "widget", "owner": map[string]any{"login": "acme"}},
		"pull_request": map[string]any{"number": 1, "html_url": "https://github.com/acme/widget/pull/1", "title": "Closes " + identifier, "state": state, "merged": state == "closed", "created_at": "2026-09-22T00:00:00Z", "updated_at": timestamp, "head": map[string]any{"ref": "fix/a"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	testHandler.handlePullRequestEvent(context.Background(), raw)
}

// GitHub can deliver an old event late. It must not roll a merged PR back to
// open, which would make a redelivered merge look new and complete an issue a
// person reopened (MUL-7429 review).
func TestPRAutoComplete_StaleGitHubEventDoesNotRecompleteReopenedIssue(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8758003
	issue := prAutoCompleteTestIssue(t, "stale GitHub event", inst)
	fireTimedPRWebhook(t, inst, issue.Identifier, "open", "2026-09-22T01:00:00Z")
	fireTimedPRWebhook(t, inst, issue.Identifier, "closed", "2026-09-22T02:00:00Z")
	if got := issueStatusForTest(t, issue.ID); got != "done" {
		t.Fatalf("initial merge got %s", got)
	}
	_, err := testHandler.Queries.UpdateIssueStatus(context.Background(), db.UpdateIssueStatusParams{ID: parseUUID(issue.ID), WorkspaceID: parseUUID(testWorkspaceID), Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	fireTimedPRWebhook(t, inst, issue.Identifier, "open", "2026-09-22T01:00:00Z")
	fireTimedPRWebhook(t, inst, issue.Identifier, "closed", "2026-09-22T02:00:00Z")
	if got := issueStatusForTest(t, issue.ID); got != "in_progress" {
		t.Fatalf("old deliveries re-completed reopened issue: got %s", got)
	}
}

// firePRWebhookAt delivers a pull_request event for acme/widget#1 on head,
// claiming identifier with a closing keyword.
func firePRWebhookAt(t *testing.T, inst int64, identifier, head, state string, merged bool, updatedAt string) {
	t.Helper()
	var mergedAt, closedAt any
	if state == "closed" {
		closedAt = updatedAt
		if merged {
			mergedAt = updatedAt
		}
	}
	raw, err := json.Marshal(map[string]any{
		"action":       "edited",
		"installation": map[string]any{"id": inst},
		"repository":   map[string]any{"name": "widget", "owner": map[string]any{"login": "acme"}},
		"pull_request": map[string]any{
			"number": 1, "html_url": "https://github.com/acme/widget/pull/1", "title": "Closes " + identifier,
			"state": state, "draft": false, "merged": merged, "merged_at": mergedAt, "closed_at": closedAt,
			"created_at": "2026-09-25T00:00:00Z", "updated_at": updatedAt,
			"head": map[string]any{"ref": "fix/a", "sha": head},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	testHandler.handlePullRequestEvent(context.Background(), raw)
}

// The merge webhook never arrives: one refresh of the snapshot pipeline that
// handler.New wires up (newPRRefresh) heals the PR row and completes the
// linked issue. The
// same PR mirrored into a workspace with GitHub features off heals its row but
// leaves that workspace's issue alone. After a person reopens the issue, the
// late merge webhook sees the stored merge and does not complete it again.
func TestPRAutoComplete_SnapshotRefreshHealsMissedMergeWebhook(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	ctx := context.Background()
	const inst int64 = 8758005
	const head = "5afe0000000000000000000000000000000000a1"
	issue := prAutoCompleteTestIssue(t, "snapshot healed merge", inst)
	firePRWebhookAt(t, inst, issue.Identifier, head, "open", false, "2026-09-25T01:00:00Z")
	if n := linkedPRCountForTest(t, issue.ID); n != 1 {
		t.Fatalf("want 1 linked PR, got %d", n)
	}
	pr, err := testHandler.Queries.GetGitHubPullRequest(ctx, db.GetGitHubPullRequestParams{
		WorkspaceID: parseUUID(testWorkspaceID), RepoOwner: "acme", RepoName: "widget", PrNumber: 1,
	})
	if err != nil || pr.HeadSha != head {
		t.Fatalf("mirrored PR head=%q err=%v", pr.HeadSha, err)
	}

	// The same installation address mirrored into a second workspace with
	// GitHub features off, its own issue linked.
	var otherWS, otherIssue string
	if err := testPool.QueryRow(ctx, `INSERT INTO workspace (name, slug, description, issue_prefix, settings)
		VALUES ('heal other', $1, 'heal other', 'HEO', '{"github_enabled": false}') RETURNING id`,
		fmt.Sprintf("heal-other-%d", time.Now().UnixNano())).Scan(&otherWS); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testPool.Exec(context.Background(), `DELETE FROM workspace WHERE id = $1`, otherWS) })
	if err := testPool.QueryRow(ctx, `INSERT INTO issue (workspace_id, title, status, creator_type, creator_id)
		VALUES ($1, 'heal other issue', 'in_progress', 'agent', gen_random_uuid()) RETURNING id`, otherWS).Scan(&otherIssue); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testPool.Exec(context.Background(), `DELETE FROM issue WHERE id = $1`, otherIssue) })
	otherPR, err := testHandler.Queries.UpsertGitHubPullRequest(ctx, db.UpsertGitHubPullRequestParams{
		WorkspaceID:    parseUUID(otherWS),
		InstallationID: inst,
		RepoOwner:      "acme",
		RepoName:       "widget",
		PrNumber:       1,
		Title:          "other",
		State:          "open",
		HtmlUrl:        "https://github.com/acme/widget/pull/1",
		HeadSha:        head,
		PrCreatedAt:    pr.PrCreatedAt,
		PrUpdatedAt:    pr.PrUpdatedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		testPool.Exec(bg, `DELETE FROM issue_pull_request WHERE pull_request_id = $1`, otherPR.ID)
		testPool.Exec(bg, `DELETE FROM github_pull_request_check_run WHERE pr_id = $1`, otherPR.ID)
		testPool.Exec(bg, `DELETE FROM github_pull_request WHERE id = $1`, otherPR.ID)
		testPool.Exec(bg, `DELETE FROM github_pull_request_check_run WHERE pr_id = $1`, pr.ID)
	})
	if _, err := testPool.Exec(ctx, `INSERT INTO issue_pull_request (issue_id, pull_request_id) VALUES ($1, $2)`, otherIssue, otherPR.ID); err != nil {
		t.Fatal(err)
	}

	// GitHub reports the PR merged on the same head.
	fixture, _ := newGitHubFixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == fmt.Sprintf("/app/installations/%d/access_tokens", inst):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"ghs_test","permissions":{"pull_requests":"read","checks":"read","statuses":"read"}}`)
		case r.URL.Path == "/repos/acme/widget/pulls/1":
			fmt.Fprintf(w, `{"head":{"sha":%q},"mergeable":null,"mergeable_state":"unknown","state":"closed","draft":false,"merged":true,"merged_at":"2026-09-25T02:00:00Z","closed_at":"2026-09-25T02:00:00Z","updated_at":"2026-09-25T02:00:01Z"}`, head)
		case r.URL.Path == "/repos/acme/widget/commits/"+head+"/check-runs":
			fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
		case r.URL.Path == "/repos/acme/widget/commits/"+head+"/status":
			fmt.Fprint(w, `{"total_count":0,"statuses":[]}`)
		default:
			if strings.HasPrefix(r.URL.Path, "/repos/acme/widget/") {
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			}
			http.NotFound(w, r)
		}
	})
	// The client is handed the fixture transport directly: swapping
	// http.DefaultTransport would race with goroutines other tests leave
	// running.
	_, key := generateTestRSAKeyPEM(t)
	h := New(testHandler.Queries, testPool, testHandler.Hub, testHandler.Bus, testHandler.EmailService,
		nil, nil, analytics.NoopClient{}, Config{})
	h.PRRefresh = h.newPRRefresh(ghsnapshot.NewClient("424242", key, "https://api.github.com", fixture))
	if !h.PRRefresh.Enabled() {
		t.Fatal("snapshot pipeline not enabled")
	}
	h.PRRefresh.Start(t.Context())

	fetchedAt := func(id pgtype.UUID) (string, time.Time) {
		t.Helper()
		row, err := testHandler.Queries.GetGitHubPullRequestByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return row.State, row.SnapshotFetchedAt.Time
	}
	// waitRefreshed waits until both rows hold a snapshot fetched after since.
	// The refresh writes the rows and runs their callbacks in one pass, and a
	// second pass starts only after the first returns.
	waitRefreshed := func(since time.Time) {
		t.Helper()
		deadline := time.Now().Add(time.Minute)
		for {
			_, a := fetchedAt(pr.ID)
			_, b := fetchedAt(otherPR.ID)
			if a.After(since) && b.After(since) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("snapshot refresh did not land: fetched %v / %v", a, b)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	start := time.Now().Add(-time.Second)
	h.PRRefresh.Enqueue(inst, "acme", "widget", 1)
	waitRefreshed(start)
	// A second pass proves the first, callbacks included, has finished.
	_, first := fetchedAt(otherPR.ID)
	h.PRRefresh.Enqueue(inst, "acme", "widget", 1)
	waitRefreshed(first)

	healed, err := testHandler.Queries.GetGitHubPullRequestByID(ctx, pr.ID)
	if err != nil {
		t.Fatal(err)
	}
	if healed.State != "merged" || !healed.MergedAt.Valid || !healed.MergedAt.Time.Equal(time.Date(2026, 9, 25, 2, 0, 0, 0, time.UTC)) {
		t.Fatalf("healed PR state=%q merged_at=%v", healed.State, healed.MergedAt)
	}
	if got := issueStatusForTest(t, issue.ID); got != "done" {
		t.Fatalf("healed merge: issue %s, want done", got)
	}
	if state, _ := fetchedAt(otherPR.ID); state != "merged" {
		t.Fatalf("other workspace PR state=%q, want merged", state)
	}
	if got := issueStatusForTest(t, otherIssue); got != "in_progress" {
		t.Fatalf("GitHub-disabled workspace issue %s, want in_progress", got)
	}

	if _, err := testHandler.Queries.UpdateIssueStatus(ctx, db.UpdateIssueStatusParams{ID: parseUUID(issue.ID), WorkspaceID: parseUUID(testWorkspaceID), Status: "in_progress"}); err != nil {
		t.Fatal(err)
	}
	firePRWebhookAt(t, inst, issue.Identifier, head, "closed", true, "2026-09-25T02:00:01Z")
	if got := issueStatusForTest(t, issue.ID); got != "in_progress" {
		t.Fatalf("late merge webhook re-completed the reopened issue: got %s", got)
	}
}
