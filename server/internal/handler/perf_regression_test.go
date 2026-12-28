package handler

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// The simulated read-path benchmark seeds the same synthetic workspace at two
// sizes and drives the real handlers through a recording pool. A read whose
// statement count grows with the workspace is an N+1; it fails the guard on
// any machine, because statement counts do not depend on clock noise. Timing,
// allocations and plans go to an optional report for relative comparison.
//
// CI enables the guard in the required handler job; local runs can opt in:
//
//	MULTICA_PERF_GUARD=1 go test ./internal/handler -run TestPerfRegressionGuard -count=1
//
// Set MULTICA_PERF_REPORT_DIR to also write report.json with timing samples,
// p50/p95, allocations and EXPLAIN (ANALYZE, BUFFERS) summaries.

const (
	perfSmallIssues = 10
	perfLargeIssues = 1000
	// The hot issue carries the same threads at both sizes, so its detail
	// reads must return identical results and identical statement counts.
	perfHotThreads       = 40
	perfHotRepliesPerRun = 3
	perfSamples          = 25
	perfWarmup           = 3
)

// perfRecorder records every statement and its arguments a handler sends to
// PostgreSQL, like searchSQLRecorder, keeping arguments so plans can be
// re-run with EXPLAIN.
type perfRecorder struct {
	mu    sync.Mutex
	stmts []perfStatement
}

type perfStatement struct {
	SQL     string
	Args    []any
	Elapsed time.Duration
	Err     error
}

type perfTraceKey struct{}
type perfTrace struct {
	index int
	start time.Time
}

func (r *perfRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.stmts = append(r.stmts, perfStatement{SQL: data.SQL, Args: data.Args})
	index := len(r.stmts) - 1
	r.mu.Unlock()
	return context.WithValue(ctx, perfTraceKey{}, perfTrace{index, time.Now()})
}

func (r *perfRecorder) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	// pgx batch rows can emit QueryEnd without QueryStart on this tracer.
	trace, ok := ctx.Value(perfTraceKey{}).(perfTrace)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stmts[trace.index].Elapsed = time.Since(trace.start)
	r.stmts[trace.index].Err = data.Err
}

func (r *perfRecorder) take() []perfStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.stmts
	r.stmts = nil
	return out
}

func newPerfRecordingHandler(tb testing.TB) (*Handler, *perfRecorder) {
	tb.Helper()
	recorder := &perfRecorder{}
	config := testPool.Config()
	config.ConnConfig.Tracer = recorder
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(pool.Close)
	h := New(db.New(pool), pool, testHandler.Hub, testHandler.Bus, testHandler.EmailService,
		nil, nil, analytics.NoopClient{}, Config{})
	return h, recorder
}

type perfWorkspace struct {
	issues      int
	workspaceID string
	hotIssueID  string
	// digest fingerprints the seeded rows without their random ids, so two
	// reports can prove they measured identical fixtures.
	digest string
}

// Comments the hot issue carries: two ordinary threads of two comments plus
// the hot threads.
func perfHotComments() int { return 2*2 + perfHotThreads*(1+perfHotRepliesPerRun) }

