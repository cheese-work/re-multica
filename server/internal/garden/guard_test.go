package garden

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
)

type recordedCheckRun struct {
	installationID int64
	owner          string
	repo           string
	req            ghsnapshot.CheckRunRequest
}

type fakeWriter struct {
	mu      sync.Mutex
	enabled bool
	err     error
	calls   []recordedCheckRun
}

func (f *fakeWriter) Enabled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.enabled
}

func (f *fakeWriter) CreateCheckRun(_ context.Context, installationID int64, owner, repo string, req ghsnapshot.CheckRunRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, recordedCheckRun{installationID: installationID, owner: owner, repo: repo, req: req})
	return f.err
}

func (f *fakeWriter) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeWriter) lastCall() recordedCheckRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

// TestGuard_MissingMergeMarkerThenCorrected reproduces the PR #107 failure mode:
// a PR title with an issue key but missing [squash]/[merge] fails the check run,
// and editing the title on the same head flips the same check to success.
func TestGuard_MissingMergeMarkerThenCorrected(t *testing.T) {
	w := &fakeWriter{enabled: true}
	g := New(w)
	base := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)

	outcome, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		DeliveryID: "del-107-open", Action: "opened", InstallationID: 77,
		RepoOwner: "acme", RepoName: "widget", PRNumber: 107,
		Title:       "feat(layers): expand nested compose layers (APP-58)",
		HeadSHA:     "4f648a44d5538444a36f054fe24940dcd1253444",
		UpdatedAt:   base,
		AuthorLogin: "dev-agent[bot]",
	})
	if err != nil || outcome != OutcomeWritten {
		t.Fatalf("opened: outcome=%q err=%v", outcome, err)
	}
	if w.callCount() != 1 || w.lastCall().req.Name != CheckName || w.lastCall().req.Conclusion != "failure" {
		t.Fatalf("opened calls = %+v, want 1 failure on %s", w.calls, CheckName)
	}
	if !strings.Contains(w.lastCall().req.Output.Summary, "missing_merge_marker") {
		t.Fatalf("summary = %q, want missing_merge_marker", w.lastCall().req.Output.Summary)
	}

	outcome, err = g.HandlePullRequest(context.Background(), PullRequestEvent{
		DeliveryID: "del-107-edit", Action: "edited", InstallationID: 77,
		RepoOwner: "acme", RepoName: "widget", PRNumber: 107,
		Title:       "feat(layers): expand nested compose layers (APP-58) [squash]",
		HeadSHA:     "4f648a44d5538444a36f054fe24940dcd1253444",
		UpdatedAt:   base.Add(time.Minute),
		AuthorLogin: "dev-agent[bot]",
	})
	if err != nil || outcome != OutcomeWritten {
		t.Fatalf("edited: outcome=%q err=%v", outcome, err)
	}
	if w.callCount() != 2 || w.lastCall().req.Conclusion != "success" {
		t.Fatalf("edited calls = %+v, want 2nd call success", w.calls)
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

func TestGuard_ActionsAgentsHumansAndTransitions(t *testing.T) {
	w := &fakeWriter{enabled: true}
	g := New(w)
	t0 := time.Date(2026, 12, 18, 16, 0, 0, 0, time.UTC)

	// Non-handled actions do not write.
	for _, action := range []string{"closed", "labeled", "assigned", "ready_for_review"} {
		outcome, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
			DeliveryID: "skip-" + action, Action: action, InstallationID: 10,
			RepoOwner: "acme", RepoName: "app", PRNumber: 1, Title: "no markers", HeadSHA: "sha1", UpdatedAt: t0, AuthorLogin: "alice",
		})
		if err != nil || outcome != OutcomeSkippedAction {
			t.Fatalf("action %q: outcome=%q err=%v", action, outcome, err)
		}
	}
	if w.callCount() != 0 {
		t.Fatalf("skipped actions triggered %d writes", w.callCount())
	}

	// Enforced identically for human (opened -> fail) and same-head edit (-> pass).
	ev := PullRequestEvent{
		DeliveryID: "d1", Action: "opened", InstallationID: 10,
		RepoOwner: "acme", RepoName: "app", PRNumber: 1,
		Title: "feat: human pr [squash]", HeadSHA: "sha1", UpdatedAt: t0, AuthorLogin: "alice",
	}
	if out, err := g.HandlePullRequest(context.Background(), ev); err != nil || out != OutcomeWritten || w.lastCall().req.Conclusion != "failure" {
		t.Fatalf("human opened: out=%q err=%v call=%+v", out, err, w.lastCall())
	}

	// Duplicate delivery ID is skipped.
	if out, err := g.HandlePullRequest(context.Background(), ev); err != nil || out != OutcomeSkippedDuplicate || w.callCount() != 1 {
		t.Fatalf("duplicate delivery: out=%q err=%v calls=%d", out, err, w.callCount())
	}

	// Different delivery ID with identical head+title+timestamp is deduplicated.
	evDup := ev
	evDup.DeliveryID = "d1-retry"
	if out, err := g.HandlePullRequest(context.Background(), evDup); err != nil || out != OutcomeSkippedDuplicate || w.callCount() != 1 {
		t.Fatalf("duplicate state: out=%q err=%v calls=%d", out, err, w.callCount())
	}

	// Same-head edit even in the same second updates the check run.
	evEdit := ev
	evEdit.DeliveryID = "d2"
	evEdit.Action = "edited"
	evEdit.Title = "feat: human pr (KEY-11) [squash]"
	if out, err := g.HandlePullRequest(context.Background(), evEdit); err != nil || out != OutcomeWritten || w.lastCall().req.Conclusion != "success" {
		t.Fatalf("same-head edit: out=%q err=%v", out, err)
	}

	// New head (synchronize) with same title writes a check run for the new SHA.
	evSync := evEdit
	evSync.DeliveryID = "d3"
	evSync.Action = "synchronize"
	evSync.HeadSHA = "sha2"
	evSync.UpdatedAt = t0.Add(time.Second)
	evSync.AuthorLogin = "bot-worker[bot]"
	if out, err := g.HandlePullRequest(context.Background(), evSync); err != nil || out != OutcomeWritten || w.lastCall().req.HeadSHA != "sha2" {
		t.Fatalf("synchronize new head: out=%q err=%v call=%+v", out, err, w.lastCall())
	}

	// Reopened at a later timestamp writes a check run.
	evReopen := evSync
	evReopen.DeliveryID = "d4"
	evReopen.Action = "reopened"
	evReopen.UpdatedAt = t0.Add(2 * time.Second)
	if out, err := g.HandlePullRequest(context.Background(), evReopen); err != nil || out != OutcomeWritten || w.callCount() != 4 {
		t.Fatalf("reopened: out=%q err=%v calls=%d", out, err, w.callCount())
	}
}

