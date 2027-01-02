package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

const (
	reviewHeadH  = "1111111111111111111111111111111111111111"
	reviewHeadH2 = "2222222222222222222222222222222222222222"
	reviewBaseB  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	reviewBaseC  = "cccccccccccccccccccccccccccccccccccccccc"
)

var reviewCommitTime = time.Date(2025, time.January, 2, 12, 0, 0, 0, time.UTC)

func reviewAuthorCommit(name string, authoredAt, committedAt time.Time) map[string]any {
	author := map[string]any{"name": name}
	if !authoredAt.IsZero() {
		author["date"] = authoredAt
	}
	committer := map[string]any{}
	if !committedAt.IsZero() {
		committer["date"] = committedAt
	}
	return map[string]any{"commit": map[string]any{"author": author, "committer": committer}}
}

type postedReviewStatus struct{ SHA, State, Context, Description, TargetURL string }

// AgentReviewPassResponse is the PASS endpoint's reply.
type AgentReviewPassResponse struct {
	ReviewerLab string `json:"reviewer_lab"`
	State       string `json:"state"`
	Description string `json:"description"`
	Posted      bool   `json:"posted"`
}

// fakeReviewGitHub serves one PR, its files and commits, and records statuses.
type fakeReviewGitHub struct {
	mu                  sync.Mutex
	statusPerm          string
	opener              string
	head, base, baseRef string
	labels              []string
	files               []string
	authors             []string
	commits             []any
	objects             map[string]any
	failFiles           bool
	moveHeadAfter       int  // when set, move to H2 after this many PR reads
	labelLater          bool // the next PR read returns the labels, later reads add tier-2
	nullOnReread        bool
	failStatus          bool
	loseReply           bool          // accept status writes but answer 502
	stallPost           chan struct{} // the next status write waits for a receive, then a close
	etags               bool          // attach validators to PR reads
	nullLabels          bool          // the PR read returns "labels": null
	posted              []postedReviewStatus
	statusPosts         atomic.Int32
	calls               atomic.Int32 // every request, token mints included
	delay               atomic.Int64 // nanoseconds before each answer
	stallPath           atomic.Value // string: requests for this path get no answer until it changes
}

func (g *fakeReviewGitHub) set(f func(g *fakeReviewGitHub)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(g)
}

func (g *fakeReviewGitHub) last(t *testing.T) postedReviewStatus {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.posted) == 0 {
		t.Fatal("no agent-review status was posted")
	}
	return g.posted[len(g.posted)-1]
}

