package garden

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
)

type recordedWrite struct {
	method         string
	checkRunID     int64
	installationID int64
	owner          string
	repo           string
	req            ghsnapshot.CheckRunRequest
}

type fakeClient struct {
	mu      sync.Mutex
	enabled bool
	err     error
	prErr   error
	nextID  int64
	prs     map[string]ghsnapshot.PullRequestHead
	runs    map[string]ghsnapshot.CheckRunRequest
	writes  []recordedWrite
}

func newFakeClient() *fakeClient {
	return &fakeClient{
		enabled: true,
		prs:     map[string]ghsnapshot.PullRequestHead{},
		runs:    map[string]ghsnapshot.CheckRunRequest{},
	}
}

func (f *fakeClient) Enabled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.enabled
}

func (f *fakeClient) setPR(instID int64, owner, repo string, number int32, head ghsnapshot.PullRequestHead) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prs[fmt.Sprintf("%d:%s/%s#%d", instID, owner, repo, number)] = head
}

func (f *fakeClient) GetPullRequestHead(_ context.Context, installationID int64, owner, repo string, number int32) (ghsnapshot.PullRequestHead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.prErr != nil {
		return ghsnapshot.PullRequestHead{}, f.prErr
	}
	head, ok := f.prs[fmt.Sprintf("%d:%s/%s#%d", installationID, owner, repo, number)]
	if !ok {
		return ghsnapshot.PullRequestHead{}, errors.New("pr not found")
	}
	return head, nil
}

func (f *fakeClient) UpsertCheckRun(_ context.Context, installationID int64, owner, repo string, req ghsnapshot.CheckRunRequest) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return false, f.err
	}
	if req.Status == "" {
		req.Status = "completed"
	}
	key := fmt.Sprintf("%d:%s/%s@%s:%s:%s", installationID, owner, repo, req.HeadSHA, req.Name, req.ExternalID)
	existing, exists := f.runs[key]
	if exists && existing.Status == req.Status && existing.Conclusion == req.Conclusion &&
		existing.ExternalID == req.ExternalID &&
		(req.Output == nil || (existing.Output != nil && *existing.Output == *req.Output)) {
		return false, nil
	}
	method := "POST"
	if exists {
		method = "PATCH"
		req.ID = existing.ID
	} else {
		f.nextID++
		req.ID = f.nextID
	}
	f.runs[key] = req
	f.writes = append(f.writes, recordedWrite{
		method: method, checkRunID: req.ID, installationID: installationID, owner: owner, repo: repo, req: req,
	})
	return true, nil
}

func (f *fakeClient) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

func (f *fakeClient) lastWrite() recordedWrite {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes[len(f.writes)-1]
}

// TestGuard_MissingMergeMarkerThenCorrected reproduces the PR #107 failure mode:
// missing [squash]/[merge] fails the check run (POST), and correcting the title
// on the same head reuses the same check run ID (PATCH) to pass.
func TestGuard_MissingMergeMarkerThenCorrected(t *testing.T) {
	c := newFakeClient()
	g := New(c)
	const sha = "4f648a44d5538444a36f054fe24940dcd1253444"

	c.setPR(77, "acme", "widget", 107, ghsnapshot.PullRequestHead{
		Title: "feat(layers): expand nested compose layers (APP-58)", HeadSHA: sha, State: "open",
	})
	outcome, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		Action: "opened", InstallationID: 77, RepoOwner: "acme", RepoName: "widget", PRNumber: 107,
		Title: "feat(layers): expand nested compose layers (APP-58)", HeadSHA: sha, AuthorLogin: "dev-agent[bot]",
	})
	if err != nil || outcome != OutcomeWritten {
		t.Fatalf("opened: outcome=%q err=%v", outcome, err)
	}
	first := c.lastWrite()
	if c.writeCount() != 1 || first.method != "POST" || first.req.Name != CheckName || first.req.Conclusion != "failure" {
		t.Fatalf("opened write = %+v, want 1 POST failure on %s", first, CheckName)
	}
	if !strings.Contains(first.req.Output.Summary, "missing_merge_marker") {
		t.Fatalf("summary = %q, want missing_merge_marker", first.req.Output.Summary)
	}

	c.setPR(77, "acme", "widget", 107, ghsnapshot.PullRequestHead{
		Title: "feat(layers): expand nested compose layers (APP-58) [squash]", HeadSHA: sha, State: "open",
	})
	outcome, err = g.HandlePullRequest(context.Background(), PullRequestEvent{
		Action: "edited", InstallationID: 77, RepoOwner: "acme", RepoName: "widget", PRNumber: 107,
		Title: "feat(layers): expand nested compose layers (APP-58) [squash]", HeadSHA: sha, AuthorLogin: "dev-agent[bot]",
	})
	if err != nil || outcome != OutcomeWritten {
		t.Fatalf("edited: outcome=%q err=%v", outcome, err)
	}
	second := c.lastWrite()
	if c.writeCount() != 2 || second.method != "PATCH" || second.checkRunID != first.checkRunID || second.req.Conclusion != "success" {
		t.Fatalf("edited write = %+v, want PATCH reusing checkRunID=%d with success", second, first.checkRunID)
	}
}

