package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// Author pushed on Codex, that run then failed, a later Claude run completed.
func TestAgentReviewCountsEveryOverlappingAuthorRun(t *testing.T) {
	for _, st := range []string{"completed", "failed", "cancelled"} {
		t.Run(st, func(t *testing.T) {
			f := newAgentReviewFixture(t, "codex")
			rt := dbfx.Runtime(t, "probe-"+f.repo+st, testutil.Cols{"provider": "codex"})
			dbfx.Task(t, f.authorID, testutil.Cols{"status": st, "started_at": reviewCommitTime.Add(-time.Second), "completed_at": reviewCommitTime.Add(time.Second), "issue_id": f.issueID, "runtime_id": rt,
				"originator_user_id": testUserID, "accountable_user_id": testUserID})
			out := f.recordPass(t, reviewHeadH, reviewBaseB)
			t.Logf("author codex run %s + claude completed, reviewer codex -> %s %s", st, out.State, out.Description)
			if out.State == "success" {
				t.Error("FALSE GREEN")
			}
		})
	}
}

func TestAgentReviewDoesNotRepostUnchangedPending(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	f.gh.set(func(g *fakeReviewGitHub) { g.head = reviewHeadH2 })
	f.webhook(t, "synchronize", nil)
	before, calls := f.gh.statusPosts.Load(), f.gh.calls.Load()
	for i := 0; i < 20; i++ {
		dbfx.Exec(t, `UPDATE agent_review_pass SET retry_at = now() WHERE pull_request_id = $1`, f.prID)
		testHandler.RetryAgentReviews(context.Background())
	}
	if got := f.gh.statusPosts.Load() - before; got != 0 {
		t.Fatalf("unchanged pending reposted %d times (%d API calls)", got, f.gh.calls.Load()-calls)
	}
}

type rt func(*http.Request) (*http.Response, error)

func (r rt) RoundTrip(q *http.Request) (*http.Response, error) { return r(q) }

// GitHub closes the webhook connection (request ctx cancelled) while a status write hangs.
func TestAgentReviewCancelledHoldWriteRemainsDue(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	good := testHandler.PRRefresh
	srv := httptest.NewServer(f.gh.handler(t))
	defer srv.Close()
	_, key := generateTestRSAKeyPEM(t)
	ctx, cancel := context.WithCancel(context.Background())
	hc := &http.Client{Transport: rt(func(q *http.Request) (*http.Response, error) {
		if q.Method == "POST" && strings.Contains(q.URL.Path, "/statuses/") {
			cancel()
			return nil, context.Canceled
		}
		return http.DefaultTransport.RoundTrip(q)
	})}
	testHandler.PRRefresh = ghsnapshot.NewManager(ghsnapshot.NewClient("424242", key, srv.URL, hc), testHandler.Queries, testPool, nil)
	f.gh.set(func(g *fakeReviewGitHub) { g.labels = []string{"hold"} })
	pr, err := testHandler.Queries.GetGitHubPullRequestByID(context.Background(), parseUUID(f.prID))
	if err != nil {
		t.Fatal(err)
	}
	d, posted := testHandler.evaluateAgentReview(ctx, pr, reviewHeadH)
	testHandler.PRRefresh = good
	var retry string
	testPool.QueryRow(context.Background(), `SELECT retry_at::text FROM agent_review_pass WHERE pull_request_id=$1`, f.prID).Scan(&retry)
	testHandler.RetryAgentReviews(context.Background())
	t.Logf("decision=%s posted=%v retry_at=%s; status on GitHub after sweep=%s", d.State, posted, retry, f.gh.last(t).State)
	if f.gh.last(t).State == "success" {
		t.Error("hold present, status still success, no retry scheduled")
	}
}

func TestAgentReviewFailedReadsBackOffWithoutDuplicatePosts(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	f.gh.set(func(g *fakeReviewGitHub) { g.failFiles = true })
	f.webhook(t, "reopened", nil)
	before := f.gh.statusPosts.Load()
	dbfx.Exec(t, `UPDATE agent_review_pass SET retry_at = now() WHERE pull_request_id = $1`, f.prID)
	testHandler.RetryAgentReviews(context.Background())
	if f.gh.statusPosts.Load() != before {
		t.Fatal("same unreadable status posted twice")
	}
	var attempts int
	var delayed bool
	if err := testPool.QueryRow(context.Background(), `SELECT retry_attempts, retry_at > now() + interval '100 seconds' FROM agent_review_pass WHERE pull_request_id = $1`, f.prID).Scan(&attempts, &delayed); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || !delayed {
		t.Fatalf("backoff attempts=%d delayed=%v", attempts, delayed)
	}
	f.gh.set(func(g *fakeReviewGitHub) { g.failFiles = false })
	dbfx.Exec(t, `UPDATE agent_review_pass SET retry_at = now() WHERE pull_request_id = $1`, f.prID)
	testHandler.RetryAgentReviews(context.Background())
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "success", "PASS by openai")
}

// GitHub accepts "success" but the reply is lost; the hold that follows must still be written.
func TestAgentReviewLostReplyDoesNotHideLaterHold(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	f.gh.set(func(g *fakeReviewGitHub) { g.labels = []string{"hold"} })
	f.webhook(t, "labeled", nil)
	f.gh.set(func(g *fakeReviewGitHub) { g.labels, g.loseReply = []string{}, true })
	f.webhook(t, "unlabeled", nil)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "success", "PASS by openai")
	f.gh.set(func(g *fakeReviewGitHub) { g.labels, g.loseReply = []string{"hold"}, false })
	f.webhook(t, "labeled", nil)
	if got := f.gh.last(t); got.State != "failure" {
		t.Fatalf("hold present, GitHub still shows %s", got.State)
	}
}