func TestGuard_StaleEventsInstallationScopeDeniedAndRollback(t *testing.T) {
	w := &fakeWriter{enabled: true}
	g := New(w)
	t2 := time.Date(2026, 12, 18, 17, 5, 0, 0, time.UTC)
	t1 := t2.Add(-time.Minute)

	// Newer failing event recorded first.
	if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		DeliveryID: "d-new", Action: "edited", InstallationID: 50,
		RepoOwner: "acme", RepoName: "core", PRNumber: 9,
		Title: "wip: missing markers", HeadSHA: "sha2", UpdatedAt: t2, AuthorLogin: "alice",
	}); err != nil || out != OutcomeWritten || w.lastCall().req.Conclusion != "failure" {
		t.Fatalf("newer fail: out=%q err=%v", out, err)
	}

	// Stale older passing event MUST NOT overwrite newer failure (no false green).
	if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		DeliveryID: "d-old", Action: "opened", InstallationID: 50,
		RepoOwner: "acme", RepoName: "core", PRNumber: 9,
		Title: "feat: old valid (APP-9) [squash]", HeadSHA: "sha1", UpdatedAt: t1, AuthorLogin: "alice",
	}); err != nil || out != OutcomeSkippedStale || w.callCount() != 1 {
		t.Fatalf("stale event: out=%q err=%v calls=%d", out, err, w.callCount())
	}

	// Event missing updated_at after a timestamped event is treated as stale.
	if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		DeliveryID: "d-zero", Action: "edited", InstallationID: 50,
		RepoOwner: "acme", RepoName: "core", PRNumber: 9,
		Title: "feat: valid (APP-9) [squash]", HeadSHA: "sha2", AuthorLogin: "alice",
	}); err != nil || out != OutcomeSkippedStale || w.callCount() != 1 {
		t.Fatalf("zero updated_at: out=%q err=%v calls=%d", out, err, w.callCount())
	}

	// Different installation ID is isolated and runs independently.
	if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		DeliveryID: "d-inst-51", Action: "opened", InstallationID: 51,
		RepoOwner: "acme", RepoName: "core", PRNumber: 9,
		Title: "feat: valid (APP-9) [merge]", HeadSHA: "sha1", UpdatedAt: t1, AuthorLogin: "bob",
	}); err != nil || out != OutcomeWritten || w.callCount() != 2 || w.lastCall().installationID != 51 {
		t.Fatalf("other installation: out=%q err=%v calls=%d", out, err, w.callCount())
	}

	// Incomplete scope fails closed.
	if out, err := g.HandlePullRequest(context.Background(), PullRequestEvent{
		DeliveryID: "d-bad-scope", Action: "opened", InstallationID: 0,
		RepoOwner: "acme", RepoName: "core", PRNumber: 9, Title: "feat (APP-9) [squash]", HeadSHA: "sha1",
	}); err == nil || out != OutcomeError {
		t.Fatalf("bad scope: out=%q err=%v", out, err)
	}

	// Denied write returns OutcomeDenied and does NOT cache delivery so retry succeeds once granted.
	w.err = fmt.Errorf("%w: status 403", ghsnapshot.ErrCheckRunWriteDenied)
	deniedEv := PullRequestEvent{
		DeliveryID: "d-denied", Action: "opened", InstallationID: 60,
		RepoOwner: "acme", RepoName: "new-repo", PRNumber: 12,
		Title: "feat: check (APP-12) [squash]", HeadSHA: "sha12", UpdatedAt: t2, AuthorLogin: "alice",
	}
	if out, err := g.HandlePullRequest(context.Background(), deniedEv); !errors.Is(err, ghsnapshot.ErrCheckRunWriteDenied) || out != OutcomeDenied {
		t.Fatalf("denied write: out=%q err=%v", out, err)
	}
	w.err = nil
	if out, err := g.HandlePullRequest(context.Background(), deniedEv); err != nil || out != OutcomeWritten {
		t.Fatalf("retry after grant: out=%q err=%v", out, err)
	}

	// Clean second workspace (nil writer) and env rollback kill-switch disable cleanly.
	if disabled := NewFromEnv(nil); disabled.Enabled() {
		t.Fatal("nil writer should disable guard")
	}
	t.Setenv("MULTICA_GARDEN_GUARD_ENABLED", "false")
	envOff := NewFromEnv(w)
	if envOff.Enabled() {
		t.Fatal("MULTICA_GARDEN_GUARD_ENABLED=false should disable guard")
	}
	if out, err := envOff.HandlePullRequest(context.Background(), deniedEv); err != nil || out != OutcomeSkippedDisabled {
		t.Fatalf("env disabled: out=%q err=%v", out, err)
	}
}

func TestGuard_ConcurrentSamePRRaceSafe(t *testing.T) {
	w := &fakeWriter{enabled: true}
	g := New(w)
	base := time.Date(2026, 12, 18, 18, 0, 0, 0, time.UTC)

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = g.HandlePullRequest(context.Background(), PullRequestEvent{
				DeliveryID: fmt.Sprintf("conc-%d", i), Action: "edited", InstallationID: 88,
				RepoOwner: "acme", RepoName: "race", PRNumber: 3,
				Title:     fmt.Sprintf("feat: update %d (APP-3) [squash]", i),
				HeadSHA:   "sha-race",
				UpdatedAt: base.Add(time.Duration(i) * time.Second),
			})
		}(i)
	}
	wg.Wait()
	if w.callCount() == 0 {
		t.Fatal("expected at least one check run written under concurrency")
	}
}