func TestEvaluateTitle_RulesAndNoFalseGreen(t *testing.T) {
	cases := []struct {
		name     string
		title    string
		wantPass bool
		wantCode string
	}{
		{"valid squash", "fix(api): guard webhooks (ENG-42) [squash]", true, ""},
		{"valid merge upper", "[MERGE] PROJ2-9 normalize state", true, ""},
		{"missing marker", "feat(layers): expand tree (APP-58)", false, "missing_merge_marker"},
		{"missing issue key", "fix: patch typo [squash]", false, "missing_issue_key"},
		{"zero issue key rejected", "fix: zero key APP-0 [squash]", false, "missing_issue_key"},
		{"conflicting markers", "fix: both [squash] [merge] APP-9", false, "conflicting_merge_marker"},
		{"empty title", "   ", false, "missing_merge_marker"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := EvaluateTitle(tc.title)
			if ev.Passed != tc.wantPass {
				t.Fatalf("Passed = %v, want %v (eval=%+v)", ev.Passed, tc.wantPass, ev)
			}
			wantConc := "failure"
			if tc.wantPass {
				wantConc = "success"
			}
			if ev.Conclusion != wantConc {
				t.Fatalf("Conclusion = %q, want %q", ev.Conclusion, wantConc)
			}
			if tc.wantCode != "" && !strings.Contains(ev.Summary, tc.wantCode) {
				t.Fatalf("Summary = %q, want %q", ev.Summary, tc.wantCode)
			}
		})
	}
}

