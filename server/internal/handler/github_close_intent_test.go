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
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// RC-227: with GitHub on and automatic linking off, a PR edit keeps the close
// guard in step with the PR text on the links the PR already has, without
// adding or dropping a link. These tests drive real webhook deliveries with
// fixed GitHub timestamps and, where they race, a deterministic interleaving.

var errInjected = errors.New("injected statement failure")

// intentHook sees every statement a hooked handler runs, by sqlc query name. A
// non-nil error fails that statement the way PostgreSQL would.
type intentHook func(name string, args []any) error

var intentSQLName = regexp.MustCompile(`-- name: (\w+) `)

func intentStmtName(sql string) string {
	if m := intentSQLName.FindStringSubmatch(sql); m != nil {
		return m[1]
	}
	return ""
}

type intentDBTX struct {
	db.DBTX
	hook intentHook
}

func (d intentDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := d.hook(intentStmtName(sql), args); err != nil {
		// A real failed statement aborts the surrounding transaction.
		_, _ = d.DBTX.Exec(ctx, "SELECT 1/0")
		return pgconn.CommandTag{}, err
	}
	return d.DBTX.Exec(ctx, sql, args...)
}

func (d intentDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := d.hook(intentStmtName(sql), args); err != nil {
		return nil, err
	}
	return d.DBTX.Query(ctx, sql, args...)
}

type intentErrRow struct{ err error }

func (r intentErrRow) Scan(...any) error { return r.err }

func (d intentDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := d.hook(intentStmtName(sql), args); err != nil {
		return intentErrRow{err}
	}
	return d.DBTX.QueryRow(ctx, sql, args...)
}

// intentTx routes a transaction's statements, and its savepoints', through
// the hook.
type intentTx struct {
	pgx.Tx
	hook intentHook
}

func (t intentTx) Begin(ctx context.Context) (pgx.Tx, error) {
	inner, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return intentTx{Tx: inner, hook: t.hook}, nil
}

func (t intentTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return intentDBTX{DBTX: t.Tx, hook: t.hook}.Exec(ctx, sql, args...)
}

func (t intentTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return intentDBTX{DBTX: t.Tx, hook: t.hook}.Query(ctx, sql, args...)
}

func (t intentTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return intentDBTX{DBTX: t.Tx, hook: t.hook}.QueryRow(ctx, sql, args...)
}

type intentTxStarter struct {
	base txStarter
	hook intentHook
}

func (s intentTxStarter) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.base.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return intentTx{Tx: tx, hook: s.hook}, nil
}

// intentHandler is the test handler with every statement passing through hook.
func intentHandler(hook intentHook) *Handler {
	h := *testHandler
	h.Queries = db.New(intentDBTX{DBTX: testPool, hook: hook})
	h.TxStarter = intentTxStarter{base: testHandler.TxStarter, hook: hook}
	return &h
}

// closingNumbersArg returns the closing issue numbers a refresh statement was
// given, and whether it is the refresh.
func closingNumbersArg(name string, args []any) ([]int32, bool) {
	if name != "RefreshGitHubPullRequestCloseIntent" {
		return nil, false
	}
	for _, a := range args {
		if n, ok := a.([]int32); ok {
			return n, true
		}
	}
	return nil, true
}

// ghPR is one pull_request delivery with an explicit GitHub updated_at.
type ghPR struct {
	number      int32
	title, body string
	state       string // open, merged
	at          time.Time
}