// seedPerfWorkspace builds a deterministic workspace: issueCount issues, each
// with one linked pull request and two threads whose replies mention a member
// and the hot issue. Issue #1 is the hot issue with perfHotThreads more
// threads. Every timestamp derives from a fixed epoch.
func seedPerfWorkspace(tb testing.TB, issueCount int) perfWorkspace {
	tb.Helper()
	slug := fmt.Sprintf("perf-guard-%d-%d", issueCount, time.Now().UnixNano())
	workspaceID := dbfx.Workspace(tb, fmt.Sprintf("perf guard %d", issueCount), slug, testutil.Cols{"issue_prefix": "PF"})
	dbfx.Member(tb, workspaceID, testUserID, "owner")
	fx := testutil.New(testPool, workspaceID, testUserID)
	fx.Cleanup(tb, `DELETE FROM github_pull_request WHERE workspace_id = $1`, workspaceID)
	fx.Cleanup(tb, `DELETE FROM issue WHERE workspace_id = $1`, workspaceID)
	fx.Cleanup(tb, `DELETE FROM comment WHERE workspace_id = $1`, workspaceID)

	const epoch = `TIMESTAMPTZ '2026-01-01 00:00:00+00'`
	fx.Exec(tb, `INSERT INTO issue (workspace_id, title, number, status, priority, creator_type, creator_id,
    assignee_type, assignee_id, position, created_at, updated_at)
  SELECT $1, 'Perf issue ' || n, n, (ARRAY['backlog','todo','in_progress'])[1 + n % 3],
    (ARRAY['none','low','medium','high'])[1 + n % 4], 'member', $2,
    CASE WHEN n % 3 = 0 THEN 'member' END, CASE WHEN n % 3 = 0 THEN $2::uuid END,
    n, `+epoch+` + n * INTERVAL '1 minute', `+epoch+` + n * INTERVAL '1 minute'
  FROM generate_series(1, $3::int) n`, workspaceID, testUserID, issueCount)
	fx.Exec(tb, `INSERT INTO github_pull_request (workspace_id, installation_id, repo_owner, repo_name, pr_number,
    title, state, html_url, pr_created_at, pr_updated_at)
  SELECT $1, 1, 'perf', 'fixture', n, 'Fix perf issue ' || n,
    (ARRAY['open','merged','closed','draft'])[1 + n % 4],
    'https://github.com/perf/fixture/pull/' || n,
    `+epoch+` + n * INTERVAL '1 minute', `+epoch+` + n * INTERVAL '1 minute'
  FROM generate_series(1, $2::int) n`, workspaceID, issueCount)
	fx.Exec(tb, `INSERT INTO issue_pull_request (issue_id, pull_request_id, linked_at)
  SELECT i.id, pr.id, `+epoch+`
  FROM issue i JOIN github_pull_request pr ON pr.workspace_id = i.workspace_id AND pr.pr_number = i.number
  WHERE i.workspace_id = $1`, workspaceID)

	var hotIssueID string
	if err := testPool.QueryRow(context.Background(),
		`SELECT id FROM issue WHERE workspace_id = $1 AND number = 1`, workspaceID).Scan(&hotIssueID); err != nil {
		tb.Fatalf("load hot issue: %v", err)
	}
	mentions := fmt.Sprintf("[@Handler Test User](mention://member/%s) see [PF-1](mention://issue/%s)", testUserID, hotIssueID)

	// Two threads per issue (root + one reply), then the hot issue's threads.
	fx.Exec(tb, `WITH roots AS (
    INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type, created_at, updated_at)
    SELECT i.id, i.workspace_id, 'member', $2, 'Thread ' || t || ' on issue ' || i.number, 'comment',
      `+epoch+` + i.number * INTERVAL '1 minute' + t * INTERVAL '1 second',
      `+epoch+` + i.number * INTERVAL '1 minute' + t * INTERVAL '1 second'
    FROM issue i CROSS JOIN generate_series(1, 2) t
    WHERE i.workspace_id = $1
    RETURNING id, issue_id, workspace_id, created_at)
  INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type, parent_id, created_at, updated_at)
  SELECT issue_id, workspace_id, 'member', $2, 'Reply ' || $3, 'comment', id,
    created_at + INTERVAL '10 seconds', created_at + INTERVAL '10 seconds'
  FROM roots`, workspaceID, testUserID, mentions)
	fx.Exec(tb, `WITH roots AS (
    INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type, created_at, updated_at)
    SELECT $1, $2, 'member', $3, 'Hot thread ' || t, 'comment',
      `+epoch+` + INTERVAL '1 day' + t * INTERVAL '1 minute',
      `+epoch+` + INTERVAL '1 day' + t * INTERVAL '1 minute'
    FROM generate_series(1, $5::int) t
    RETURNING id, created_at)
  INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type, parent_id, created_at, updated_at)
  SELECT $1, $2, 'member', $3, 'Hot reply ' || r || ' ' || $4, 'comment', roots.id,
    roots.created_at + r * INTERVAL '1 second', roots.created_at + r * INTERVAL '1 second'
  FROM roots CROSS JOIN generate_series(1, $6::int) r`,
		hotIssueID, workspaceID, testUserID, mentions, perfHotThreads, perfHotRepliesPerRun)
	for _, table := range []string{"issue", "comment", "github_pull_request", "issue_pull_request"} {
		fx.Exec(tb, "ANALYZE "+table)
	}
	var digest string
	if err := testPool.QueryRow(context.Background(), `SELECT md5(concat_ws('#',
    (SELECT string_agg(concat_ws('|', number, title, status, priority, assignee_type, position,
        extract(epoch FROM created_at)::bigint), ',' ORDER BY number)
      FROM issue WHERE workspace_id = $1),
    (SELECT string_agg(concat_ws('|', pr_number, title, state, html_url,
        extract(epoch FROM pr_created_at)::bigint), ',' ORDER BY pr_number)
      FROM github_pull_request WHERE workspace_id = $1),
    (SELECT string_agg(concat_ws('|', i.number, pr.pr_number), ',' ORDER BY i.number, pr.pr_number)
      FROM issue_pull_request ip JOIN issue i ON i.id = ip.issue_id
      JOIN github_pull_request pr ON pr.id = ip.pull_request_id WHERE i.workspace_id = $1),
    (SELECT string_agg(concat_ws('|', i.number, replace(replace(c.content, $2, '<user>'), $3, '<hot>'),
        extract(epoch FROM c.created_at)::bigint, extract(epoch FROM p.created_at)::bigint),
        ',' ORDER BY i.number, c.created_at, c.content)
      FROM comment c JOIN issue i ON i.id = c.issue_id LEFT JOIN comment p ON p.id = c.parent_id
      WHERE c.workspace_id = $1)))`, workspaceID, testUserID, hotIssueID).Scan(&digest); err != nil {
		tb.Fatalf("digest perf fixture: %v", err)
	}
	return perfWorkspace{issues: issueCount, workspaceID: workspaceID, hotIssueID: hotIssueID, digest: digest}
}