// TestGuard_ActionsAgentsHumansRestartAndNewHead verifies restart-safe dedupe
// (1 write total on redelivery), PATCH reuse on same head, and separate POST
// on a new head across human and agent PRs.
func TestGuard_ActionsAgentsHumansRestartAndNewHead(t *testing.T) {
	c := newFakeClient()
	g := New(c)

	// Non-handled actions do not write.
	for _, action := range []string{"closed", "labeled", "assigned", "ready_for_review"} {
		outcome, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
			Action: action, InstallationID: 10, RepoOwner: "acme", RepoName: "app", PRNumber: 1,
			Title: "no markers", HeadSHA: "sha1", AuthorLogin: "alice",
		})
		if err != nil || outcome != OutcomeSkippedAction {
			t.Fatalf("action %q: outcome=%q err=%v", action, outcome, err)
		}
	}
	if c.writeCount() != 0 {
		t.Fatalf("skipped actions triggered %d writes", c.writeCount())
	}

	// Human opened -> POST check run #1 (failure).
	c.setPR(10, "acme", "app", 1, ghsnapshot.PullRequestHead{Title: "feat: human pr [squash]", HeadSHA: "sha1", State: "open"})
	ev := PullRequestEvent{
		Action: "opened", InstallationID: 10, RepoOwner: "acme", RepoName: "app", PRNumber: 1,
		Title: "feat: human pr [squash]", HeadSHA: "sha1", AuthorLogin: "alice",
	}
	if out, err := g.HandlePullRequest(context.Background(), ev); err != nil || out != OutcomeWritten || c.lastWrite().method != "POST" {
		t.Fatalf("human opened: out=%q err=%v write=%+v", out, err, c.lastWrite())
	}
	sha1CheckID := c.lastWrite().checkRunID

	// Duplicate delivery in same process -> 0 extra writes.
	if out, err := g.HandlePullRequest(context.Background(), ev); err != nil || out != OutcomeSkippedDuplicate || c.writeCount() != 1 {
		t.Fatalf("in-process duplicate: out=%q err=%v writes=%d", out, err, c.writeCount())
	}

	// Simulate process restart with brand-new Guard instance -> redelivery still writes 0 times (1 write total).
	g = New(c)
	if out, err := g.HandlePullRequest(context.Background(), ev); err != nil || out != OutcomeSkippedDuplicate || c.writeCount() != 1 {
		t.Fatalf("post-restart duplicate: out=%q err=%v writes=%d", out, err, c.writeCount())
	}

	// Same-head edit -> PATCH reusing sha1CheckID to success.
	c.setPR(10, "acme", "app", 1, ghsnapshot.PullRequestHead{Title: "feat: human pr (KEY-11) [squash]", HeadSHA: "sha1", State: "open"})
	evEdit := ev
	evEdit.Action = "edited"
	evEdit.Title = "feat: human pr (KEY-11) [squash]"
	if out, err := g.HandlePullRequest(context.Background(), evEdit); err != nil || out != OutcomeWritten {
		t.Fatalf("same-head edit: out=%q err=%v", out, err)
	}
	if w := c.lastWrite(); w.method != "PATCH" || w.checkRunID != sha1CheckID || w.req.Conclusion != "success" || c.writeCount() != 2 {
		t.Fatalf("same-head edit write = %+v (writes=%d), want PATCH id=%d success", w, c.writeCount(), sha1CheckID)
	}

	// New head (synchronize by agent) -> POST separate check run ID.
	c.setPR(10, "acme", "app", 1, ghsnapshot.PullRequestHead{Title: evEdit.Title, HeadSHA: "sha2", State: "open"})
	evSync := evEdit
	evSync.Action = "synchronize"
	evSync.HeadSHA = "sha2"
	evSync.AuthorLogin = "bot-worker[bot]"
	if out, err := g.HandlePullRequest(context.Background(), evSync); err != nil || out != OutcomeWritten {
		t.Fatalf("synchronize new head: out=%q err=%v", out, err)
	}
	sha2Write := c.lastWrite()
	if sha2Write.method != "POST" || sha2Write.checkRunID == sha1CheckID || sha2Write.req.HeadSHA != "sha2" || c.writeCount() != 3 {
		t.Fatalf("synchronize write = %+v, want separate POST on sha2 (sha1 id=%d)", sha2Write, sha1CheckID)
	}

	// Reopened after title became invalid while closed -> PATCHes sha2 check run to failure.
	c.setPR(10, "acme", "app", 1, ghsnapshot.PullRequestHead{Title: "wip: dropped markers", HeadSHA: "sha2", State: "open"})
	evReopen := evSync
	evReopen.Action = "reopened"
	evReopen.Title = "wip: dropped markers"
	if out, err := g.HandlePullRequest(context.Background(), evReopen); err != nil || out != OutcomeWritten {
		t.Fatalf("reopened: out=%q err=%v", out, err)
	}
	if w := c.lastWrite(); w.method != "PATCH" || w.checkRunID != sha2Write.checkRunID || w.req.Conclusion != "failure" {
		t.Fatalf("reopened write = %+v, want PATCH id=%d failure", w, sha2Write.checkRunID)
	}
}