func ghPRPayload(inst int64, pr ghPR) []byte {
	at := pr.at.UTC().Format(time.RFC3339)
	action, ghState, merged := "edited", "open", pr.state == "merged"
	var mergedAt, closedAt any
	if merged {
		action, ghState, mergedAt, closedAt = "closed", "closed", at, at
	}
	raw, _ := json.Marshal(map[string]any{
		"action": action,
		"pull_request": map[string]any{
			"number": pr.number, "html_url": fmt.Sprintf("https://github.com/acme/widget/pull/%d", pr.number),
			"title": pr.title, "body": pr.body, "state": ghState, "draft": false, "merged": merged,
			"merged_at": mergedAt, "closed_at": closedAt, "created_at": "2026-12-01T00:00:00Z", "updated_at": at,
			"head": map[string]any{"ref": fmt.Sprintf("fix/%d", pr.number)}, "base": map[string]any{"ref": "main"},
			"user": map[string]any{"login": "octocat"},
		},
		"repository":   map[string]any{"name": "widget", "owner": map[string]any{"login": "acme"}},
		"installation": map[string]any{"id": inst},
	})
	return raw
}

// sendGitHubPR delivers pr through h and returns the HTTP status. Safe to call
// from a goroutine.
func sendGitHubPR(h *Handler, inst int64, pr ghPR) int {
	raw := ghPRPayload(inst, pr)
	mac := hmac.New(sha256.New, []byte(closeGuardSecret))
	mac.Write(raw)
	req := httptest.NewRequest("POST", "/api/webhooks/github", bytes.NewReader(raw))
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	w := httptest.NewRecorder()
	h.HandleGitHubWebhook(w, req)
	return w.Code
}

func deliverGitHubPR(t *testing.T, h *Handler, inst int64, pr ghPR) {
	t.Helper()
	if code := sendGitHubPR(h, inst, pr); code != http.StatusAccepted {
		t.Fatalf("deliver #%d %q: status %d", pr.number, pr.title, code)
	}
}

// autoLinkOffForTest turns automatic linking off for the test workspace and
// restores its settings afterwards.
func autoLinkOffForTest(t *testing.T) {
	t.Helper()
	var previous []byte
	dbfx.QueryRow(t, `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&previous)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings = $1 WHERE id = $2`, previous, testWorkspaceID)
	})
	dbfx.Exec(t, `UPDATE workspace SET settings = COALESCE(settings, '{}'::jsonb) || '{"github_auto_link_prs_enabled": false}'::jsonb WHERE id = $1`, testWorkspaceID)
}

func closeIntentForTest(t *testing.T, issueID string, number int32) bool {
	t.Helper()
	var intent bool
	dbfx.QueryRow(t, `SELECT ipr.close_intent FROM issue_pull_request ipr
		JOIN github_pull_request pr ON pr.id = ipr.pull_request_id
		WHERE ipr.issue_id = $1 AND pr.pr_number = $2`, issueID, number).Scan(&intent)
	return intent
}

func mirrorForTest(t *testing.T, number int32) (title, state string) {
	t.Helper()
	dbfx.QueryRow(t, `SELECT title, state FROM github_pull_request WHERE workspace_id = $1 AND pr_number = $2`,
		testWorkspaceID, number).Scan(&title, &state)
	return title, state
}

// wantDone checks the close guard's answer: refused naming blockers, or 200.
// A successful move is put back so the next step starts from in_progress.
func wantDone(t *testing.T, issueID string, blockers ...int32) {
	t.Helper()
	w := setStatusAs(t, testUserID, issueID, "done")
	if len(blockers) > 0 {
		wantCloseRefused(t, w, blockers...)
		return
	}
	wantStatus(t, w, http.StatusOK)
	wantStatus(t, setStatusAs(t, testUserID, issueID, "in_progress"), http.StatusOK)
}

// linkedIssueForTest creates an in-progress issue linked to open PR #number,
// whose title names it, while automatic linking is still on. Base is the
// GitHub updated_at the link was made at.
func linkedIssueForTest(t *testing.T, title string, inst int64, number int32, base time.Time) IssueResponse {
	t.Helper()
	t.Setenv("GITHUB_WEBHOOK_SECRET", closeGuardSecret)
	issue := prAutoCompleteTestIssue(t, title, inst)
	deliverGitHubPR(t, testHandler, inst, ghPR{number: number, title: issue.Identifier + " login fix", state: "open", at: base})
	if n := linkedPRCountForTest(t, issue.ID); n != 1 {
		t.Fatalf("seed link: want 1 linked PR, got %d", n)
	}
	return issue
}