// perfScenario is one read a user path makes. check validates the business
// result against the seed, so a faster but wrong read never passes.
type perfScenario struct {
	name    string
	handler func(h *Handler) http.HandlerFunc
	request func(ws perfWorkspace) *http.Request
	check   func(ws perfWorkspace, body []byte) error
}

func perfRequest(ws perfWorkspace, path string, params ...string) *http.Request {
	req := newRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Workspace-ID", ws.workspaceID)
	if len(params) == 2 {
		req = withURLParam(req, params[0], params[1])
	}
	return req
}

func perfScenarios() []perfScenario {
	return []perfScenario{
		{
			name:    "board_list",
			handler: func(h *Handler) http.HandlerFunc { return h.ListIssues },
			request: func(ws perfWorkspace) *http.Request { return perfRequest(ws, "/api/issues?limit=100") },
			check: func(ws perfWorkspace, body []byte) error {
				var resp struct {
					Issues []IssueResponse `json:"issues"`
				}
				if err := json.Unmarshal(body, &resp); err != nil {
					return err
				}
				if want := min(ws.issues, 100); len(resp.Issues) != want {
					return fmt.Errorf("issues = %d, want %d", len(resp.Issues), want)
				}
				for _, issue := range resp.Issues {
					if issue.WorkspaceID != ws.workspaceID {
						return fmt.Errorf("issue %s from workspace %s leaked", issue.ID, issue.WorkspaceID)
					}
				}
				return nil
			},
		},
		{
			name:    "pull_request_summaries",
			handler: func(h *Handler) http.HandlerFunc { return h.ListIssuePullRequestSummaries },
			request: func(ws perfWorkspace) *http.Request { return perfRequest(ws, "/api/issues/pull-requests") },
			check: func(ws perfWorkspace, body []byte) error {
				var resp struct {
					PullRequests []IssuePullRequestSummaryResponse `json:"pull_requests"`
				}
				if err := json.Unmarshal(body, &resp); err != nil {
					return err
				}
				if len(resp.PullRequests) != ws.issues {
					return fmt.Errorf("pull requests = %d, want %d", len(resp.PullRequests), ws.issues)
				}
				seen := map[int32]bool{}
				for _, pr := range resp.PullRequests {
					if pr.RepoOwner != "perf" || pr.Number < 1 || pr.Number > int32(ws.issues) || seen[pr.Number] {
						return fmt.Errorf("unexpected pull request %s/%s#%d", pr.RepoOwner, pr.RepoName, pr.Number)
					}
					seen[pr.Number] = true
				}
				return nil
			},
		},
		{
			name:    "issue_detail",
			handler: func(h *Handler) http.HandlerFunc { return h.GetIssue },
			request: func(ws perfWorkspace) *http.Request {
				return perfRequest(ws, "/api/issues/"+ws.hotIssueID, "id", ws.hotIssueID)
			},
			check: func(ws perfWorkspace, body []byte) error {
				var resp IssueResponse
				if err := json.Unmarshal(body, &resp); err != nil {
					return err
				}
				if resp.ID != ws.hotIssueID || resp.Title != "Perf issue 1" {
					return fmt.Errorf("issue = %s %q, want hot issue", resp.ID, resp.Title)
				}
				return nil
			},
		},
		{
			name:    "issue_threads",
			handler: func(h *Handler) http.HandlerFunc { return h.ListComments },
			request: func(ws perfWorkspace) *http.Request {
				return perfRequest(ws, "/api/issues/"+ws.hotIssueID+"/comments", "id", ws.hotIssueID)
			},
			check: func(ws perfWorkspace, body []byte) error {
				var resp []CommentResponse
				if err := json.Unmarshal(body, &resp); err != nil {
					return err
				}
				if len(resp) != perfHotComments() {
					return fmt.Errorf("comments = %d, want %d", len(resp), perfHotComments())
				}
				replies, mentions := 0, 0
				for _, c := range resp {
					if c.IssueID != ws.hotIssueID {
						return fmt.Errorf("comment %s belongs to issue %s", c.ID, c.IssueID)
					}
					if c.ParentID != nil {
						replies++
					}
					if strings.Contains(c.Content, "mention://member/"+testUserID) {
						mentions++
					}
				}
				if want := 2 + perfHotThreads*perfHotRepliesPerRun; replies != want || mentions != want {
					return fmt.Errorf("replies = %d, mentions = %d, want %d each", replies, mentions, want)
				}
				return nil
			},
		},
		{
			name:    "issue_timeline",
			handler: func(h *Handler) http.HandlerFunc { return h.ListTimeline },
			request: func(ws perfWorkspace) *http.Request {
				return perfRequest(ws, "/api/issues/"+ws.hotIssueID+"/timeline", "id", ws.hotIssueID)
			},
			check: func(ws perfWorkspace, body []byte) error {
				var resp []TimelineEntry
				if err := json.Unmarshal(body, &resp); err != nil {
					return err
				}
				comments := 0
				for _, e := range resp {
					if e.Type == "comment" {
						comments++
					}
				}
				if comments != perfHotComments() {
					return fmt.Errorf("timeline comments = %d, want %d", comments, perfHotComments())
				}
				return nil
			},
		},
	}
}

