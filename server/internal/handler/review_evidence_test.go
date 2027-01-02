package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type reviewEvidenceFixture struct {
	gh     *fakeReviewGitHub
	client *ghsnapshot.Client
	pr     db.GithubPullRequest
	store  *reviewEvidenceStore
}

func newReviewEvidenceFixture(t *testing.T, merges int) reviewEvidenceFixture {
	t.Helper()
	t.Setenv("GITHUB_APP_SLUG", "acme-app")
	f := reviewEvidenceFixture{gh: &fakeReviewGitHub{statusPerm: "write", head: reviewHeadH, base: reviewBaseB, labels: []string{}, files: []string{"docs/guide.md"},
		commits: []any{reviewAuthorCommit("Author (Multica)", reviewCommitTime, reviewCommitTime)}}, store: newReviewEvidenceStore()}
	addReviewBaseMerges(f.gh, merges)
	srv := httptest.NewServer(f.gh.handler(t))
	t.Cleanup(srv.Close)
	_, key := generateTestRSAKeyPEM(t)
	f.client = ghsnapshot.NewClient("424242", key, srv.URL, srv.Client())
	f.pr = db.GithubPullRequest{ID: parseUUID(uuid.NewString()), RepoOwner: "acme", RepoName: "evidence", PrNumber: 7, InstallationID: 7}
	// Mint the token first, so that the counts hold evidence reads only.
	if _, err := readAgentReviewSource(t.Context(), f.client, f.pr, nil); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f reviewEvidenceFixture) read(t *testing.T, store *reviewEvidenceStore) (agentReviewSource, int, error) {
	t.Helper()
	before := f.gh.calls.Load()
	source, err := readAgentReviewSource(t.Context(), f.client, f.pr, store)
	return source, int(f.gh.calls.Load() - before), err
}

func TestReviewEvidenceIsReadOncePerHeadAndBase(t *testing.T) {
	f := newReviewEvidenceFixture(t, 2)
	_, full, err := f.read(t, nil)
	if err != nil || full < 10 {
		t.Fatalf("read without a store: calls=%d err=%v", full, err)
	}
	want := func(when string, calls int) agentReviewSource {
		t.Helper()
		source, got, err := f.read(t, f.store)
		if err != nil || got != calls || !slices.Equal(source.authors, []string{"Author (Multica)"}) {
			t.Fatalf("%s: calls=%d want %d, authors=%q err=%v", when, got, calls, source.authors, err)
		}
		return source
	}
	want("first read", full)
	want("unchanged pull request", 1)
	t.Logf("GitHub calls for one unchanged review: %d before, 1 after", full)
	f.gh.set(func(g *fakeReviewGitHub) { g.labels = []string{"hold"} })
	if source := want("new label", 1); len(source.meta.Labels) != 1 || source.meta.Labels[0].Name != "hold" {
		t.Fatalf("labels are not live: %+v", source.meta.Labels)
	}

	// The same commits merged into the same base stay proven on a new head, but
	// files, commits and labels are read again.
	f.gh.set(func(g *fakeReviewGitHub) { g.head, g.files = reviewHeadH2, []string{"server/migrations/1.up.sql"} })
	if _, ok := f.store.recent(f.pr.ID, reviewHeadH2, time.Hour); ok {
		t.Fatal("a new head used old evidence")
	}
	source, calls, err := f.read(t, f.store)
	if err != nil || calls < 4 || source.meta.Head.SHA != reviewHeadH2 || source.files[0] != "server/migrations/1.up.sql" {
		t.Fatalf("new head: calls=%d source=%+v err=%v", calls, source, err)
	}
	// A new base needs every merge proof again. The fixture has none for it.
	f.gh.set(func(g *fakeReviewGitHub) { g.base = reviewBaseC })
	if _, calls, err := f.read(t, f.store); err == nil || calls < 4 {
		t.Fatalf("new base used old evidence: calls=%d err=%v", calls, err)
	}
}