// pausedRefresh pauses the first refresh until release, then fails it when
// fail is set. Every later statement runs normally.
type pausedRefresh struct {
	fail    bool
	calls   atomic.Int32
	paused  chan struct{}
	release chan struct{}
}

func newPausedRefresh(fail bool) *pausedRefresh {
	return &pausedRefresh{fail: fail, paused: make(chan struct{}), release: make(chan struct{})}
}

func (p *pausedRefresh) hook(name string, args []any) error {
	if _, ok := closingNumbersArg(name, args); !ok || p.calls.Add(1) != 1 {
		return nil
	}
	close(p.paused)
	<-p.release
	if p.fail {
		return errInjected
	}
	return nil
}

// race runs first until its refresh pauses while it holds the PR row, starts
// second, waits until second blocks on that row lock, then releases first.
// No wall-clock deadline: a delivery that finishes without reaching its step
// fails the test instead.
func race(t *testing.T, h *Handler, p *pausedRefresh, inst int64, first, second ghPR) {
	t.Helper()
	codes := make([]int, 2)
	done := []chan struct{}{make(chan struct{}), make(chan struct{})}
	go func() { defer close(done[0]); codes[0] = sendGitHubPR(h, inst, first) }()
	select {
	case <-p.paused:
	case <-done[0]:
		t.Fatal("the delivery never refreshed close intent inside its PR write")
	}
	go func() { defer close(done[1]); codes[1] = sendGitHubPR(h, inst, second) }()
	for waiting := false; !waiting; {
		select {
		case <-done[1]:
			close(p.release)
			<-done[0]
			t.Fatal("the second delivery never waited on the PR row lock")
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-time.After(5 * time.Millisecond):
		}
		var n int
		dbfx.QueryRow(t, `SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND (query LIKE '%name: UpsertGitHubPullRequest %'
				OR query LIKE '%name: LockGitHubPullRequest %')`).Scan(&n)
		waiting = n > 0
	}
	close(p.release)
	<-done[0]
	<-done[1]
	for i, code := range codes {
		if code != http.StatusAccepted {
			t.Fatalf("delivery %d: status %d", i, code)
		}
	}
}

// Both edit directions, in the title and in the body, on existing links only.
// Main leaves the intent from the last automatic pass, so the closing edit does
// not block Done and the removal does not clear the blocker.
func TestCloseIntent_AutoLinkOffEditsFollowText(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8822701
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	issue := linkedIssueForTest(t, "intent follows text", inst, 1, base)
	other := prAutoCompleteTestIssue(t, "never linked", 0)
	deliverGitHubPR(t, testHandler, inst, ghPR{number: 2, title: "Fix filters", body: "Fixes " + issue.Identifier, state: "open", at: base})
	autoLinkOffForTest(t)
	ref := issue.Identifier + " login fix"

	steps := []struct {
		name     string
		pr       ghPR
		blockers []int32
	}{
		{"title adds closing", ghPR{number: 1, title: "Closes " + issue.Identifier + " and " + other.Identifier, state: "open"}, []int32{1, 2}},
		{"body removes closing", ghPR{number: 2, title: "Fix filters", body: "Related to " + issue.Identifier, state: "open"}, []int32{1}},
		{"title removes closing", ghPR{number: 1, title: ref, state: "open"}, nil},
		{"body adds closing", ghPR{number: 2, title: "Fix filters", body: "Resolves " + issue.Identifier, state: "open"}, []int32{2}},
	}
	for i, s := range steps {
		s.pr.at = base.Add(time.Duration(i+1) * time.Second)
		deliverGitHubPR(t, testHandler, inst, s.pr)
		wantDone(t, issue.ID, s.blockers...)
		if n := linkedPRCountForTest(t, issue.ID); n != 2 {
			t.Fatalf("%s: issue has %d linked PRs, want 2", s.name, n)
		}
	}
	if n := linkedPRCountForTest(t, other.ID); n != 0 {
		t.Fatalf("a closing reference linked a new issue with auto-link off: %d links", n)
	}
}