// A hold event gives up while another evaluation is still writing "success".
func TestAgentReviewHoldDuringSlowWriteRemainsDue(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	pr, err := testHandler.Queries.GetGitHubPullRequestByID(t.Context(), parseUUID(f.prID))
	if err != nil {
		t.Fatal(err)
	}
	dbfx.Exec(t, `UPDATE agent_review_pass SET last_status_key = '' WHERE pull_request_id = $1`, f.prID)
	stall := make(chan struct{})
	f.gh.set(func(g *fakeReviewGitHub) { g.stallPost = stall })
	done := make(chan struct{})
	go func() {
		defer close(done)
		testHandler.evaluateAgentReview(context.Background(), pr, reviewHeadH)
	}()
	<-stall
	f.gh.set(func(g *fakeReviewGitHub) { g.labels = []string{"hold"} })
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	testHandler.evaluateAgentReview(ctx, pr, reviewHeadH)
	close(stall)
	<-done
	testHandler.RetryAgentReviews(t.Context())
	if got := f.gh.last(t); got.State != "failure" {
		t.Fatalf("hold present, GitHub still shows %s", got.State)
	}
}

func TestAgentReviewNewPassIsPostedAgain(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	before := f.gh.statusPosts.Load()
	f.recordPass(t, reviewHeadH, reviewBaseB)
	if f.gh.statusPosts.Load() != before+1 {
		t.Fatal("a new PASS posted no status")
	}
}

func TestAgentReviewDeletedRuntimeIsUnknownLab(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	dbfx.Task(t, f.authorID, testutil.Cols{"status": "completed", "started_at": reviewCommitTime.Add(-time.Second), "completed_at": reviewCommitTime.Add(time.Second), "issue_id": f.issueID, "runtime_id": uuid.NewString(),
		"originator_user_id": testUserID, "accountable_user_id": testUserID})
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State == "success" {
		t.Fatalf("author run with a deleted runtime approved: %s", out.Description)
	}
}

func TestAgentReviewAuthorCommitWindow(t *testing.T) {
	for _, tc := range []struct {
		name, reviewer, state, description string
		start, end, commitOffset           time.Duration
	}{
		{"historical same-lab run", "codex", "success", "PASS by openai", -8 * 24 * time.Hour, -7 * 24 * time.Hour, 0},
		{"later same-lab run", "codex", "success", "PASS by openai", time.Minute, 2 * time.Minute, 0},
		{"same-second run start", "codex", "failure", "openai also authored", 500 * time.Millisecond, time.Second, 0},
		{"rewrite preserves author date", "codex", "failure", "openai also authored", time.Minute, 2 * time.Minute, time.Minute},
		{"run between author and committer dates", "codex", "failure", "openai also authored", time.Minute, 2 * time.Minute, 3 * time.Minute},
		{"run after rewrite", "codex", "success", "PASS by openai", 3 * time.Minute, 4 * time.Minute, 2 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentReviewFixture(t, tc.reviewer)
			f.gh.set(func(g *fakeReviewGitHub) {
				g.commits = []any{reviewAuthorCommit(f.authorName+" (Multica)", reviewCommitTime, reviewCommitTime.Add(tc.commitOffset))}
			})
			dbfx.Task(t, f.authorID, testutil.Cols{"status": "completed", "started_at": reviewCommitTime.Add(tc.start),
				"completed_at": reviewCommitTime.Add(tc.end), "issue_id": f.issueID, "runtime_id": f.reviewerRuntime,
				"originator_user_id": testUserID, "accountable_user_id": testUserID})
			f.recordPass(t, reviewHeadH, reviewBaseB)
			wantReviewStatus(t, f.gh.last(t), reviewHeadH, tc.state, tc.description)
		})
	}
}

func TestAgentReviewRequiresEvidenceForEveryCommit(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		authoredAt, committedAt time.Time
	}{
		{"another commit outside all runs", reviewCommitTime.Add(time.Hour), reviewCommitTime.Add(time.Hour)},
		{"missing author date", time.Time{}, reviewCommitTime},
		{"missing committer date", reviewCommitTime, time.Time{}},
		{"committer date before author date", reviewCommitTime, reviewCommitTime.Add(-time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentReviewFixture(t, "codex")
			f.gh.set(func(g *fakeReviewGitHub) {
				name := f.authorName + " (Multica)"
				g.commits = []any{
					reviewAuthorCommit(name, reviewCommitTime, reviewCommitTime),
					reviewAuthorCommit(name, tc.authoredAt, tc.committedAt),
				}
			})
			f.recordPass(t, reviewHeadH, reviewBaseB)
			wantReviewStatus(t, f.gh.last(t), reviewHeadH, "failure", "lab unknown")
		})
	}
}

func TestAgentReviewResolvesParentAndUnlinkedRuns(t *testing.T) {
	for _, tc := range []struct {
		name, state, description string
		linkParent               bool
	}{
		{"direct parent", "success", "PASS by openai", true},
		{"unlinked issue in the same workspace", "success", "PASS by openai", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentReviewFixture(t, "codex")
			dbfx.Exec(t, `UPDATE agent_task_queue SET issue_id = $1 WHERE id = $2`, f.otherIssue, f.authorTaskID)
			if tc.linkParent {
				dbfx.Exec(t, `UPDATE issue SET parent_issue_id = $1 WHERE id = $2`, f.otherIssue, f.issueID)
			}
			f.recordPass(t, reviewHeadH, reviewBaseB)
			wantReviewStatus(t, f.gh.last(t), reviewHeadH, tc.state, tc.description)
		})
	}
}