func TestReviewEvidenceKeepsProgressButNoErrors(t *testing.T) {
	f := newReviewEvidenceFixture(t, 2)
	_, full, err := f.read(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	var broken string
	var object any
	f.gh.set(func(g *fakeReviewGitHub) {
		for path := range g.objects {
			if strings.HasPrefix(path, "compare/") && (broken == "" || path > broken) && strings.HasSuffix(path, "..."+reviewBaseB) {
				broken = path
			}
		}
		object = g.objects[broken]
		delete(g.objects, broken)
	})
	for range 2 {
		if _, _, err := f.read(t, f.store); err == nil {
			t.Fatal("a failed read returned evidence")
		}
		if _, ok := f.store.recent(f.pr.ID, reviewHeadH, time.Hour); ok || len(f.store.merges) != 1 {
			t.Fatalf("after a failed read: source kept=%v merges=%d, want only the finished merge", ok, len(f.store.merges))
		}
	}
	f.gh.set(func(g *fakeReviewGitHub) { g.objects[broken] = object })
	if source, calls, err := f.read(t, f.store); err != nil || calls >= full || len(source.authors) != 1 {
		t.Fatalf("after recovery: calls=%d, full=%d, authors=%q err=%v", calls, full, source.authors, err)
	}
}

func TestReviewEvidenceChecksRefusedMergeAgain(t *testing.T) {
	f := newReviewEvidenceFixture(t, 1)
	verify := func(verified bool) {
		f.gh.set(func(g *fakeReviewGitHub) {
			g.commits[1].(map[string]any)["commit"].(map[string]any)["verification"] = map[string]any{"verified": verified}
		})
	}
	verify(false)
	if source, _, err := f.read(t, f.store); err != nil || len(source.authors) != 2 {
		t.Fatalf("unproven merge lost its author: %q %v", source.authors, err)
	}
	verify(true)
	if source, calls, err := f.read(t, f.store); err != nil || calls != 1 || len(source.authors) != 2 {
		t.Fatalf("recent refusal: calls=%d authors=%q err=%v", calls, source.authors, err)
	}
	old := time.Now().Add(-reviewEvidenceRefused)
	kept := f.store.sources[f.pr.ID]
	kept.readAt = old
	f.store.sources[f.pr.ID] = kept
	for key := range f.store.merges {
		f.store.merges[key] = reviewMergeProof{readAt: old}
	}
	if source, _, err := f.read(t, f.store); err != nil || len(source.authors) != 1 {
		t.Fatalf("old refusal was not checked again: %q %v", source.authors, err)
	}
}

func (f reviewEvidenceFixture) source(ctx context.Context, use reviewEvidenceUse) (agentReviewSource, error) {
	h := &Handler{PRRefresh: ghsnapshot.NewManager(f.client, nil, nil, nil), reviewEvidence: f.store}
	return h.reviewSource(ctx, f.pr, reviewHeadH, use)
}

func TestReviewEvidenceClaimStopsAtObservedBaseChange(t *testing.T) {
	f := newReviewEvidenceFixture(t, 0)
	if _, err := f.source(t.Context(), reviewEvidenceForSweep); err != nil {
		t.Fatal(err)
	}
	if _, err := f.source(t.Context(), reviewEvidenceForClaim); err != nil {
		t.Fatalf("claim of a read review: %v", err)
	}
	f.gh.set(func(g *fakeReviewGitHub) { g.base, g.failFiles = reviewBaseC, true })
	if _, err := f.source(t.Context(), reviewEvidenceForStart); err == nil {
		t.Fatal("a failed refresh returned evidence")
	}
	if source, err := f.source(t.Context(), reviewEvidenceForClaim); !errors.Is(err, errReviewEvidencePending) {
		t.Fatalf("claim used base %s after the change was seen: %v", source.meta.Base.SHA, err)
	}
}

func TestReviewEvidenceDropsOldMergeProofs(t *testing.T) {
	f := newReviewEvidenceFixture(t, 1)
	old := reviewMergeKey{f.pr.ID, reviewHeadH, reviewBaseC}
	f.store.merges[old] = reviewMergeProof{clean: true, readAt: time.Now().Add(-reviewEvidenceUnused)}
	f.store.sources[f.pr.ID] = keptReviewSource{confirmedAt: time.Now()} // the review is active
	if _, _, err := f.read(t, f.store); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.store.merges[old]; ok || len(f.store.merges) != 1 {
		t.Fatalf("old proof kept=%v, %d proofs, want only the current one", ok, len(f.store.merges))
	}
}

// Each read proves the first merge, then fails on the second one.
func TestReviewEvidenceFailedReadsDropOldMergeProofs(t *testing.T) {
	f := newReviewEvidenceFixture(t, 2)
	f.gh.set(func(g *fakeReviewGitHub) {
		second := g.commits[2].(map[string]any)["parents"].([]any)[1].(map[string]string)["sha"]
		delete(g.objects, "compare/"+second+"..."+reviewBaseB)
	})
	old := reviewMergeKey{f.pr.ID, reviewHeadH, reviewBaseC}
	f.store.merges[old] = reviewMergeProof{clean: true, readAt: time.Now().Add(-reviewEvidenceUnused)}
	if _, _, err := f.read(t, f.store); err == nil {
		t.Fatal("the read did not fail")
	}
	if _, ok := f.store.merges[old]; ok || len(f.store.merges) != 1 {
		t.Fatalf("old proof kept=%v, %d proofs, want only the new one", ok, len(f.store.merges))
	}
}

func TestReviewEvidenceConcurrentReadsShareOne(t *testing.T) {
	f := newReviewEvidenceFixture(t, 1)
	_, full, err := f.read(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	before := int(f.gh.calls.Load())
	f.gh.stallPath.Store("/repos/acme/evidence/pulls/7")
	ctx, cancel := context.WithCancel(t.Context())
	stopped, others := make(chan error, 1), make(chan error, 4)
	go func() {
		_, err := f.source(ctx, reviewEvidenceForSweep)
		stopped <- err
	}()
	for int(f.gh.calls.Load()) == before { // the first caller leads the read
		time.Sleep(time.Millisecond)
	}
	for range cap(others) {
		go func() {
			_, err := f.source(t.Context(), reviewEvidenceForSweep)
			others <- err
		}()
	}
	cancel()
	if err := <-stopped; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller: %v", err)
	}
	time.Sleep(50 * time.Millisecond) // let the others join
	f.gh.stallPath.Store("")
	for range cap(others) {
		if err := <-others; err != nil {
			t.Fatalf("another caller failed: %v", err)
		}
	}
	if calls := int(f.gh.calls.Load()) - before; calls != full {
		t.Fatalf("%d GitHub calls for 5 callers, want %d", calls, full)
	}
	// A start never joins or reuses a read: it asks GitHub again.
	if _, err := f.source(t.Context(), reviewEvidenceForStart); err != nil || int(f.gh.calls.Load())-before != full+1 {
		t.Fatalf("start: %d GitHub calls, want %d, err=%v", int(f.gh.calls.Load())-before, full+1, err)
	}
}

// waitPrepared waits for the reads that a claim left to the background.
func waitPrepared(t *testing.T) {
	t.Helper()
	for range 600 {
		testHandler.reviewEvidence.mu.Lock()
		n := len(testHandler.reviewEvidence.preparing)
		testHandler.reviewEvidence.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("background evidence reads did not finish")
}

func (f reviewQueueFixture) task(t *testing.T) db.AgentTaskQueue {
	t.Helper()
	task, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(f.review))
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestReviewRuntimeColdClaimWaitsForEvidenceWithoutBackoff(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 0, 0)
	t.Cleanup(func() { waitPrepared(t) })
	dbfx.Exec(t, "UPDATE agent_task_queue SET trigger_evidence_kind='rerun' WHERE id=$1", f.review)
	f.gh.delay.Store(int64(slowReviewAnswer))
	if claimed, _, _, _ := claimAgentInstructionsForTest(t, f.claude); claimed == f.review {
		t.Fatal("claimed without evidence")
	}
	if task := f.task(t); task.Status != "queued" || !task.NotBefore.Time.After(time.Now()) || strings.Contains(string(task.Context), "claim_source_failures") {
		t.Fatalf("cold claim: status=%s not_before=%v context=%s", task.Status, task.NotBefore.Time, task.Context)
	}
	waitPrepared(t)
	if claimed, _, _, raw := claimAgentInstructionsForTest(t, f.claude); claimed != f.review {
		t.Fatalf("review was not due after its evidence was read: %s", raw)
	}
}

func TestReviewRuntimeExpiredClaimStillWritesDelay(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 0, 0)
	t.Cleanup(func() { waitPrepared(t) })
	f.gh.delay.Store(int64(slowReviewAnswer))
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='dispatched',dispatched_at=now() WHERE id=$1", f.review)
	task := f.task(t)
	issue, err := testHandler.Queries.GetIssue(t.Context(), task.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	expired, cancel := context.WithCancel(t.Context())
	cancel()
	failure := testHandler.checkReviewRuntime(expired, issue, &task, reviewEvidenceForClaim)
	if failure == nil || !failure.settled || failure.outcome != "review_runtime_wait" {
		t.Fatalf("expired claim: %+v", failure)
	}
	if task := f.task(t); task.Status != "queued" || !task.NotBefore.Time.After(time.Now()) || strings.Contains(string(task.Context), "claim_source_failures") {
		t.Fatalf("expired claim: status=%s not_before=%v context=%s", task.Status, task.NotBefore.Time, task.Context)
	}
}

func TestReviewRuntimeLockedTaskStillWritesDelay(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 0, 0)
	reviews := f.queueReviewCopies(t, 1)
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='dispatched',dispatched_at=now() WHERE id=$1", f.review)
	if err := testHandler.routeQueuedReview(t.Context(), parseUUID(reviews[1])); err != nil {
		t.Fatal(err)
	}
	task := f.task(t)

	lock, err := testPool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec(t.Context(), "SELECT id FROM agent_task_queue WHERE id=$1 FOR UPDATE", task.ID); err != nil {
		_ = lock.Rollback(t.Context())
		t.Fatal(err)
	}
	unlocked := make(chan error, 1)
	go func() {
		// Hold the row beyond the original one-second recovery window.
		time.Sleep(1250 * time.Millisecond)
		unlocked <- lock.Rollback(t.Context())
	}()

	requeued, retryErr := testHandler.delayClaimRetry(t.Context(), &task, time.Minute, claimRetryBackoff, "claim source load", nil)
	if err := <-unlocked; err != nil {
		t.Fatal(err)
	}
	if retryErr != nil || !requeued {
		t.Errorf("requeue after row contention: requeued=%v err=%v", requeued, retryErr)
	}
	if task := f.task(t); task.Status != "queued" || !task.NotBefore.Time.After(time.Now()) {
		t.Errorf("requeue after row contention: status=%s not_before=%v", task.Status, task.NotBefore.Time)
	}
	dbfx.Exec(t, "UPDATE agent_runtime SET daemon_id=$1 WHERE id=$2", batchClaimTestDaemonID, f.claude)
	claimed := f.claimReviewBatch(t, 2, []string{})
	if claimed[f.review] || !claimed[reviews[1]] {
		t.Errorf("next review polls: delayed task claimed=%v next review claimed=%v", claimed[f.review], claimed[reviews[1]])
	}
}