// One second apart the newer edit wins and an older delivery changes nothing.
// An identical retry repeats the same answer. A genuine removal clears it.
func TestCloseIntent_AutoLinkOffStaleRetryAndRemoval(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8822702
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	issue := linkedIssueForTest(t, "intent stale and retry", inst, 1, base)
	autoLinkOffForTest(t)
	closing := ghPR{number: 1, title: "Closes " + issue.Identifier, state: "open", at: base.Add(2 * time.Second)}
	removal := ghPR{number: 1, title: issue.Identifier + " login fix", state: "open", at: base.Add(time.Second)}

	deliverGitHubPR(t, testHandler, inst, closing)
	wantDone(t, issue.ID, 1)
	deliverGitHubPR(t, testHandler, inst, removal) // one second older: stale
	if title, _ := mirrorForTest(t, 1); title != closing.title {
		t.Fatalf("stale delivery rewrote the mirror to %q", title)
	}
	wantDone(t, issue.ID, 1)
	deliverGitHubPR(t, testHandler, inst, closing) // identical retry
	wantDone(t, issue.ID, 1)

	removal.at = base.Add(3 * time.Second)
	deliverGitHubPR(t, testHandler, inst, removal)
	wantDone(t, issue.ID)
	if n := linkedPRCountForTest(t, issue.ID); n != 1 {
		t.Fatalf("removal changed membership: %d links", n)
	}
}

// GitHub off: the mirror still updates, but intent is left alone.
func TestCloseIntent_GitHubOffLeavesIntent(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8822703
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	issue := linkedIssueForTest(t, "intent github off", inst, 1, base)
	autoLinkOffForTest(t)
	dbfx.Exec(t, `UPDATE workspace SET settings = settings || '{"github_enabled": false}'::jsonb WHERE id = $1`, testWorkspaceID)

	deliverGitHubPR(t, testHandler, inst, ghPR{number: 1, title: "Closes " + issue.Identifier, state: "open", at: base.Add(time.Second)})
	if closeIntentForTest(t, issue.ID, 1) {
		t.Fatal("GitHub off still refreshed close intent")
	}
	if title, _ := mirrorForTest(t, 1); title != "Closes "+issue.Identifier {
		t.Fatalf("mirror title = %q", title)
	}
}