// perfRun is one scenario measured on one workspace size.
type perfRun struct {
	Scenario   string        `json:"scenario"`
	Issues     int           `json:"issues"`
	Statements int           `json:"statements"`
	Stable     bool          `json:"statements_stable"`
	SamplesNS  []int64       `json:"samples_ns"`
	P50NS      int64         `json:"p50_ns"`
	P95NS      int64         `json:"p95_ns"`
	CV         float64       `json:"cv"`
	AllocsOp   uint64        `json:"allocs_per_op"`
	BytesOp    uint64        `json:"bytes_per_op"`
	Plans      []perfPlanSum `json:"plans,omitempty"`
}

type perfPlanSum struct {
	Query       string   `json:"query"`
	ExecMS      float64  `json:"execution_ms"`
	SharedHit   int64    `json:"shared_hit_blocks"`
	SharedRead  int64    `json:"shared_read_blocks"`
	SeqScans    []string `json:"seq_scans,omitempty"`
	PlanRows    float64  `json:"plan_rows"`
	ExplainNote string   `json:"note,omitempty"`
}

// callPerf runs one request and returns its status, body and statements.
func callPerf(h *Handler, recorder *perfRecorder, sc perfScenario, ws perfWorkspace) (int, []byte, []perfStatement) {
	recorder.take()
	rec := httptest.NewRecorder()
	sc.handler(h)(rec, sc.request(ws))
	return rec.Code, rec.Body.Bytes(), recorder.take()
}