type countClaimRetryTx struct {
	start  func(context.Context) (pgx.Tx, error)
	writes int
}

func (c *countClaimRetryTx) Begin(ctx context.Context) (pgx.Tx, error) {
	c.writes++
	return c.start(ctx)
}

func TestReviewRuntimeLockedDelayLimitsFallbackWrites(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 0, 0)
	reviews := f.queueReviewCopies(t, 1)
	t.Cleanup(func() { waitPrepared(t) })
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='dispatched',dispatched_at=now() WHERE id=$1", f.review)
	if err := testHandler.routeQueuedReview(t.Context(), parseUUID(reviews[1])); err != nil {
		t.Fatal(err)
	}
	task := f.task(t)
	issue, err := testHandler.Queries.GetIssue(t.Context(), task.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := testPool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(t.Context())
	if _, err := lock.Exec(t.Context(), "SELECT id FROM agent_task_queue WHERE id=$1 FOR UPDATE", task.ID); err != nil {
		t.Fatal(err)
	}
	h := *testHandler
	counter := &countClaimRetryTx{start: testPool.Begin}
	h.TxStarter = counter
	failure := h.checkReviewRuntime(t.Context(), issue, &task, reviewEvidenceForClaim)
	if failure == nil || failure.settled {
		t.Fatalf("locked review should yield an unsettled failure: %+v", failure)
	}
	if counter.writes != 3 {
		t.Errorf("locked review attempted %d writes, want 3", counter.writes)
	}
	if !failure.awaitStaleReclaim {
		t.Error("locked review would be written again by batch recovery")
	}

	// The locked dispatch stays in the daemon's inventory. Another review
	// must still be claimable and start while that row remains locked.
	dbfx.Exec(t, "UPDATE agent_runtime SET daemon_id=$1 WHERE id=$2", batchClaimTestDaemonID, f.claude)
	claimed := f.claimReviewBatch(t, 2, []string{f.review})
	if claimed[f.review] || !claimed[reviews[1]] {
		t.Fatalf("locked review claimed=%v next review claimed=%v", claimed[f.review], claimed[reviews[1]])
	}
	start := withURLParam(newOwnerDaemonRequest("POST", "/api/daemon/tasks/"+reviews[1]+"/start", nil), "taskId", reviews[1])
	testutil.Call(t, testHandler.StartTask, start).Want(http.StatusOK)
}