// A refresh that fails is rolled back alone: the PR row is written exactly
// once, a confirmed closing reference still blocks, and an unresolved one keeps
// its intent until a retry succeeds. The stored text never claims a closing
// reference that does not block: when even the closing update fails, or the
// workspace cannot be read twice, the delivery is not committed.
func TestCloseIntent_AutoLinkOffFailedRefreshWritesOnce(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8822704
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	issue := linkedIssueForTest(t, "intent failed refresh", inst, 1, base)
	autoLinkOffForTest(t)

	var upserts, refreshes atomic.Int32
	var failRefreshes, failWorkspace atomic.Int32
	h := intentHandler(func(name string, args []any) error {
		switch name {
		case "UpsertGitHubPullRequest":
			upserts.Add(1)
		case "GetWorkspace":
			if failWorkspace.Add(-1) >= 0 {
				return errInjected
			}
		}
		if _, ok := closingNumbersArg(name, args); ok {
			refreshes.Add(1)
			if failRefreshes.Add(-1) >= 0 {
				return errInjected
			}
		}
		return nil
	})
	send := func(pr ghPR, failRefresh, failWS int32) {
		t.Helper()
		upserts.Store(0)
		refreshes.Store(0)
		failRefreshes.Store(failRefresh)
		failWorkspace.Store(failWS)
		deliverGitHubPR(t, h, inst, pr)
	}
	deliver := func(pr ghPR, failRefresh, failWS int32) {
		t.Helper()
		send(pr, failRefresh, failWS)
		if title, _ := mirrorForTest(t, 1); title != pr.title {
			t.Fatalf("mirror title = %q, want %q", title, pr.title)
		}
		if n := upserts.Load(); n != 1 {
			t.Fatalf("PR row written %d times, want once", n)
		}
	}
	closing := ghPR{number: 1, title: "Closes " + issue.Identifier, state: "open", at: base.Add(time.Second)}
	removal := ghPR{number: 1, title: issue.Identifier + " login fix", state: "open", at: base.Add(2 * time.Second)}

	// The full refresh fails; the confirmed closing reference still blocks.
	deliver(closing, 1, 0)
	if refreshes.Load() != 2 {
		t.Fatalf("want the failed refresh and its fallback, got %d refreshes", refreshes.Load())
	}
	wantDone(t, issue.ID, 1)

	// Every refresh fails: the removal is unresolved, so the blocker stays.
	deliver(removal, 2, 0)
	wantDone(t, issue.ID, 1)
	removal.at = removal.at.Add(time.Second)
	deliver(removal, 0, 0) // retry
	wantDone(t, issue.ID)

	// A closing reference restored a second after its removal: the first
	// workspace read fails and is retried before the write, so Done is refused.
	closing.at = removal.at.Add(time.Second)
	deliver(closing, 0, 1)
	wantDone(t, issue.ID, 1)

	// Both workspace reads fail: the removal is not committed and the blocker
	// stays with the closing text it belongs to.
	removal.at = closing.at.Add(time.Second)
	send(removal, 0, 2)
	if title, _ := mirrorForTest(t, 1); title != closing.title || upserts.Load() != 0 {
		t.Fatalf("delivery without a workspace wrote %q (%d upserts)", title, upserts.Load())
	}
	wantDone(t, issue.ID, 1)
	deliver(removal, 0, 0)
	wantDone(t, issue.ID)

	// Both refresh statements fail on a restored closing edit: it is not
	// committed, so the mirror keeps the text the intent belongs to.
	closing.at = removal.at.Add(time.Second)
	send(closing, 2, 0)
	if title, _ := mirrorForTest(t, 1); title != removal.title || closeIntentForTest(t, issue.ID, 1) {
		t.Fatalf("mirror says %q with close intent %v after both refreshes failed", title, closeIntentForTest(t, issue.ID, 1))
	}
	deliver(closing, 0, 0) // retry
	wantDone(t, issue.ID, 1)
}

// A removal and a restored closing reference in the same second cannot be
// ordered at GitHub's one-second resolution. A delivery that ties the stored
// row only raises intent, so replaying the removal keeps the restored blocker;
// a genuine removal a second later still clears it. Title and body.
func TestCloseIntent_SameSecondReplayKeepsRestoredBlocker(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for i, inBody := range []bool{false, true} {
		name := map[bool]string{false: "title", true: "body"}[inBody]
		t.Run(name, func(t *testing.T) {
			inst := int64(8822730 + i)
			issue := linkedIssueForTest(t, "intent replay "+name, inst, 1, base)
			autoLinkOffForTest(t)
			closing := ghPR{number: 1, title: "Closes " + issue.Identifier, state: "open"}
			removal := ghPR{number: 1, title: issue.Identifier + " login fix", state: "open"}
			if inBody {
				closing = ghPR{number: 1, title: issue.Identifier + " login fix", body: "Fixes " + issue.Identifier, state: "open"}
				removal.body = "Related to " + issue.Identifier
			}
			at := func(c ghPR, d time.Duration) ghPR { c.at = base.Add(d); return c }

			deliverGitHubPR(t, testHandler, inst, at(closing, time.Second))
			deliverGitHubPR(t, testHandler, inst, at(removal, 2*time.Second))
			deliverGitHubPR(t, testHandler, inst, at(closing, 2*time.Second))
			wantDone(t, issue.ID, 1)
			deliverGitHubPR(t, testHandler, inst, at(removal, 2*time.Second)) // replay
			wantDone(t, issue.ID, 1)
			deliverGitHubPR(t, testHandler, inst, at(removal, 3*time.Second)) // genuine removal
			wantDone(t, issue.ID)
			if n := linkedPRCountForTest(t, issue.ID); n != 1 {
				t.Fatalf("replay changed membership: %d links", n)
			}
		})
	}
}