func (g *fakeReviewGitHub) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		write(w, map[string]any{"token": "ghs_review_fixture", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
			"permissions": map[string]string{"pull_requests": "read", "statuses": g.statusPerm}})
	})
	mux.HandleFunc("GET /rate_limit", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "6000")
		w.Header().Set("X-RateLimit-Remaining", "550")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		write(w, map[string]any{})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{n}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		labels := []map[string]string{}
		for _, l := range g.labels {
			labels = append(labels, map[string]string{"name": l})
		}
		var labelsJSON any = labels
		if g.nullLabels {
			labelsJSON = nil
		}
		write(w, map[string]any{"head": map[string]string{"sha": g.head}, "base": map[string]string{"sha": g.base, "ref": g.baseRef},
			"user":   map[string]string{"login": g.opener, "type": "User"},
			"labels": labelsJSON, "commits": max(len(g.authors), len(g.commits)), "changed_files": len(g.files)})
		if g.nullOnReread {
			g.nullLabels = true
		}
		if g.moveHeadAfter > 0 {
			g.moveHeadAfter--
			if g.moveHeadAfter == 0 {
				g.head = reviewHeadH2
			}
		}
		if g.labelLater {
			g.labels, g.labelLater = append(g.labels, "tier-2"), false
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{n}/files", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.failFiles {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		out := []map[string]string{}
		for _, f := range g.files {
			name, prev, _ := strings.Cut(f, "<-")
			out = append(out, map[string]string{"filename": name, "previous_filename": prev})
		}
		if r.URL.Query().Get("page") != "1" {
			out = out[:0]
		}
		write(w, out)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{n}/commits", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		out := []any{}
		for _, a := range g.authors {
			out = append(out, reviewAuthorCommit(a, reviewCommitTime, reviewCommitTime))
		}
		if g.commits != nil {
			out = g.commits
		}
		if r.URL.Query().Get("page") != "1" {
			out = out[:0]
		}
		write(w, out)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/{tail...}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if object, ok := g.objects[r.PathValue("tail")]; ok {
			write(w, object)
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("POST /repos/{owner}/{repo}/statuses/{sha}", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		g.mu.Lock()
		stall := g.stallPost
		g.stallPost = nil
		g.mu.Unlock()
		if stall != nil {
			stall <- struct{}{}
			<-stall
		}
		g.mu.Lock()
		g.statusPosts.Add(1)
		if g.failStatus {
			g.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		g.posted = append(g.posted, postedReviewStatus{SHA: r.PathValue("sha"), State: body["state"], Context: body["context"], Description: body["description"], TargetURL: body["target_url"]})
		lost := g.loseReply
		g.mu.Unlock()
		if lost {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusCreated)
		write(w, map[string]string{"state": body["state"]})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.calls.Add(1)
		for r.URL.Path == g.stallPath.Load() {
			select {
			case <-time.After(5 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		select {
		case <-time.After(time.Duration(g.delay.Load())):
		case <-r.Context().Done():
			return
		}
		g.mu.Lock()
		if g.etags && strings.Contains(r.URL.Path, "/pulls/") {
			w.Header().Set("ETag", `"fixture"`)
		}
		g.mu.Unlock()
		mux.ServeHTTP(w, r)
	})
}

type agentReviewFixture struct {
	gh                          *fakeReviewGitHub
	installationID              int64
	repo                        string
	issueID, prID, taskID       string
	reviewerID, authorName      string
	reviewerRuntime, otherIssue string
	owner                       string
	authorID, authorTaskID      string
}

// newAgentReviewFixture enables agent review, links a Tier 0-1 PR to an issue on which
// a Claude agent ran and authored its commit, and starts a reviewer run on that issue.
func newAgentReviewFixture(t *testing.T, reviewerProvider string) agentReviewFixture {
	t.Helper()
	return newAgentReviewFixtureForOwner(t, reviewerProvider, "acme")
}

func newAgentReviewFixtureForOwner(t *testing.T, reviewerProvider, owner string) agentReviewFixture {
	t.Helper()
	return newAgentReviewFixtureForRepo(t, reviewerProvider, owner, "agent-review-"+uuid.NewString()[:8])
}

func newAgentReviewFixtureForRepo(t *testing.T, reviewerProvider, owner, repo string) agentReviewFixture {
	t.Helper()
	if testHandler == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.AgentReviewStatus, true)
	suffix := uuid.NewString()[:8]
	f := agentReviewFixture{owner: owner, gh: &fakeReviewGitHub{statusPerm: "write", head: reviewHeadH, base: reviewBaseB, baseRef: "main", labels: []string{},
		files: []string{"docs/guide.md"}}, installationID: 77_000_000 + int64(uuid.New().ID()%1_000_000), repo: repo}
	f.authorName = "Author-" + suffix
	f.gh.authors = []string{f.authorName + " (Multica)"}
	srv := httptest.NewServer(f.gh.handler(t))
	t.Cleanup(srv.Close)
	_, key := generateTestRSAKeyPEM(t)
	prev := testHandler.PRRefresh
	testHandler.PRRefresh = ghsnapshot.NewManager(ghsnapshot.NewClient("424242", key, srv.URL, srv.Client()), testHandler.Queries, testPool, nil)
	t.Cleanup(func() { testHandler.PRRefresh = prev })

	ctx := context.Background()
	authorRuntime := dbfx.Runtime(t, "review-author-"+suffix, testutil.Cols{"provider": "claude"})
	f.authorID = dbfx.Agent(t, f.authorName, authorRuntime)
	f.reviewerRuntime = dbfx.Runtime(t, "review-reviewer-"+suffix, testutil.Cols{"provider": reviewerProvider})
	f.reviewerID = dbfx.Agent(t, "Reviewer-"+suffix, f.reviewerRuntime)
	f.issueID = dbfx.Issue(t, "agent review "+suffix)
	f.otherIssue = dbfx.Issue(t, "agent review other "+suffix)
	f.taskID = dbfx.Task(t, f.reviewerID, testutil.Cols{"status": "running", "issue_id": f.issueID, "runtime_id": f.reviewerRuntime,
		"originator_user_id": testUserID, "accountable_user_id": testUserID})
	f.authorTaskID = dbfx.Task(t, f.authorID, testutil.Cols{"status": "completed", "started_at": reviewCommitTime.Add(-time.Minute), "completed_at": reviewCommitTime.Add(time.Minute),
		"issue_id": f.issueID, "runtime_id": authorRuntime,
		"originator_user_id": testUserID, "accountable_user_id": testUserID})
	if _, err := testHandler.Queries.CreateGitHubInstallation(ctx, db.CreateGitHubInstallationParams{WorkspaceID: parseUUID(testWorkspaceID),
		InstallationID: f.installationID, AccountLogin: "acme-" + strings.TrimPrefix(repo, "agent-review-"), AccountType: "Organization"}); err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, `DELETE FROM github_installation WHERE installation_id = $1`, f.installationID)
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	pr, err := testHandler.Queries.UpsertGitHubPullRequest(ctx, db.UpsertGitHubPullRequestParams{WorkspaceID: parseUUID(testWorkspaceID),
		InstallationID: f.installationID, RepoOwner: owner, RepoName: f.repo, PrNumber: 7, Title: "docs", State: "open",
		HtmlUrl: "https://github.com/" + owner + "/" + f.repo + "/pull/7", HeadSha: reviewHeadH, PrCreatedAt: now, PrUpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	f.prID = uuidToString(pr.ID)
	dbfx.Cleanup(t, `DELETE FROM github_pull_request WHERE id = $1`, f.prID)
	dbfx.Cleanup(t, `DELETE FROM issue_pull_request WHERE pull_request_id = $1`, f.prID)
	dbfx.Cleanup(t, `DELETE FROM agent_review_pass WHERE pull_request_id = $1`, f.prID)
	dbfx.Cleanup(t, `DELETE FROM agent_review_verdict WHERE pull_request_id = $1`, f.prID)
	if _, err := testHandler.Queries.LinkIssueToPullRequestManually(ctx, db.LinkIssueToPullRequestManuallyParams{IssueID: parseUUID(f.issueID), PullRequestID: pr.ID}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f agentReviewFixture) passRequest(issueID, body string, taskToken bool) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/issues/"+issueID+"/pull-requests/"+f.prID+"/agent-review-pass", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-ID", testUserID)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	if taskToken {
		req.Header.Set("X-Actor-Source", "task_token")
		req.Header.Set("X-Agent-ID", f.reviewerID)
		req.Header.Set("X-Task-ID", f.taskID)
	}
	return withURLParams(req, "id", issueID, "prId", f.prID)
}

func (f agentReviewFixture) recordPass(t *testing.T, head, base string) AgentReviewPassResponse {
	t.Helper()
	body := fmt.Sprintf(`{"head_sha":%q,"base_sha":%q,"labels":[]}`, head, base)
	w := testutil.Call(t, testHandler.RecordAgentReviewPass, f.passRequest(f.issueID, body, true)).Want(http.StatusOK)
	var out AgentReviewPassResponse
	if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// webhook delivers a pull_request event for the fixture PR at the fake's head.
func (f agentReviewFixture) webhook(t *testing.T, action string, extra map[string]any) {
	t.Helper()
	const secret = "agent-review-secret"
	t.Setenv("GITHUB_WEBHOOK_SECRET", secret)
	f.gh.mu.Lock()
	head := f.gh.head
	f.gh.mu.Unlock()
	payload := map[string]any{"action": action,
		"pull_request": map[string]any{"number": 7, "html_url": "https://github.com/" + f.owner + "/" + f.repo + "/pull/7", "title": "docs", "state": "open",
			"created_at": "2026-12-21T00:00:00Z", "updated_at": "2026-12-21T00:00:00Z", "head": map[string]any{"ref": "docs", "sha": head},
			"user": map[string]any{"login": "bot"}},
		"repository": map[string]any{"name": f.repo, "owner": map[string]any{"login": f.owner}}, "installation": map[string]any{"id": f.installationID}}
	for k, v := range extra {
		payload[k] = v
	}
	raw, _ := json.Marshal(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	req := httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader(raw))
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	testutil.Call(t, testHandler.HandleGitHubWebhook, req).Want(http.StatusAccepted)
}

func wantReviewStatus(t *testing.T, got postedReviewStatus, sha, state, descPart string) {
	t.Helper()
	if got.SHA != sha || got.State != state || got.Context != "agent-review" || !strings.Contains(got.Description, descPart) ||
		!strings.HasPrefix(got.Description, "v1.1.0 ") || len([]rune(got.Description)) > 140 {
		t.Fatalf("status = %+v, want %s on %s containing %q", got, state, sha[:7], descPart)
	}
}

func TestAgentReviewTevoStatusDescription(t *testing.T) {
	for _, tc := range []struct {
		name, head, base, provider, state, description string
	}{
		{"current PASS", reviewHeadH, reviewBaseB, "codex", "success", "Review passed"},
		{"missing provenance", reviewHeadH, reviewBaseB, "codex", "pending", "Review pending"},
		{"same lab", reviewHeadH, reviewBaseB, "claude", "failure", "Review blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentReviewFixtureForOwner(t, tc.provider, "tevo-studio")
			if tc.state != "pending" {
				seedBoardReviewProvenance(t, f, tc.provider)
			}
			out := f.recordPass(t, tc.head, tc.base)
			status := f.gh.last(t)
			if !out.Posted || out.State != tc.state || status.State != tc.state ||
				status.SHA != reviewHeadH || status.Context != "agent-review" || status.Description != tc.description {
				t.Fatalf("GitHub status = %+v (response %+v), want %s with description %q", status, out, tc.state, tc.description)
			}
			if out.ReviewerLab == "" || out.Description == status.Description {
				t.Fatalf("board response lost review details: %+v", out)
			}
		})
	}
}

func seedBoardReviewProvenance(t *testing.T, f agentReviewFixture, provider string) {
	t.Helper()
	model := "gpt-review"
	if provider == "claude" {
		model = "claude-review"
	}
	putQueueReceipt(t, f.taskID, f.issueID, model)
	putQueueReceipt(t, f.authorTaskID, f.issueID, "claude-author")
}

func TestAgentReviewBoardEvidence(t *testing.T) {
	f := newAgentReviewFixtureForOwner(t, "codex", "tevo-studio")
	read := func(want string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/?repo=tevo-studio/"+f.repo+"&number=7&head="+reviewHeadH+"&base="+reviewBaseB, nil)
		req.Header.Set("X-User-ID", testUserID)
		req.Header.Set("X-Workspace-ID", testWorkspaceID)
		w := testutil.Call(t, testHandler.ReadBoardAgentReview, withURLParams(req, "id", f.issueID)).Want(http.StatusOK)
		var result struct{ State string }
		if err := json.NewDecoder(w.Body).Decode(&result); err != nil || result.State != want {
			t.Fatalf("board decision = %+v, err = %v, want %s", result, err, want)
		}
	}
	read("pending")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	read("pending") // A PASS without run receipts is pending.
	seedBoardReviewProvenance(t, f, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	read("success")
	f.gh.set(func(g *fakeReviewGitHub) { g.head = reviewHeadH2 })
	read("pending")
	f.gh.set(func(g *fakeReviewGitHub) { g.head, g.base = reviewHeadH, reviewBaseC })
	read("pending")
	f.gh.set(func(g *fakeReviewGitHub) { g.base, g.labels = reviewBaseB, []string{"tier-2"} })
	read("pending")
	f.gh.set(func(g *fakeReviewGitHub) { g.labels = []string{} })
	read("success")
	body := fmt.Sprintf(`{"verdict":"CHANGES","head_sha":%q,"base_sha":%q,"labels":[]}`, reviewHeadH, reviewBaseB)
	testutil.Call(t, testHandler.RecordAgentReviewPass, f.passRequest(f.issueID, body, true)).Want(http.StatusOK)
	read("failure")
	legacy, err := testHandler.Queries.GetAgentReviewPass(t.Context(), db.GetAgentReviewPassParams{
		WorkspaceID: parseUUID(testWorkspaceID), PullRequestID: parseUUID(f.prID),
	})
	if err != nil || legacy.HeadSha != "" {
		t.Errorf("legacy PASS head after CHANGES = %q, err = %v", legacy.HeadSha, err)
	}
	issue, err := testHandler.Queries.GetIssue(t.Context(), parseUUID(f.issueID))
	if err != nil {
		t.Fatal(err)
	}
	task, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(f.taskID))
	if err != nil {
		t.Fatal(err)
	}
	pack, err := testHandler.firstTurnPack(t.Context(), &task, issue, json.RawMessage(`{"id":"issue"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(pack.PullRequests) != 1 || pack.PullRequests[0]["last_pass"] != "CHANGES" || pack.PullRequests[0]["verdict_sha"] != reviewHeadH {
		t.Errorf("start pack after CHANGES = %+v", pack.PullRequests)
	}
	if got := f.gh.last(t); got.State != "failure" || got.Description != "Review blocked" {
		t.Fatalf("CHANGES did not replace the neutral status: %+v", got)
	}

	f.recordPass(t, reviewHeadH, reviewBaseB)
	f.webhook(t, "converted_to_draft", map[string]any{"pull_request": map[string]any{
		"number": 7, "title": "docs", "state": "open", "draft": true, "head": map[string]string{"sha": reviewHeadH},
		"created_at": reviewCommitTime.Format(time.RFC3339), "updated_at": time.Now().UTC().Format(time.RFC3339),
	}})
	read("pending")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	read("success")
	dbfx.Exec(t, "DELETE FROM issue_pull_request WHERE issue_id = $1 AND pull_request_id = $2", f.issueID, f.prID)
	read("pending")
}

func TestAgentReviewPassThenTier2LabelFails(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State != "success" || !out.Posted || out.ReviewerLab != "openai" {
		t.Fatalf("PASS response = %+v, want posted success by openai", out)
	}
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "success", "PASS by openai")

	f.gh.set(func(g *fakeReviewGitHub) { g.labels = []string{"hold"} })
	f.webhook(t, "labeled", nil)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "failure", "hold")

	f.gh.set(func(g *fakeReviewGitHub) { g.labels = []string{} })
	f.webhook(t, "unlabeled", nil)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "success", "PASS by openai")
}

func TestAgentReviewMergeGateBelowWriteHeadroom(t *testing.T) {
	t.Setenv("GITHUB_API_HEADROOM_FLOOR", "600")
	probe := func(t *testing.T, f agentReviewFixture) {
		t.Helper()
		var result map[string]any
		if err := testHandler.PRRefresh.Client().GetFreshJSON(t.Context(), f.installationID, "/rate_limit", &result); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("cold PASS posts success", func(t *testing.T) {
		f := newAgentReviewFixture(t, "codex")
		probe(t, f)
		if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State != "success" || !out.Posted {
			t.Fatalf("PASS below floor = %+v, want posted success", out)
		}
		wantReviewStatus(t, f.gh.last(t), reviewHeadH, "success", "PASS by openai")
	})

	t.Run("hold invalidates warm PASS", func(t *testing.T) {
		f := newAgentReviewFixture(t, "codex")
		f.gh.set(func(g *fakeReviewGitHub) { g.etags = true })
		f.recordPass(t, reviewHeadH, reviewBaseB)
		wantReviewStatus(t, f.gh.last(t), reviewHeadH, "success", "PASS by openai")

		probe(t, f)
		f.gh.set(func(g *fakeReviewGitHub) { g.labels = []string{"hold"} })
		f.webhook(t, "labeled", nil)
		wantReviewStatus(t, f.gh.last(t), reviewHeadH, "failure", "hold")
	})
}

func TestAgentReviewBaseEditAtSameHeadTurnsPending(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	f.gh.set(func(g *fakeReviewGitHub) { g.baseRef = "release" })
	f.webhook(t, "edited", map[string]any{"changes": map[string]any{"base": map[string]any{"ref": map[string]any{"from": "main"}}}})
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "pending", "another head, base or label set")

	// A title edit can unlink the PR, so it is checked again and stays pending.
	f.webhook(t, "edited", map[string]any{"changes": map[string]any{"title": map[string]any{"from": "old"}}})
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "pending", "another head, base or label set")
}

func TestAgentReviewNewHeadGetsNoCarriedOverSuccess(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	f.gh.set(func(g *fakeReviewGitHub) { g.head = reviewHeadH2 })
	f.webhook(t, "synchronize", nil)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH2, "pending", "review 2222222 again")

	// An unreadable PR turns the event's head pending instead of keeping a success.
	f.gh.set(func(g *fakeReviewGitHub) { g.head, g.failFiles = reviewHeadH, true })
	f.webhook(t, "reopened", nil)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "pending", "unreadable")
}

func TestAgentReviewHeadMovingWhileReadTurnsPending(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.gh.set(func(g *fakeReviewGitHub) { g.moveHeadAfter = 2 })
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State != "pending" {
		t.Fatalf("PASS while the head moved = %+v, want pending", out)
	}
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "pending", "unreadable")
}

func TestAgentReviewSameLabReviewerFails(t *testing.T) {
	f := newAgentReviewFixture(t, "claude")
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State != "failure" {
		t.Fatalf("same-lab PASS state = %q, want failure", out.State)
	}
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "failure", "anthropic also authored")
}

func TestAgentReviewUnmappedAuthorFails(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.gh.set(func(g *fakeReviewGitHub) { g.authors = append(g.authors, "Some Human") })
	f.recordPass(t, reviewHeadH, reviewBaseB)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "failure", "lab unknown")
}

func TestAgentReviewTier2RenameIsAdvisory(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.gh.set(func(g *fakeReviewGitHub) { g.files = []string{"docs/notes.md<-server/migrations/001_init.up.sql"} })
	f.recordPass(t, reviewHeadH, reviewBaseB)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "success", "Tier 2")
}

func TestAgentReviewWithoutStatusesWritePostsNothing(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.gh.set(func(g *fakeReviewGitHub) { g.statusPerm = "read" })
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	agentReviewNoWrite = sync.Once{}
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.Posted {
		t.Fatalf("PASS response = %+v, want nothing posted", out)
	}
	f.webhook(t, "synchronize", nil)
	if n := f.gh.statusPosts.Load(); n != 0 {
		t.Fatalf("posted %d statuses without statuses:write", n)
	}
	// Two evaluations ran; the missing permission is reported once.
	if n := strings.Count(logs.String(), "lacks statuses:write"); n != 1 {
		t.Fatalf("logged the missing statuses:write %d times, want 1", n)
	}
}

func TestAgentReviewPassRefusesMembersAndForgedRequests(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	good := fmt.Sprintf(`{"head_sha":%q,"base_sha":%q,"labels":[]}`, reviewHeadH, reviewBaseB)
	cases := []struct {
		name string
		req  *http.Request
		want int
	}{
		{"member", f.passRequest(f.issueID, good, false), http.StatusForbidden},
		{"forged reviewer lab", f.passRequest(f.issueID, strings.Replace(good, `"labels"`, `"reviewer_lab":"google","labels"`, 1), true), http.StatusBadRequest},
		{"missing labels", f.passRequest(f.issueID, strings.Replace(good, `,"labels":[]`, ``, 1), true), http.StatusBadRequest},
		{"short head", f.passRequest(f.issueID, strings.Replace(good, reviewHeadH, "1111111", 1), true), http.StatusBadRequest},
		{"run on another issue", f.passRequest(f.otherIssue, good, true), http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			testutil.Call(t, testHandler.RecordAgentReviewPass, c.req).Want(c.want)
		})
	}
	// The run's issue is linked, but a PR linked elsewhere is not found.
	dbfx.Exec(t, `UPDATE agent_task_queue SET issue_id = $1 WHERE id = $2`, f.otherIssue, f.taskID)
	testutil.Call(t, testHandler.RecordAgentReviewPass, f.passRequest(f.otherIssue, good, true)).Want(http.StatusNotFound)
	if n := f.gh.statusPosts.Load(); n != 0 {
		t.Fatalf("refused requests posted %d statuses", n)
	}
	var count int
	testPool.QueryRow(context.Background(), `SELECT count(*) FROM agent_review_pass WHERE pull_request_id = $1`, f.prID).Scan(&count)
	if count != 0 {
		t.Fatalf("refused requests stored %d PASS rows", count)
	}
}

// Round-1 review findings on #57: each case below posted success before the fix.

func TestAgentReviewUnknownOrMovingLabelsNeverSucceed(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.gh.set(func(g *fakeReviewGitHub) { g.nullLabels = true })
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State == "success" {
		t.Fatalf("null PR labels: %+v, want no success", out)
	}
	f.gh.set(func(g *fakeReviewGitHub) { g.nullLabels, g.labelLater = false, true })
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State == "success" {
		t.Fatalf("tier-2 added while reading: %+v, want no success", out)
	}
	f.gh.set(func(g *fakeReviewGitHub) { g.labels = []string{} })
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State != "success" {
		t.Fatalf("valid control: %+v, want success", out)
	}
}

func TestAgentReviewAuthorLabComesFromTheAuthorsRuns(t *testing.T) {
	f := newAgentReviewFixture(t, "claude")
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State != "failure" {
		t.Fatalf("same-lab PASS: %+v, want failure", out)
	}
	// Moving the author agent to a Codex runtime does not change who wrote the commit.
	codex := dbfx.Runtime(t, "review-author-codex-"+uuid.NewString()[:8], testutil.Cols{"provider": "codex"})
	dbfx.Exec(t, `UPDATE agent SET runtime_id = $1 WHERE id = $2`, codex, f.authorID)
	f.webhook(t, "reopened", nil)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "failure", "anthropic also authored")

	// An author with no matching run has unknown provenance.
	g := newAgentReviewFixture(t, "codex")
	dbfx.Exec(t, `DELETE FROM agent_task_queue WHERE id = $1`, g.authorTaskID)
	g.recordPass(t, reviewHeadH, reviewBaseB)
	wantReviewStatus(t, g.gh.last(t), reviewHeadH, "failure", "lab unknown")
}

func TestAgentReviewUnlinkClearsSuccess(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "success", "PASS by openai")
	req := httptest.NewRequest(http.MethodDelete, "/api/issues/"+f.issueID+"/pull-requests/"+f.prID, nil)
	req.Header.Set("X-User-ID", testUserID)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	testutil.Call(t, testHandler.UnlinkIssuePullRequest, withURLParams(req, "id", f.issueID, "prId", f.prID)).Want(http.StatusOK)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "pending", "unlinked")
	dbfx.Exec(t, `INSERT INTO issue_pull_request (issue_id, pull_request_id, linked_by_type) VALUES ($1, $2, 'member')`, f.issueID, f.prID)
	f.webhook(t, "reopened", nil)
	if got := f.gh.last(t); got.State == "success" {
		t.Fatalf("relinking reused the cleared PASS: %+v", got)
	}
}

func TestAgentReviewSharedInstallationWithholdsSuccess(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	if _, err := testHandler.Queries.CreateGitHubInstallation(context.Background(), db.CreateGitHubInstallationParams{WorkspaceID: parseUUID(dbfx.Workspace(t, "Shared install", "agent-review-shared-"+uuid.NewString()[:8])),
		InstallationID: f.installationID, AccountLogin: "acme-shared", AccountType: "Organization"}); err != nil {
		t.Fatal(err)
	}
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State == "success" {
		t.Fatalf("installation bound to two workspaces: %+v, want no success", out)
	}
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "pending", "several workspaces")
}

// Only an explicit boolean FF_AGENT_REVIEW_STATUS turns agent review on. Unset, off, or any
// other value refuses PASS recording and skips webhooks and unlink without one GitHub App
// call, even when an unstarted author task would pass. FF_AGENT_REVIEW_STATUS=true then
// evaluates the stored PASS on the next webhook.
func TestAgentReviewDisabledMakesNoGitHubAppCalls(t *testing.T) {
	useEnvFlags := func(t *testing.T, value string, set bool) {
		t.Setenv("FF_AGENT_REVIEW_STATUS", value)
		if !set {
			os.Unsetenv("FF_AGENT_REVIEW_STATUS")
		}
		flags, err := featureflag.NewServiceFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		prev := testHandler.FeatureFlags
		testHandler.FeatureFlags = flags
		t.Cleanup(func() { testHandler.FeatureFlags = prev })
	}
	for _, value := range []string{"", "off", "false", "disabled", "flase"} {
		t.Run("value="+value, func(t *testing.T) {
			f := newAgentReviewFixture(t, "codex")
			dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'queued', started_at = NULL WHERE id = $1`, f.authorTaskID)
			f.recordPass(t, reviewHeadH, reviewBaseB)
			useEnvFlags(t, value, value != "")
			before := f.gh.calls.Load()
			body := fmt.Sprintf(`{"head_sha":%q,"base_sha":%q,"labels":[]}`, reviewHeadH, reviewBaseB)
			testutil.Call(t, testHandler.RecordAgentReviewPass, f.passRequest(f.issueID, body, true)).Want(http.StatusForbidden)
			f.webhook(t, "synchronize", nil)
			testHandler.RetryAgentReviews(context.Background())
			req := httptest.NewRequest(http.MethodDelete, "/api/issues/"+f.issueID+"/pull-requests/"+f.prID, nil)
			req.Header.Set("X-User-ID", testUserID)
			req.Header.Set("X-Workspace-ID", testWorkspaceID)
			testutil.Call(t, testHandler.UnlinkIssuePullRequest, withURLParams(req, "id", f.issueID, "prId", f.prID)).Want(http.StatusOK)
			if n := f.gh.calls.Load() - before; n != 0 {
				t.Fatalf("FF_AGENT_REVIEW_STATUS=%q made %d GitHub App calls", value, n)
			}
			useEnvFlags(t, "true", true) // control
			f.webhook(t, "synchronize", nil)
			wantReviewStatus(t, f.gh.last(t), reviewHeadH, "pending", "unlinked")
		})
	}
}

func TestAgentReviewActivationWrongWorkspace(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	dbfx.Exec(t, `UPDATE github_installation SET workspace_id = $1 WHERE installation_id = $2`, f.otherWorkspace(t), f.installationID)
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State == "success" {
		t.Fatal("wrong workspace approved")
	}
}
func (f agentReviewFixture) otherWorkspace(t *testing.T) string {
	return dbfx.Workspace(t, "Other review workspace", "review-other-"+uuid.NewString()[:8])
}
func TestAgentReviewActivationNullLabelsOnReread(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.gh.set(func(g *fakeReviewGitHub) { g.nullOnReread = true })
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State == "success" {
		t.Fatal("null reread approved")
	}
}
func TestAgentReviewActivationUnstartedAuthor(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'queued', started_at = NULL WHERE id = $1`, f.authorTaskID)
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State == "success" {
		t.Fatal("unstarted author approved")
	}
}
func TestAgentReviewActivationRevocationSurvives503(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	f.gh.set(func(g *fakeReviewGitHub) { g.failStatus = true })
	dbfx.Exec(t, `DELETE FROM issue_pull_request WHERE issue_id = $1 AND pull_request_id = $2`, f.issueID, f.prID)
	pr, err := testHandler.Queries.GetGitHubPullRequestByID(context.Background(), parseUUID(f.prID))
	if err != nil {
		t.Fatal(err)
	}
	testHandler.evaluateAgentReview(context.Background(), pr, reviewHeadH)
	dbfx.Exec(t, `INSERT INTO issue_pull_request (issue_id, pull_request_id, linked_by_type) VALUES ($1, $2, 'member')`, f.issueID, f.prID)
	f.gh.set(func(g *fakeReviewGitHub) { g.failStatus = false })
	testHandler.evaluateAgentReview(context.Background(), pr, reviewHeadH)
	if got := f.gh.last(t); got.State == "success" {
		t.Fatal("revoked PASS resurrected after 503")
	}
}

func TestAgentReviewRetryAndCleanSession(t *testing.T) {
	f := newAgentReviewFixture(t, "claude")
	body := fmt.Sprintf(`{"head_sha":%q,"base_sha":%q,"labels":[],"same_lab_clean_session_reason":"other lab unavailable"}`, reviewHeadH, reviewBaseB)
	testutil.Call(t, testHandler.RecordAgentReviewPass, f.passRequest(f.issueID, body, true)).Want(http.StatusBadRequest)
	dbfx.Exec(t, `UPDATE agent_task_queue SET force_fresh_session = true, started_at = $2 WHERE id = $1`, f.taskID, reviewCommitTime.Add(-time.Minute))
	if err := testHandler.Queries.UpsertTaskContextReceipt(context.Background(), db.UpsertTaskContextReceiptParams{
		TaskID: parseUUID(f.taskID), WorkspaceID: parseUUID(testWorkspaceID), IssueID: parseUUID(f.issueID),
		Receipt: []byte(`{"schema_version":1,"runtime":"claude","resumed_session":false}`),
	}); err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, "DELETE FROM task_context_receipt WHERE task_id = $1", f.taskID)

	f.gh.set(func(g *fakeReviewGitHub) { g.failStatus = true })
	w := testutil.Call(t, testHandler.RecordAgentReviewPass, f.passRequest(f.issueID, body, true)).Want(http.StatusOK)
	var out AgentReviewPassResponse
	json.NewDecoder(w.Body).Decode(&out)
	if out.Posted {
		t.Fatal("503 reported as posted")
	}
	f.gh.set(func(g *fakeReviewGitHub) { g.failStatus = false })
	dbfx.Exec(t, `UPDATE agent_review_pass SET retry_at = now() WHERE pull_request_id = $1`, f.prID)
	testHandler.RetryAgentReviews(context.Background())
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "success", "PASS by anthropic")
	// Even a fresh session cannot approve the reviewer's own commit.
	f.gh.set(func(g *fakeReviewGitHub) {
		g.authors = []string{"Display (Reviewer-" + strings.TrimPrefix(f.authorName, "Author-") + ") (Multica)"}
	})
	dbfx.Exec(t, `UPDATE agent_review_pass SET retry_at = now() WHERE pull_request_id = $1`, f.prID)
	testHandler.RetryAgentReviews(context.Background())
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "failure", "authored")
}

// A rerun's enqueue flag is not proof that the provider started a clean session.
func TestAgentReviewCleanSessionUsesDaemonReceipt(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		force, resumed, receipt bool
		want                    int
	}{
		{"resumed rerun", true, true, true, http.StatusBadRequest},
		{"fresh workflow", false, false, true, http.StatusOK},
		{"missing receipt", true, false, false, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentReviewFixture(t, "claude")
			dbfx.Exec(t, "UPDATE agent_task_queue SET force_fresh_session = $2, started_at = now() WHERE id = $1", f.taskID, tc.force)
			if tc.receipt {
				payload, _ := json.Marshal(map[string]any{"schema_version": 1, "runtime": "claude", "resumed_session": tc.resumed})
				if err := testHandler.Queries.UpsertTaskContextReceipt(context.Background(), db.UpsertTaskContextReceiptParams{
					TaskID: parseUUID(f.taskID), WorkspaceID: parseUUID(testWorkspaceID), IssueID: parseUUID(f.issueID), Receipt: payload,
				}); err != nil {
					t.Fatal(err)
				}
				dbfx.Cleanup(t, "DELETE FROM task_context_receipt WHERE task_id = $1", f.taskID)
			}
			body := fmt.Sprintf(`{"head_sha":%q,"base_sha":%q,"labels":[],"same_lab_clean_session_reason":"other lab unavailable"}`, reviewHeadH, reviewBaseB)
			w := testutil.Call(t, testHandler.RecordAgentReviewPass, f.passRequest(f.issueID, body, true)).Want(tc.want)
			if tc.want == http.StatusOK {
				var out AgentReviewPassResponse
				if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
					t.Fatal(err)
				}
				if !out.Posted || out.State != "success" {
					t.Fatalf("fresh workflow PASS = %+v", out)
				}
			} else {
				var count int
				dbfx.QueryRow(t, "SELECT count(*) FROM agent_review_pass WHERE pull_request_id = $1", f.prID).Scan(&count)
				if count != 0 {
					t.Fatal("rejected session stored a PASS")
				}
			}
		})
	}
}

func TestAgentReviewManagedAuthorName(t *testing.T) {
	for _, tc := range []struct {
		name, state        string
		unknown, ambiguous bool
	}{
		{name: "unique decorated name", state: "success"},
		{name: "unknown agent", state: "failure", unknown: true},
		{name: "ambiguous even without another run", state: "failure", ambiguous: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentReviewFixture(t, "codex")
			name := f.authorName
			if tc.unknown {
				name = "Unknown-" + name
			}
			decorated := "Display (" + name + ")"
			if tc.ambiguous {
				dbfx.Agent(t, decorated, f.reviewerRuntime)
			}
			f.gh.set(func(g *fakeReviewGitHub) { g.authors = []string{decorated + " (Multica)"} })
			f.recordPass(t, reviewHeadH, reviewBaseB)
			if got := f.gh.last(t); got.State != tc.state {
				t.Fatalf("status = %+v, want %s", got, tc.state)
			}
		})
	}
}

func TestAgentReviewGitHubBaseMerge(t *testing.T) {
	t.Setenv("GITHUB_APP_SLUG", "acme-app")
	for _, tc := range []struct {
		name, state                   string
		edited, unrelated, unverified bool
		carry, conflict, forcePush    bool
		humanMerge                    bool
	}{
		{name: "clean overlapping file", state: "success"},
		{name: "edited work in merge", state: "failure", edited: true},
		{name: "human clean merge", state: "success", humanMerge: true},
		{name: "human merge with edits", state: "failure", humanMerge: true, edited: true},
		{name: "second parent outside base", state: "failure", unrelated: true},
		{name: "unverified bot commit", state: "failure", unverified: true},
		{name: "carried clean merge", state: "success", carry: true},
		{name: "carried merge with extra edit", state: "pending", carry: true, edited: true},
		{name: "carried manually resolved conflict", state: "pending", carry: true, conflict: true},
		{name: "rewritten first parent", state: "pending", carry: true, forcePush: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentReviewFixture(t, "codex")
			if tc.humanMerge {
				f = newAgentReviewFixtureForRepo(t, "codex", "cheese-work", "re-multica")
			}
			oid := func(c string) string { return strings.Repeat(c, 40) }
			ancestor, baseParent, headParent := oid("3"), oid("4"), oid("5")
			if tc.carry {
				f.recordPass(t, reviewHeadH, reviewBaseB)
				if !tc.forcePush {
					headParent = reviewHeadH
				}
			}
			ancestorTree, baseTree, headTree, mergedTree := oid("6"), oid("7"), oid("8"), oid("9")
			ancestorBlob, baseBlob, headBlob, mergedBlob := oid("a"), oid("b"), oid("c"), oid("d")
			tree := func(sha, blob string) map[string]any {
				return map[string]any{"sha": sha, "truncated": false, "tree": []any{
					map[string]string{"path": "docs/guide.md", "mode": "100644", "type": "blob", "sha": blob},
				}}
			}
			blob := func(sha, body string) map[string]any {
				return map[string]any{"sha": sha, "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(body)), "size": len(body)}
			}
			common := "top\nkeep 1\nkeep 2\nbottom\n"
			incoming := "top\nkeep 1\nkeep 2\nnew bottom\n"
			head := "new top\nkeep 1\nkeep 2\nbottom\n"
			merged := "new top\nkeep 1\nkeep 2\nnew bottom\n"
			if tc.conflict {
				incoming = "incoming top\nkeep 1\nkeep 2\nbottom\n"
			}
			if tc.edited {
				merged += "extra edit\n"
			}
			ancestorOnBase := baseParent
			if tc.unrelated {
				ancestorOnBase = ancestor
			}
			f.gh.set(func(g *fakeReviewGitHub) {
				if tc.carry {
					g.head = reviewHeadH2
				}
				g.commits = []any{
					reviewAuthorCommit(f.authorName+" (Multica)", reviewCommitTime, reviewCommitTime),
					map[string]any{
						"sha": g.head, "author": map[string]string{"login": "acme-app[bot]", "type": "Bot"},
						"committer": map[string]string{"login": "web-flow"},
						"parents":   []any{map[string]string{"sha": headParent}, map[string]string{"sha": baseParent}},
						"commit": map[string]any{
							"author": map[string]string{"name": "acme-app[bot]"}, "tree": map[string]string{"sha": mergedTree},
							"verification": map[string]any{"verified": !tc.unverified},
						},
					},
				}
				if tc.humanMerge {
					g.opener = "orca-author"
					merge := g.commits[1].(map[string]any)
					merge["author"] = map[string]string{"type": "User", "login": g.opener}
					merge["commit"].(map[string]any)["author"] = map[string]string{"name": "Orca author"}
				}
				g.objects = map[string]any{
					"compare/" + baseParent + "..." + reviewBaseB: map[string]any{"merge_base_commit": map[string]string{"sha": ancestorOnBase}},
					"compare/" + headParent + "..." + baseParent:  map[string]any{"merge_base_commit": map[string]any{"sha": ancestor, "commit": map[string]any{"tree": map[string]string{"sha": ancestorTree}}}},
					"git/commits/" + headParent:                   map[string]any{"sha": headParent, "tree": map[string]string{"sha": headTree}},
					"git/commits/" + baseParent:                   map[string]any{"sha": baseParent, "tree": map[string]string{"sha": baseTree}},
					"git/trees/" + ancestorTree:                   tree(ancestorTree, ancestorBlob),
					"git/trees/" + baseTree:                       tree(baseTree, baseBlob),
					"git/trees/" + headTree:                       tree(headTree, headBlob),
					"git/trees/" + mergedTree:                     tree(mergedTree, mergedBlob),
					"git/blobs/" + ancestorBlob:                   blob(ancestorBlob, common),
					"git/blobs/" + baseBlob:                       blob(baseBlob, incoming),
					"git/blobs/" + headBlob:                       blob(headBlob, head),
					"git/blobs/" + mergedBlob:                     blob(mergedBlob, merged),
				}
			})
			if tc.carry {
				f.webhook(t, "synchronize", nil)
				if tc.state == "success" {
					got := f.gh.last(t)
					wantReviewStatus(t, got, reviewHeadH2, "success", "carried from "+reviewHeadH[:7])
					if want := "https://github.com/acme/" + f.repo + "/pull/7"; got.TargetURL != want {
						t.Fatalf("status target = %q, want %q", got.TargetURL, want)
					}
				}
			} else {
				f.recordPass(t, reviewHeadH, reviewBaseB)
			}
			if got := f.gh.last(t); got.State != tc.state {
				t.Fatalf("status = %+v, want %s", got, tc.state)
			}
		})
	}
}

func TestProviderLimitCancelledRunAddsNoAuthor(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	dbfx.Task(t, f.authorID, testutil.Cols{"status": "cancelled", "started_at": nil, "completed_at": reviewCommitTime.Add(time.Minute), "issue_id": f.issueID, "runtime_id": f.reviewerRuntime})
	if out := f.recordPass(t, reviewHeadH, reviewBaseB); out.State != "success" {
		t.Fatalf("unstarted author: %+v", out)
	}
}

func TestAgentReviewBaseAdvanceAtSameHead(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	f.gh.set(func(g *fakeReviewGitHub) {
		g.base = reviewBaseC
		g.objects = map[string]any{
			"compare/" + reviewBaseB + "..." + reviewBaseC: map[string]any{
				"merge_base_commit": map[string]string{"sha": reviewBaseB},
			},
		}
	})
	f.webhook(t, "edited", nil)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "success", "PASS by openai")
	f.gh.set(func(g *fakeReviewGitHub) {
		g.objects["compare/"+reviewBaseB+"..."+reviewBaseC] = map[string]any{
			"merge_base_commit": map[string]string{"sha": reviewHeadH2},
		}
	})
	f.webhook(t, "edited", nil)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "pending", "another head, base or label set")
}

func TestAgentReviewRetriesUnreadableCarryCompare(t *testing.T) {
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	f.gh.set(func(g *fakeReviewGitHub) {
		g.base = reviewBaseC
	})
	f.webhook(t, "edited", nil)
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "pending", "Pull request state unreadable")

	f.gh.set(func(g *fakeReviewGitHub) {
		g.objects = map[string]any{
			"compare/" + reviewBaseB + "..." + reviewBaseC: map[string]any{
				"merge_base_commit": map[string]string{"sha": reviewBaseB},
			},
		}
	})
	// Advance the retry clock only if the failed read scheduled a retry.
	dbfx.Exec(t, `UPDATE agent_review_pass SET retry_at = now() WHERE pull_request_id = $1 AND retry_at < 'infinity'`, f.prID)
	testHandler.RetryAgentReviews(t.Context())
	wantReviewStatus(t, f.gh.last(t), reviewHeadH, "success", "PASS by openai")
}

func TestAgentReviewDeclaredAuthor(t *testing.T) {
	for _, tc := range []struct {
		name, provider, model, accountType string
		verified, managed                  bool
		want, description                  string
	}{
		{"independent", "codex", "claude-opus", "User", true, false, "success", "anthropic (declared)"},
		{"same lab", "claude", "claude-opus", "User", true, false, "failure", "also authored"},
		{"unknown", "codex", "unknown", "User", true, false, "failure", "lab unknown"},
		{"missing", "codex", "", "User", true, false, "failure", "lab unknown"},
		{"unverified", "codex", "claude-opus", "User", false, false, "failure", "lab unknown"},
		{"app commit on human PR", "codex", "claude-opus", "Bot", true, false, "failure", "lab unknown"},
		{"managed evidence wins", "claude", "gpt-6", "User", true, true, "failure", "also authored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentReviewFixtureForRepo(t, tc.provider, "cheese-work", "re-multica")
			name := "Orca author"
			if tc.managed {
				name = f.authorName + " (Multica)"
			}
			commit := reviewAuthorCommit(name, reviewCommitTime, reviewCommitTime)
			account := map[string]string{"login": "orca-author", "type": tc.accountType}
			commit["sha"], commit["author"], commit["committer"] = reviewHeadH, account, account
			git := commit["commit"].(map[string]any)
			git["verification"] = map[string]bool{"verified": tc.verified}
			if tc.model != "" {
				git["message"] = "Change documentation\n\nAgent-Model: " + tc.model
			}
			f.gh.set(func(g *fakeReviewGitHub) {
				g.opener, g.commits = "orca-author", []any{commit}
			})
			out := f.recordPass(t, reviewHeadH, reviewBaseB)
			if out.State != tc.want || !out.Posted {
				t.Fatalf("PASS response = %+v, want posted %s", out, tc.want)
			}
			wantReviewStatus(t, f.gh.last(t), reviewHeadH, tc.want, tc.description)
		})
	}
}