func TestReviewRuntimeWaitPreservesClaimSourceFailureUntilEvidenceLoads(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 0, 0)
	markDispatched := func() db.AgentTaskQueue {
		dbfx.Exec(t, "UPDATE agent_task_queue SET status='dispatched',dispatched_at=now(),not_before=NULL WHERE id=$1", f.review)
		return f.task(t)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		task := markDispatched()
		dispatchedAt := task.DispatchedAt.Time
		failure := testHandler.rejectClaimSourceLoad(t.Context(), &task, context.DeadlineExceeded, "review runtime", "")
		if !failure.settled {
			t.Fatal("could not requeue source failure")
		}
		task = f.task(t)
		var state struct {
			Failures int    `json:"claim_source_failures"`
			Error    string `json:"claim_source_error"`
		}
		wantDelay := time.Duration(attempt) * 15 * time.Second
		if err := json.Unmarshal(task.Context, &state); err != nil || state.Failures != attempt ||
			state.Error == "" || task.NotBefore.Time.Sub(dispatchedAt) < wantDelay {
			t.Fatalf("attempt %d: context=%s not_before=%v err=%v", attempt, task.Context, task.NotBefore.Time, err)
		}
	}

	task := markDispatched()
	issue, err := testHandler.Queries.GetIssue(t.Context(), task.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := testHandler.reviewRuntime(t.Context(), issue, task, reviewEvidenceForClaim); !errors.Is(err, errReviewEvidencePending) {
		t.Fatalf("expected pending review evidence, got %v", err)
	}
	// Keep the background refresh from racing the assertions. Load evidence below.
	if !testHandler.reviewEvidence.prepareOnce(task.ID) {
		t.Fatal("review evidence preparation already started")
	}
	defer testHandler.reviewEvidence.prepared(task.ID)

	failure := testHandler.checkReviewRuntime(t.Context(), issue, &task, reviewEvidenceForClaim)
	if failure == nil || !failure.settled || failure.outcome != "review_runtime_wait" {
		t.Fatalf("expected a pending review wait: %+v", failure)
	}
	var state struct {
		Failures int    `json:"claim_source_failures"`
		Error    string `json:"claim_source_error"`
	}
	task = f.task(t)
	if err := json.Unmarshal(task.Context, &state); err != nil || state.Failures != 2 ||
		state.Error != "load review runtime: context deadline exceeded" {
		t.Fatalf("pending wait lost source failure: %s (decode: %v)", task.Context, err)
	}

	dbfx.Exec(t, "UPDATE agent_task_queue SET runtime_id=$2 WHERE id=$1", f.review, f.codex)
	task = markDispatched()
	if _, _, err := testHandler.reviewRuntime(t.Context(), issue, task, reviewEvidenceForSweep); err != nil {
		t.Fatalf("load review evidence: %v", err)
	}
	failure = testHandler.checkReviewRuntime(t.Context(), issue, &task, reviewEvidenceForClaim)
	if failure == nil || !failure.settled || failure.outcome != "review_runtime_wait" {
		t.Fatalf("expected a normal review wait: %+v", failure)
	}
	task = f.task(t)
	if strings.Contains(string(task.Context), "claim_source_error") || strings.Contains(string(task.Context), "claim_source_failures") {
		t.Errorf("normal wait retained source failure: %s", task.Context)
	}
}