// With a policy read failed, intent is only ever raised: confirmed closing
// references block and nothing is cleared.
func TestCloseIntent_IndeterminatePolicyOnlyBlocks(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8822705
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	issue := linkedIssueForTest(t, "intent indeterminate", inst, 1, base)
	autoLinkOffForTest(t)
	mirror := func(title string, at time.Time) {
		t.Helper()
		var p ghPullRequestPayload
		if err := json.Unmarshal(ghPRPayload(inst, ghPR{number: 1, title: title, state: "open", at: at}), &p); err != nil {
			t.Fatal(err)
		}
		testHandler.mirrorPullRequestForWorkspace(context.Background(), parseUUID(testWorkspaceID), inst, &p, prLinkPolicy{indeterminate: true})
	}
	mirror("Closes "+issue.Identifier, base.Add(time.Second))
	wantDone(t, issue.ID, 1)
	mirror(issue.Identifier+" login fix", base.Add(2*time.Second))
	wantDone(t, issue.ID, 1)
}

// A failed open edit holds the PR row while a merge from the same second
// waits. The merge still wins: the mirror stays merged, and a redelivered merge
// after the issue was reopened keeps its status, wakeup and queued run.
func TestCloseIntent_FailedEditRefreshKeepsCompetingMerge(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	const inst int64 = 8822706
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	issue := linkedIssueForTest(t, "intent merge race", inst, 1, base)
	autoLinkOffForTest(t)
	at := base.Add(time.Second)
	edit := ghPR{number: 1, title: "Closes " + issue.Identifier, state: "open", at: at}
	merge := ghPR{number: 1, title: "Closes " + issue.Identifier, state: "merged", at: at}

	p := newPausedRefresh(true)
	race(t, intentHandler(p.hook), p, inst, edit, merge)
	if _, state := mirrorForTest(t, 1); state != "merged" {
		t.Fatalf("mirror state = %s after the failed edit, want merged", state)
	}
	if got := issueStatusForTest(t, issue.ID); got != "done" {
		t.Fatalf("merge left the issue %s, want done", got)
	}

	wantStatus(t, setStatusAs(t, testUserID, issue.ID, "in_progress"), http.StatusOK)
	wakeupID, taskID := liveWakeupForTest(t, issue.ID)
	deliverGitHubPR(t, testHandler, inst, merge)
	if _, state := mirrorForTest(t, 1); state != "merged" {
		t.Fatalf("mirror state = %s after redelivery", state)
	}
	if got := issueStatusForTest(t, issue.ID); got != "in_progress" {
		t.Fatalf("redelivered merge moved the reopened issue to %s", got)
	}
	wantWakeupLiveForTest(t, wakeupID, taskID)
}