func measurePerf(tb testing.TB, h *Handler, recorder *perfRecorder, sc perfScenario, ws perfWorkspace, samples int, explain bool) perfRun {
	tb.Helper()
	run := perfRun{Scenario: sc.name, Issues: ws.issues, Stable: true}
	for i := range perfWarmup + samples {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		code, body, stmts := callPerf(h, recorder, sc, ws)
		elapsed := time.Since(start)
		runtime.ReadMemStats(&after)
		if code != http.StatusOK {
			tb.Fatalf("%s at %d issues: status %d: %s", sc.name, ws.issues, code, body)
		}
		if i == 0 {
			if err := sc.check(ws, body); err != nil {
				tb.Fatalf("%s at %d issues returned a wrong result: %v", sc.name, ws.issues, err)
			}
			run.Statements = len(stmts)
			if explain {
				run.Plans = explainPerf(tb, stmts)
			}
		} else if len(stmts) != run.Statements {
			run.Stable = false
		}
		if i >= perfWarmup {
			run.SamplesNS = append(run.SamplesNS, elapsed.Nanoseconds())
			run.AllocsOp += after.Mallocs - before.Mallocs
			run.BytesOp += after.TotalAlloc - before.TotalAlloc
		}
	}
	if samples > 0 {
		run.AllocsOp /= uint64(samples)
		run.BytesOp /= uint64(samples)
		run.P50NS, run.P95NS, run.CV = perfStats(run.SamplesNS)
	}
	return run
}

// perfStats returns nearest-rank p50 and p95 and the coefficient of variation.
func perfStats(samples []int64) (int64, int64, float64) {
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	rank := func(p float64) int64 {
		return sorted[max(0, int(math.Ceil(p*float64(len(sorted))))-1)]
	}
	var sum, sq float64
	for _, s := range sorted {
		sum += float64(s)
	}
	mean := sum / float64(len(sorted))
	for _, s := range sorted {
		sq += (float64(s) - mean) * (float64(s) - mean)
	}
	return rank(0.50), rank(0.95), math.Sqrt(sq/float64(len(sorted))) / mean
}