func TestReviewRuntimeSlowReviewDoesNotBlockSweep(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 0, 0)
	reviews := f.queueReviewCopies(t, 5)
	f.gh.stallPath.Store("/repos/acme/" + f.repo + "/pulls/7")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- testHandler.routeQueuedReviews(ctx) }()
	ready := func() (n int) {
		rows, err := testPool.Query(t.Context(), `SELECT p.pull_request_id::text FROM agent_task_queue t
			JOIN issue_pull_request p ON p.issue_id=t.issue_id WHERE t.id=ANY($1::uuid[]) AND t.id<>$2`, reviews, f.review)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var pr string
			if err := rows.Scan(&pr); err != nil {
				t.Fatal(err)
			}
			if _, ok := testHandler.reviewEvidence.recent(parseUUID(pr), reviewHeadH, time.Minute); ok {
				n++
			}
		}
		return n
	}
	for ready() < len(reviews)-1 {
		select {
		case err := <-done:
			t.Fatalf("the sweep ended with %d of %d other reviews read: %v", ready(), len(reviews)-1, err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	cancel()
	<-done
	f.gh.stallPath.Store("") // the shared read outlives the sweep
}

func (f reviewQueueFixture) wantFailureNotices(t *testing.T, when string, notices int, reason string) {
	t.Helper()
	var got int
	dbfx.QueryRow(t, `SELECT count(*) FROM inbox_item WHERE issue_id=$1 AND recipient_id=$2
		AND details->>'review_claim_failing'=$3 AND body LIKE '%'||$4::text||'%'`, f.issueID, testUserID, f.review, reason).Scan(&got)
	if got != notices {
		t.Fatalf("%s: %d notices, want %d", when, got, notices)
	}
}

// failReviewMark makes every write that first sets key on this review fail, until
// the returned function runs.
func (f reviewQueueFixture) failReviewMark(t *testing.T, key string) func() {
	t.Helper()
	name := "rc1459_fail_mark_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	ddl := func(sql string) {
		t.Helper()
		if err := testutil.ExecDDL(context.Background(), testPool, sql); err != nil {
			t.Fatal(err)
		}
	}
	drop := func() {
		ddl("DROP TRIGGER IF EXISTS " + name + " ON agent_task_queue")
		ddl("DROP FUNCTION IF EXISTS " + name + "()")
	}
	t.Cleanup(drop)
	ddl("CREATE FUNCTION " + name + "() RETURNS trigger LANGUAGE plpgsql AS $f$ BEGIN RAISE EXCEPTION 'injected mark failure'; END $f$")
	ddl(fmt.Sprintf(`CREATE TRIGGER %s BEFORE UPDATE ON agent_task_queue FOR EACH ROW
		WHEN (NEW.id='%s'::uuid AND NEW.context ? '%s' AND NOT COALESCE(OLD.context ? '%s',false)) EXECUTE FUNCTION %s()`,
		name, f.review, key, key, name))
	return drop
}

// The kept evidence is of the old base, as after a late write. On the new base
// the bound runtime's lab is an author, so this runtime may not review.
func TestReviewRuntimeFailedAdmissionMarkDoesNotStartWrongReviewer(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 1, 0)
	dbfx.Exec(t, "UPDATE agent_task_queue SET trigger_evidence_kind='rerun' WHERE id=$1", f.review)
	var both []any
	f.gh.set(func(g *fakeReviewGitHub) { both, g.commits = g.commits, g.commits[:1] })
	if task := f.route(t); task.RuntimeID != parseUUID(f.claude) || readReviewRuntimeState(task).Selected || task.TriggerCommentID.Valid {
		t.Fatalf("the review is not on its bound runtime without a mark: %s", task.Context)
	}
	f.gh.set(func(g *fakeReviewGitHub) { g.base, g.commits = reviewBaseC, both })
	restore := f.failReviewMark(t, "review_ci_admitted")
	if claimed, _, _, _ := claimAgentInstructionsForTest(t, f.claude); claimed == f.review {
		t.Fatal("claimed without the admission mark")
	}
	if task := f.task(t); task.Status != "queued" || !task.NotBefore.Time.After(time.Now()) || !strings.Contains(string(task.Context), "load review admission: ") {
		t.Fatalf("failed mark: status=%s not_before=%v context=%s", task.Status, task.NotBefore.Time, task.Context)
	}
	restore()
	dbfx.Exec(t, "UPDATE agent_task_queue SET not_before=NULL WHERE id=$1", f.review)
	if claimed, _, _, raw := claimAgentInstructionsForTest(t, f.claude); claimed != f.review {
		t.Fatalf("not claimed after the mark works again: %s", raw)
	}
	t.Cleanup(func() { waitPrepared(t) })
	start := withURLParam(newOwnerDaemonRequest("POST", "/api/daemon/tasks/"+f.review+"/start", nil), "taskId", f.review)
	testutil.Call(t, testHandler.StartTask, start).Want(http.StatusConflict)
	if task := f.task(t); task.StartedAt.Valid || task.Status != "queued" {
		t.Fatalf("the wrong reviewer started: status=%s", task.Status)
	}
}