// Two edits in the same second, one of them a closing edit whose first refresh
// statement fails, in the title and the body, in both orders. The second waits
// for the first's row lock and ties its timestamp, so it can only raise intent.
// Either way the stored text never claims a closing reference that does not
// block, and a genuine removal a second later clears it.
func TestCloseIntent_FailedClosingEditRacesRemoval(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for i, tc := range []struct {
		name         string
		inBody       bool
		closingFirst bool
	}{
		{"title closing then removal", false, true},
		{"title removal then closing", false, false},
		{"body closing then removal", true, true},
		{"body removal then closing", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := int64(8822710 + i)
			issue := linkedIssueForTest(t, "intent race "+tc.name, inst, 1, base)
			autoLinkOffForTest(t)
			at := base.Add(time.Second)
			closing := ghPR{number: 1, title: "Closes " + issue.Identifier, state: "open", at: at}
			removal := ghPR{number: 1, title: issue.Identifier + " login fix v2", state: "open", at: at}
			if tc.inBody {
				closing = ghPR{number: 1, title: issue.Identifier + " login fix v3", body: "Fixes " + issue.Identifier, state: "open", at: at}
				removal.body = "Related to " + issue.Identifier
			}
			// The closing edit's full refresh fails, wherever it runs.
			var failed atomic.Bool
			p := newPausedRefresh(false)
			h := intentHandler(func(name string, args []any) error {
				if err := p.hook(name, args); err != nil {
					return err
				}
				if nums, ok := closingNumbersArg(name, args); ok && len(nums) > 0 && failed.CompareAndSwap(false, true) {
					return errInjected
				}
				return nil
			})
			first, second := closing, removal
			if !tc.closingFirst {
				first, second = removal, closing
			}
			race(t, h, p, inst, first, second)
			if !failed.Load() {
				t.Fatal("the closing edit's refresh never failed")
			}

			// Closing first: its fallback raised intent and the tied removal
			// cannot clear it. Removal first: the tied closing edit could not
			// raise intent, so it was not committed.
			if title, _ := mirrorForTest(t, 1); title != removal.title {
				t.Fatalf("mirror title = %q, want %q", title, removal.title)
			}
			if tc.closingFirst {
				wantDone(t, issue.ID, 1)
			} else {
				wantDone(t, issue.ID)
			}
			// An identical retry of the second delivery blocks either way.
			deliverGitHubPR(t, testHandler, inst, second)
			if title, _ := mirrorForTest(t, 1); title != second.title {
				t.Fatalf("retry: mirror title = %q, want %q", title, second.title)
			}
			wantDone(t, issue.ID, 1)
			removal.at = at.Add(time.Second)
			deliverGitHubPR(t, testHandler, inst, removal)
			wantDone(t, issue.ID)
			if n := linkedPRCountForTest(t, issue.ID); n != 1 {
				t.Fatalf("race changed membership: %d links", n)
			}
		})
	}
}

func liveWakeupForTest(t *testing.T, issueID string) (wakeupID, taskID string) {
	t.Helper()
	ctx := context.Background()
	agent := dbfx.Agent(t, "intent wake "+issueID[:8], testRuntimeID)
	dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issueID)
	dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", issueID)
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	w, err := svc.Create(ctx, parseUUID(issueID), parseUUID(testUserID), pgtype.UUID{}, service.WakeupInput{AgentID: agent, Kind: "at", AfterSeconds: 600, Instruction: "check"})
	if err != nil {
		t.Fatal(err)
	}
	task := dbfx.Task(t, agent, map[string]any{"issue_id": issueID, "runtime_id": testRuntimeID, "context": `{"wakeup_id":"` + uuidToString(w.ID) + `"}`})
	return uuidToString(w.ID), task
}

func wantWakeupLiveForTest(t *testing.T, wakeupID, taskID string) {
	t.Helper()
	if n := dbfx.Count(t, "SELECT count(*) FROM issue_wakeup WHERE id=$1 AND enabled", wakeupID); n != 1 {
		t.Fatal("the reopened issue lost its wakeup")
	}
	var status string
	dbfx.QueryRow(t, "SELECT status FROM agent_task_queue WHERE id=$1", taskID).Scan(&status)
	if status != "queued" {
		t.Fatalf("queued run is %s", status)
	}
}

// Main parity (RC-218 final case), GitHub and Forgejo, automatic linking on:
// A and B are linked, an open edit removes A while B's lookup or exclusion read
// fails, then B alone merges twice. A stays unlinked with its status, wakeup
// and queued run; B completes. This change must not alter it.
func TestCloseIntent_RemovedIssueSurvivesMergeAfterFailedRead(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	for _, provider := range []string{"github", "forgejo"} {
		for _, read := range []string{"GetIssueByNumber", "IsPullRequestExcludedFromIssue"} {
			t.Run(provider+" "+read, func(t *testing.T) {
				removedIssueParity(t, provider, read)
			})
		}
	}
}