// TestGuard_EqualTimestampTieStaleScopeDeniedAndRollback proves equal-timestamp
// out-of-order deliveries never produce a false pass, while genuine same-second
// corrections still PATCH to pass.
func TestGuard_EqualTimestampTieStaleScopeDeniedAndRollback(t *testing.T) {
	c := newFakeClient()
	g := New(c)

	// Equal-timestamp tie: PR live state is invalid on sha2 after a quick edit at t2.
	c.setPR(50, "acme", "core", 9, ghsnapshot.PullRequestHead{Title: "wip: missing markers", HeadSHA: "sha2", State: "open"})
	if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		Action: "edited", InstallationID: 50, RepoOwner: "acme", RepoName: "core", PRNumber: 9,
		Title: "wip: missing markers", HeadSHA: "sha2", AuthorLogin: "alice",
	}); err != nil || out != OutcomeWritten || c.lastWrite().req.Conclusion != "failure" {
		t.Fatalf("newer invalid edit: out=%q err=%v", out, err)
	}
	checkID := c.lastWrite().checkRunID

	// Delayed valid opened event on SAME sha2 (same timestamp t2) MUST NOT overwrite failure.
	if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		Action: "opened", InstallationID: 50, RepoOwner: "acme", RepoName: "core", PRNumber: 9,
		Title: "feat: old valid (APP-9) [squash]", HeadSHA: "sha2", AuthorLogin: "alice",
	}); err != nil || out != OutcomeSkippedStale || c.writeCount() != 1 {
		t.Fatalf("equal-timestamp stale opened: out=%q err=%v writes=%d", out, err, c.writeCount())
	}

	// Genuine same-second correction: live PR now has corrected title -> PATCHes same check run to success.
	c.setPR(50, "acme", "core", 9, ghsnapshot.PullRequestHead{Title: "feat: fixed same-second (APP-9) [squash]", HeadSHA: "sha2", State: "open"})
	if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		Action: "edited", InstallationID: 50, RepoOwner: "acme", RepoName: "core", PRNumber: 9,
		Title: "feat: fixed same-second (APP-9) [squash]", HeadSHA: "sha2", AuthorLogin: "alice",
	}); err != nil || out != OutcomeWritten || c.lastWrite().method != "PATCH" || c.lastWrite().checkRunID != checkID || c.lastWrite().req.Conclusion != "success" {
		t.Fatalf("genuine same-second fix: out=%q err=%v write=%+v", out, err, c.lastWrite())
	}

	// Stale old head (sha1 delivered after sha2) is skipped.
	if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		Action: "synchronize", InstallationID: 50, RepoOwner: "acme", RepoName: "core", PRNumber: 9,
		Title: "feat: fixed same-second (APP-9) [squash]", HeadSHA: "sha1", AuthorLogin: "alice",
	}); err != nil || out != OutcomeSkippedStale || c.writeCount() != 2 {
		t.Fatalf("stale old head: out=%q err=%v writes=%d", out, err, c.writeCount())
	}

	// Missing live PR state or head SHA fails closed without writing (no false green).
	for _, incomplete := range []ghsnapshot.PullRequestHead{
		{Title: "feat: fixed same-second (APP-9) [squash]", HeadSHA: "sha2", State: ""},
		{Title: "feat: fixed same-second (APP-9) [squash]", HeadSHA: "", State: "open"},
	} {
		c.setPR(50, "acme", "core", 9, incomplete)
		if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
			Action: "edited", InstallationID: 50, RepoOwner: "acme", RepoName: "core", PRNumber: 9,
			Title: "feat: fixed same-second (APP-9) [squash]", HeadSHA: "sha2", AuthorLogin: "alice",
		}); err == nil || out != OutcomeError || c.writeCount() != 2 {
			t.Fatalf("incomplete live PR %+v: out=%q err=%v writes=%d", incomplete, out, err, c.writeCount())
		}
	}

	// Closed live PR skips write.
	c.setPR(50, "acme", "core", 9, ghsnapshot.PullRequestHead{Title: "feat: fixed same-second (APP-9) [squash]", HeadSHA: "sha2", State: "closed"})
	if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		Action: "reopened", InstallationID: 50, RepoOwner: "acme", RepoName: "core", PRNumber: 9,
		Title: "feat: fixed same-second (APP-9) [squash]", HeadSHA: "sha2", AuthorLogin: "alice",
	}); err != nil || out != OutcomeSkippedStale || c.writeCount() != 2 {
		t.Fatalf("closed live PR: out=%q err=%v writes=%d", out, err, c.writeCount())
	}

	// Different installation ID is isolated and runs independently.
	c.setPR(51, "acme", "core", 9, ghsnapshot.PullRequestHead{Title: "feat: valid (APP-9) [merge]", HeadSHA: "sha1", State: "open"})
	if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		Action: "opened", InstallationID: 51, RepoOwner: "acme", RepoName: "core", PRNumber: 9,
		Title: "feat: valid (APP-9) [merge]", HeadSHA: "sha1", AuthorLogin: "bob",
	}); err != nil || out != OutcomeWritten || c.writeCount() != 3 || c.lastWrite().installationID != 51 {
		t.Fatalf("other installation: out=%q err=%v writes=%d", out, err, c.writeCount())
	}

	// Incomplete scope fails closed.
	if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		Action: "opened", InstallationID: 0, RepoOwner: "acme", RepoName: "core", PRNumber: 9,
		Title: "feat (APP-9) [squash]", HeadSHA: "sha1",
	}); err == nil || out != OutcomeError {
		t.Fatalf("bad scope: out=%q err=%v", out, err)
	}

	// Denied write returns OutcomeDenied and recovers once permission is granted.
	c.setPR(60, "acme", "new-repo", 12, ghsnapshot.PullRequestHead{Title: "feat: check (APP-12) [squash]", HeadSHA: "sha12", State: "open"})
	c.err = fmt.Errorf("%w: status 403", ghsnapshot.ErrCheckRunWriteDenied)
	deniedEv := PullRequestEvent{
		Action: "opened", InstallationID: 60, RepoOwner: "acme", RepoName: "new-repo", PRNumber: 12,
		Title: "feat: check (APP-12) [squash]", HeadSHA: "sha12", AuthorLogin: "alice",
	}
	if out, err := g.HandlePullRequest(context.Background(), deniedEv); !errors.Is(err, ghsnapshot.ErrCheckRunWriteDenied) || out != OutcomeDenied {
		t.Fatalf("denied write: out=%q err=%v", out, err)
	}
	c.err = nil
	if out, err := g.HandlePullRequest(context.Background(), deniedEv); err != nil || out != OutcomeWritten {
		t.Fatalf("retry after grant: out=%q err=%v", out, err)
	}

	// Clean second workspace (nil client) and env rollback kill-switch disable cleanly.
	if disabled := NewFromEnv(nil); disabled.Enabled() {
		t.Fatal("nil client should disable guard")
	}
	t.Setenv("MULTICA_GARDEN_GUARD_ENABLED", "false")
	envOff := NewFromEnv(c)
	if envOff.Enabled() {
		t.Fatal("MULTICA_GARDEN_GUARD_ENABLED=false should disable guard")
	}
	if out, err := envOff.HandlePullRequest(context.Background(), deniedEv); err != nil || out != OutcomeSkippedDisabled {
		t.Fatalf("env disabled: out=%q err=%v", out, err)
	}
}