func TestReviewRuntimeNoticesThreeFailures(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 0, 0)
	dbfx.Cleanup(t, "DELETE FROM inbox_item WHERE issue_id=$1", f.issueID)
	fail := func(when string, notices int) {
		t.Helper()
		if err := testHandler.routeQueuedReview(t.Context(), parseUUID(f.review)); err == nil {
			t.Fatal("failed evidence read returned no error")
		}
		f.wantFailureNotices(t, when, notices, "502")
	}
	f.gh.set(func(g *fakeReviewGitHub) { g.failFiles = true })
	restore := f.failReviewMark(t, "review_claim_notified")
	for i := range 3 {
		fail("failure "+string(rune('1'+i)), 0) // the third notice has no mark
	}
	restore()
	fail("after the mark works again", 1)
	fail("next failure", 1)
	dbfx.Exec(t, "DELETE FROM inbox_item WHERE issue_id=$1", f.issueID)
	fail("after the notice was deleted", 0)
	f.gh.set(func(g *fakeReviewGitHub) { g.failFiles = false })
	if task := f.route(t); strings.Contains(string(task.Context), "review_runtime_failures") {
		t.Fatalf("failures stayed after a good read: %s", task.Context)
	}
}

// The fixture serves no check results, so every CI lookup of a claim fails.
func TestReviewRuntimeNoticesFailedCILookups(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 0, 0)
	dbfx.Cleanup(t, "DELETE FROM inbox_item WHERE issue_id=$1", f.issueID)
	f.route(t)
	var state struct {
		Failures int    `json:"claim_source_failures"`
		Error    string `json:"claim_source_error"`
	}
	for range 200 {
		dbfx.Exec(t, "UPDATE agent_task_queue SET not_before=NULL WHERE id=$1", f.review)
		if claimed, _, _, raw := claimAgentInstructionsForTest(t, f.claude); claimed == f.review {
			t.Fatalf("claimed without CI results: %s", raw)
		}
		if err := json.Unmarshal(f.task(t).Context, &state); err != nil {
			t.Fatal(err)
		}
		if state.Failures >= reviewClaimFailureLimit {
			break
		}
		time.Sleep(25 * time.Millisecond) // the lookup runs in the background
	}
	if state.Failures != reviewClaimFailureLimit || !strings.HasPrefix(state.Error, "load review CI: ") {
		t.Fatalf("failed CI lookups: %+v", state)
	}
	f.route(t)
	f.wantFailureNotices(t, "three failed CI lookups", 1, state.Error)
	dbfx.Exec(t, "DELETE FROM inbox_item WHERE issue_id=$1", f.issueID)
	f.route(t)
	f.wantFailureNotices(t, "after the notice was deleted", 0, "")
}