func removedIssueParity(t *testing.T, provider, read string) {
	t.Helper()
	ctx := context.Background()
	t.Setenv("GITHUB_WEBHOOK_SECRET", closeGuardSecret)
	var a, b IssueResponse
	var connID string
	const inst int64 = 8822720
	if provider == "github" {
		a = prAutoCompleteTestIssue(t, "parity A", inst)
		b = prAutoCompleteTestIssue(t, "parity B", 0)
	} else {
		connID = seedVCSConnection(t, ctx, withVCSBox(t), "forgejo", "https://forgejo.parity.test")
		a, b = newVCSIssue(t, "parity A"), newVCSIssue(t, "parity B")
		t.Cleanup(func() { cleanupVCS(ctx, a.ID); cleanupVCS(ctx, b.ID) })
	}
	var bNumber int32
	dbfx.QueryRow(t, `SELECT number FROM issue WHERE id = $1`, b.ID).Scan(&bNumber)

	var failB atomic.Bool
	var injected atomic.Int32
	h := intentHandler(func(name string, args []any) error {
		if !failB.Load() || name != read {
			return nil
		}
		for _, arg := range args {
			if arg == bNumber || arg == parseUUID(b.ID) {
				injected.Add(1)
				return errInjected
			}
		}
		return nil
	})
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	send := func(title, state string, at time.Time) {
		t.Helper()
		if provider == "github" {
			deliverGitHubPR(t, h, inst, ghPR{number: 5, title: title, state: state, at: at})
			return
		}
		ts := at.UTC().Format(time.RFC3339)
		pr := map[string]any{
			"number": 5, "html_url": "https://forgejo.parity.test/acme/widget/pulls/5",
			"title": title, "body": "", "state": "open", "merged": false,
			"created_at": "2026-12-01T00:00:00Z", "updated_at": ts,
			"head": map[string]any{"ref": "fix/parity", "sha": "p5"}, "user": map[string]any{"username": "octo"},
		}
		action := "edited"
		if state == "merged" {
			action, pr["state"], pr["merged"], pr["merged_at"], pr["closed_at"] = "closed", "closed", true, ts, ts
		}
		raw, _ := json.Marshal(map[string]any{"action": action, "pull_request": pr,
			"repository": map[string]any{"name": "widget", "owner": map[string]any{"username": "acme"}}})
		w := httptest.NewRecorder()
		h.HandleVCSWebhook(w, vcsWebhookReq(connID, map[string]string{"X-Gitea-Event": "pull_request", "X-Gitea-Signature": giteaSig(raw)}, raw))
		wantStatus(t, w, http.StatusAccepted)
	}
	links := func(issueID string) int {
		return dbfx.Count(t, `SELECT (SELECT count(*) FROM issue_pull_request WHERE issue_id = $1)
			+ (SELECT count(*) FROM issue_vcs_pull_request WHERE issue_id = $1)`, issueID)
	}

	send(a.Identifier+" "+b.Identifier+" login fix", "open", base)
	if links(a.ID) != 1 || links(b.ID) != 1 {
		t.Fatalf("seed: A has %d links, B has %d", links(a.ID), links(b.ID))
	}
	wakeupID, taskID := liveWakeupForTest(t, a.ID)

	failB.Store(true)
	send(b.Identifier+" login fix", "open", base.Add(time.Second))
	failB.Store(false)
	if injected.Load() == 0 {
		t.Fatalf("B's %s never failed", read)
	}
	send(b.Identifier+" login fix", "merged", base.Add(2*time.Second))
	send(b.Identifier+" login fix", "merged", base.Add(2*time.Second))

	if links(a.ID) != 0 {
		t.Fatal("A is still linked after its reference was removed")
	}
	if got := issueStatusForTest(t, a.ID); got != "in_progress" {
		t.Fatalf("A moved to %s", got)
	}
	wantWakeupLiveForTest(t, wakeupID, taskID)
	if got := issueStatusForTest(t, b.ID); got != "done" {
		t.Fatalf("B is %s after merging, want done", got)
	}
}