// explainPerf re-runs each recorded read with EXPLAIN (ANALYZE, BUFFERS) in a
// rolled-back transaction and keeps the totals and any sequential scans.
func explainPerf(tb testing.TB, stmts []perfStatement) []perfPlanSum {
	tb.Helper()
	var out []perfPlanSum
	for _, st := range stmts {
		name := perfQueryName(st.SQL)
		if !perfIsRead(st.SQL) {
			continue
		}
		sum := perfPlanSum{Query: name}
		tx, err := testPool.Begin(context.Background())
		if err != nil {
			tb.Fatal(err)
		}
		var raw []byte
		err = tx.QueryRow(context.Background(), "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+st.SQL, st.Args...).Scan(&raw)
		_ = tx.Rollback(context.Background())
		if err != nil {
			sum.ExplainNote = "explain failed: " + err.Error()
			out = append(out, sum)
			continue
		}
		var plans []struct {
			Plan          map[string]any `json:"Plan"`
			ExecutionTime float64        `json:"Execution Time"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) == 0 {
			sum.ExplainNote = "unreadable plan"
			out = append(out, sum)
			continue
		}
		sum.ExecMS = plans[0].ExecutionTime
		sum.SharedHit = int64(perfNum(plans[0].Plan["Shared Hit Blocks"]))
		sum.SharedRead = int64(perfNum(plans[0].Plan["Shared Read Blocks"]))
		sum.PlanRows = perfNum(plans[0].Plan["Plan Rows"])
		perfWalkPlan(plans[0].Plan, func(node map[string]any) {
			if node["Node Type"] == "Seq Scan" {
				sum.SeqScans = append(sum.SeqScans, fmt.Sprint(node["Relation Name"]))
			}
		})
		out = append(out, sum)
	}
	return out
}

func perfNum(v any) float64 {
	f, _ := v.(float64)
	return f
}

func perfWalkPlan(node map[string]any, visit func(map[string]any)) {
	visit(node)
	children, _ := node["Plans"].([]any)
	for _, child := range children {
		if m, ok := child.(map[string]any); ok {
			perfWalkPlan(m, visit)
		}
	}
}

// perfQueryName returns the sqlc query name, or the statement's first line.
func perfQueryName(sql string) string {
	sql = strings.TrimSpace(sql)
	if rest, ok := strings.CutPrefix(sql, "-- name: "); ok {
		return strings.Fields(rest)[0]
	}
	first, _, _ := strings.Cut(sql, "\n")
	return strings.Join(strings.Fields(first), " ")
}

func perfIsRead(sql string) bool {
	for line := range strings.SplitSeq(sql, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "--") {
			continue
		}
		word := strings.ToUpper(strings.Fields(line)[0])
		return word == "SELECT" || word == "WITH"
	}
	return false
}

// perfGuardFailures compares the two sizes: a read that issues more statements
// on the larger workspace grows with data, and a read whose statement count
// varies between identical calls cannot be compared at all.
func perfGuardFailures(small, large []perfRun) []string {
	var failures []string
	for i := range small {
		s, l := small[i], large[i]
		if !s.Stable || !l.Stable {
			failures = append(failures, fmt.Sprintf("%s: statement count varies between identical calls", s.Scenario))
		}
		if l.Statements > s.Statements {
			failures = append(failures, fmt.Sprintf("%s: %d statements at %d issues but %d at %d issues (N+1)",
				s.Scenario, s.Statements, s.Issues, l.Statements, l.Issues))
		}
	}
	return failures
}

func TestPerfRegressionGuard(t *testing.T) {
	if os.Getenv("MULTICA_PERF_GUARD") == "" {
		t.Skip("set MULTICA_PERF_GUARD=1 to run the simulated read-path benchmark")
	}
	if testHandler == nil {
		t.Skip("database not available")
	}
	reportDir := os.Getenv("MULTICA_PERF_REPORT_DIR")
	setupStart := time.Now()
	h, recorder := newPerfRecordingHandler(t)
	small := seedPerfWorkspace(t, perfSmallIssues)
	large := seedPerfWorkspace(t, perfLargeIssues)
	setup := time.Since(setupStart)

	measureStart := time.Now()
	samples := 1
	if reportDir != "" {
		samples = perfSamples
	}
	var smallRuns, largeRuns []perfRun
	for _, sc := range perfScenarios() {
		smallRuns = append(smallRuns, measurePerf(t, h, recorder, sc, small, samples, reportDir != ""))
		largeRuns = append(largeRuns, measurePerf(t, h, recorder, sc, large, samples, reportDir != ""))
	}
	measure := time.Since(measureStart)

	for i := range smallRuns {
		s, l := smallRuns[i], largeRuns[i]
		t.Logf("%-24s statements %d → %d  p50 %v → %v  p95 %v → %v  allocs %d → %d",
			s.Scenario, s.Statements, l.Statements,
			time.Duration(s.P50NS), time.Duration(l.P50NS),
			time.Duration(s.P95NS), time.Duration(l.P95NS), s.AllocsOp, l.AllocsOp)
	}
	t.Logf("setup %v, measure %v", setup.Round(time.Millisecond), measure.Round(time.Millisecond))

	if reportDir != "" {
		fixture := map[string]any{
			"issues":           []int{small.issues, large.issues},
			"hot_threads":      perfHotThreads,
			"hot_replies":      perfHotRepliesPerRun,
			"scenarios":        len(perfScenarios()),
			"workspace_digest": []string{small.digest, large.digest},
		}
		canonical, err := json.Marshal(fixture)
		if err != nil {
			t.Fatal(err)
		}
		report := map[string]any{
			"go":             runtime.Version(),
			"cpus":           runtime.NumCPU(),
			"samples":        samples,
			"warmup":         perfWarmup,
			"setup_ms":       setup.Milliseconds(),
			"measure_ms":     measure.Milliseconds(),
			"fixture":        fixture,
			"fixture_digest": fmt.Sprintf("%x", sha256.Sum256(canonical)),
			"runs":           append(smallRuns, largeRuns...),
		}
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(reportDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(reportDir, "report.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("daemon_claim", testPerfDaemonClaim)
	for _, failure := range perfGuardFailures(smallRuns, largeRuns) {
		t.Error(failure)
	}
}

// The guard must flag a statement count that grows with the workspace and one
// that drifts between identical calls, and must accept a constant count.
func TestPerfGuardFailuresDetectsGrowth(t *testing.T) {
	run := func(issues, statements int, stable bool) perfRun {
		return perfRun{Scenario: "reads", Issues: issues, Statements: statements, Stable: stable}
	}
	if got := perfGuardFailures([]perfRun{run(10, 4, true)}, []perfRun{run(1000, 4, true)}); len(got) != 0 {
		t.Fatalf("constant reads flagged: %v", got)
	}
	if got := perfGuardFailures([]perfRun{run(10, 14, true)}, []perfRun{run(1000, 1004, true)}); len(got) != 1 {
		t.Fatalf("N+1 not flagged: %v", got)
	}
	if got := perfGuardFailures([]perfRun{run(10, 4, false)}, []perfRun{run(1000, 4, true)}); len(got) != 1 {
		t.Fatalf("unstable count not flagged: %v", got)
	}
}

func BenchmarkPerfRegression(b *testing.B) {
	if testHandler == nil {
		b.Skip("database not available")
	}
	h, recorder := newPerfRecordingHandler(b)
	for _, size := range []int{perfSmallIssues, perfLargeIssues} {
		ws := seedPerfWorkspace(b, size)
		for _, sc := range perfScenarios() {
			b.Run(fmt.Sprintf("issues=%d/%s", size, sc.name), func(b *testing.B) {
				_, body, stmts := callPerf(h, recorder, sc, ws)
				if err := sc.check(ws, body); err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					callPerf(h, recorder, sc, ws)
				}
				b.StopTimer()
				b.ReportMetric(float64(len(stmts)), "queries/op")
			})
		}
	}
}

// testPerfDaemonClaim measures the actual mutating sqlc claim, then explains it
// in a rolled-back transaction so the plan check cannot dispatch another task.
func testPerfDaemonClaim(t *testing.T) {
	// Index use is meaningful only when this agent owns a selective slice of
	// the table. Without background rows the large fixture owns almost every
	// row, so a sequential scan can legitimately beat an index scan; leftover
	// rows and statistics from earlier tests then decide whether CI passes.
	// Own the background as well as the measured rows instead of relying on
	// the other tests to leave a representative task history behind.
	// Spread history over distinct owners too: a single background agent can
	// make the planner estimate that the measured agent owns half the table
	// in correlated rerun subplans, even though its real share is much smaller.
	const backgroundAgents = 100
	for i := range backgroundAgents {
		backgroundRuntime := dbfx.Runtime(t, fmt.Sprintf("perf claim background runtime %d", i))
		backgroundAgent := dbfx.Agent(t, fmt.Sprintf("perf claim background agent %d", i), backgroundRuntime)
		dbfx.Cleanup(t, testutil.DeleteTasksWhere("agent_id = $1"), backgroundAgent)
		dbfx.Exec(t, `INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority, created_at)
  SELECT $1, $2, 'completed', 0, TIMESTAMPTZ '2025-01-01' + n * INTERVAL '1 second'
  FROM generate_series(1, $3::int) n`, backgroundAgent, backgroundRuntime, 10*perfLargeIssues/backgroundAgents)
	}
	for _, size := range []int{perfSmallIssues, perfLargeIssues} {
		t.Run(fmt.Sprintf("queue=%d", size), func(t *testing.T) {
			ctx := t.Context()
			runtimeID := dbfx.Runtime(t, "perf claim runtime")
			agentID := dbfx.Agent(t, "perf claim agent", runtimeID)
			dbfx.Cleanup(t, testutil.DeleteTasksWhere("agent_id = $1"), agentID)
			dbfx.Exec(t, `INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority, created_at)
  SELECT $1, $2, 'queued', 0, TIMESTAMPTZ '2026-01-01' + n * INTERVAL '1 second'
  FROM generate_series(1, $3::int) n`, agentID, runtimeID, size)
			dbfx.Exec(t, "ANALYZE agent_task_queue")
			var first string
			dbfx.QueryRow(t, `SELECT id FROM agent_task_queue WHERE agent_id = $1 ORDER BY created_at, id LIMIT 1`, agentID).Scan(&first)
			h, recorder := newPerfRecordingHandler(t)
			recorder.take()
			start := time.Now()
			claimed, err := h.Queries.ClaimAgentTask(ctx, db.ClaimAgentTaskParams{
				AgentID: parseUUID(agentID), RuntimeID: parseUUID(runtimeID), PrepareLeaseSecs: 60,
			})
			elapsed := time.Since(start)
			if err != nil {
				t.Fatal(err)
			}
			if uuidToString(claimed.ID) != first || claimed.Status != "dispatched" {
				t.Fatalf("claim returned %s (%s), want oldest task %s dispatched", uuidToString(claimed.ID), claimed.Status, first)
			}
			stmts := recorder.take()
			if len(stmts) != 1 || perfQueryName(stmts[0].SQL) != "ClaimAgentTask" {
				t.Fatalf("claim must use one statement: %v", stmts)
			}
			dbfx.Exec(t, "UPDATE agent_task_queue SET status = 'queued', dispatched_at = NULL WHERE id = $1", first)
			tx, err := testPool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			var raw []byte
			if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+stmts[0].SQL, stmts[0].Args...).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var plans []struct{ Plan map[string]any }
			if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
				t.Fatalf("invalid claim plan: %s (%v)", raw, err)
			}
			if size == perfLargeIssues {
				perfWalkPlan(plans[0].Plan, func(node map[string]any) {
					if node["Node Type"] == "Seq Scan" && node["Relation Name"] == "agent_task_queue" {
						t.Errorf("daemon_claim: sequential scan of agent_task_queue at %d tasks: %s", size, raw)
					}
				})
			}
			t.Logf("daemon_claim queue=%d statements=1 duration=%v", size, elapsed)
		})
	}
}

func TestPerfRecorderHandlesBatchQueryEnd(t *testing.T) {
	recorder := &perfRecorder{}
	recorder.TraceQueryEnd(context.Background(), nil, pgx.TraceQueryEndData{})
	ctx := recorder.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
	recorder.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: context.Canceled})
	stmts := recorder.take()
	if len(stmts) != 1 || stmts[0].Err != context.Canceled {
		t.Fatalf("lost query error: %+v", stmts)
	}
}