// Only GitHub data is kept. The author lab comes from the recorded runs each time.
func TestReviewRuntimeKeptEvidenceDoesNotKeepLabs(t *testing.T) {
	f := newReviewQueueFixture(t, 1, 0, 0)
	dbfx.Exec(t, "UPDATE agent_task_queue SET runtime_id=$2 WHERE id=$1", f.review, f.codex)
	var started time.Time
	dbfx.QueryRow(t, "SELECT started_at FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2", f.issueID, f.authorID).Scan(&started)
	dbfx.Exec(t, "UPDATE agent_task_queue SET started_at=NULL WHERE issue_id=$1 AND agent_id=$2", f.issueID, f.authorID)
	for range 2 {
		if task := f.route(t); task.RuntimeID != parseUUID(f.codex) || readReviewRuntimeState(task).Selected {
			t.Fatalf("an unknown author lab got a route: %s", task.Context)
		}
	}
	calls := f.gh.calls.Load()
	dbfx.Exec(t, "UPDATE agent_task_queue SET started_at=$3 WHERE issue_id=$1 AND agent_id=$2", f.issueID, f.authorID, started)
	if task := f.route(t); task.RuntimeID != parseUUID(f.claude) || f.gh.calls.Load() != calls {
		t.Fatalf("proven lab: runtime=%s, %d new GitHub calls", uuidToString(task.RuntimeID), f.gh.calls.Load()-calls)
	}
}