func TestGuard_ConcurrentSamePRRaceSafe(t *testing.T) {
	c := newFakeClient()
	c.setPR(88, "acme", "race", 3, ghsnapshot.PullRequestHead{Title: "feat: final (APP-3) [squash]", HeadSHA: "sha-race", State: "open"})
	g := New(c)

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			title := "feat: final (APP-3) [squash]"
			if i%2 == 1 {
				title = fmt.Sprintf("feat: stale %d (APP-3) [squash]", i)
			}
			_, _ = g.HandlePullRequest(context.Background(), PullRequestEvent{
				Action: "edited", InstallationID: 88, RepoOwner: "acme", RepoName: "race", PRNumber: 3,
				Title: title, HeadSHA: "sha-race",
			})
		}(i)
	}
	wg.Wait()
	if c.writeCount() != 1 {
		t.Fatalf("concurrent duplicate/stale events wrote %d times, want exactly 1", c.writeCount())
	}
}

// TestNewFromEnv_OptIn verifies the guard is off unless MULTICA_GARDEN_GUARD_ENABLED
// is explicitly true, so a deployment never posts checks it did not ask for.
func TestNewFromEnv_OptIn(t *testing.T) {
	const key = "MULTICA_GARDEN_GUARD_ENABLED"
	ev := func(title string) PullRequestEvent {
		return PullRequestEvent{Action: "edited", InstallationID: 5, RepoOwner: "acme", RepoName: "widget", PRNumber: 7, Title: title, HeadSHA: "sha7"}
	}
	for _, v := range []string{"<unset>", "", "false", "0", "no", "off", "enabled", "yes please"} {
		c := newFakeClient()
		c.setPR(5, "acme", "widget", 7, ghsnapshot.PullRequestHead{Title: "wip", HeadSHA: "sha7", State: "open"})
		t.Setenv(key, v)
		if v == "<unset>" {
			os.Unsetenv(key)
		}
		g := NewFromEnv(c)
		if out, err := g.HandlePullRequest(context.Background(), ev("wip")); g.Enabled() || err != nil || out != OutcomeSkippedDisabled || c.writeCount() != 0 {
			t.Fatalf("%s=%q: enabled=%v out=%q err=%v writes=%d, want disabled with 0 writes", key, v, g.Enabled(), out, err, c.writeCount())
		}
	}
	for _, v := range []string{"true", "1", " TRUE "} {
		c := newFakeClient()
		t.Setenv(key, v)
		g := NewFromEnv(c)
		c.setPR(5, "acme", "widget", 7, ghsnapshot.PullRequestHead{Title: "wip", HeadSHA: "sha7", State: "open"})
		if out, err := g.HandlePullRequest(context.Background(), ev("wip")); err != nil || out != OutcomeWritten || c.writes[0].req.Conclusion != "failure" {
			t.Fatalf("%s=%q bad title: out=%q err=%v writes=%+v", key, v, out, err, c.writes)
		}
		c.setPR(5, "acme", "widget", 7, ghsnapshot.PullRequestHead{Title: "feat: fix (APP-7) [squash]", HeadSHA: "sha7", State: "open"})
		if out, err := g.HandlePullRequest(context.Background(), ev("feat: fix (APP-7) [squash]")); err != nil || out != OutcomeWritten || c.writeCount() != 2 ||
			c.writes[1].req.Conclusion != "success" || c.writes[1].checkRunID != c.writes[0].checkRunID {
			t.Fatalf("%s=%q corrected title: out=%q err=%v writes=%+v", key, v, out, err, c.writes)
		}
	}
}
