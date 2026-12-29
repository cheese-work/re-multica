package handler

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"
)

// Replay the deployed endpoint against synthetic comments sized using the live
// folded-body and distinct-trigram percentiles sampled for RC-798.
func TestRC798X99EndpointReplay(t *testing.T) {
	if os.Getenv("RC798_X99_REPLAY") != "1" {
		t.Skip("set RC798_X99_REPLAY=1 with a disposable migrated database")
	}
	const issueCount = 1050
	const commentCount = 10760
	workspaceID := dbfx.Workspace(t, "RC-798 replay", fmt.Sprintf("rc798-replay-%d", time.Now().UnixNano()))
	dbfx.Member(t, workspaceID, testUserID, "owner")
	dbfx.Cleanup(t, "DELETE FROM issue WHERE workspace_id = $1", workspaceID)
	dbfx.Cleanup(t, "DELETE FROM comment WHERE workspace_id = $1", workspaceID)
	dbfx.Exec(t, `INSERT INTO issue (workspace_id, title, description, number, status, creator_type, creator_id, updated_at)
		SELECT $1, 'Replay issue ' || n, repeat('Review notes for the weekly release and account checks. ', 16),
		       n, CASE WHEN n % 5 < 2 THEN 'done' ELSE 'in_progress' END,
		       'member', $2, timestamptz '2026-01-01 00:00:00+00' + n * interval '1 minute'
		FROM generate_series(1, $3::int) n`, workspaceID, testUserID, issueCount)
	dbfx.Exec(t, `WITH sizes AS (
		SELECT n, 1 + (n - 1) % $3::int AS number,
		       CASE WHEN n % 100 < 20 THEN 380 WHEN n % 100 < 50 THEN 892
		            WHEN n % 100 < 82 THEN 1100 WHEN n % 100 < 95 THEN 2178 ELSE 2700 END AS bytes
		FROM generate_series(1, $4::int) n
	)
	INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, type)
	SELECT i.id, i.workspace_id, 'member', $2, left(tokens.body || repeat(
	       ' review notes about the weekly release, browser layout, account checks and retry behaviour.', 40), s.bytes)
	       || CASE WHEN s.n IN (12, 17) THEN ' deployment notification database engine'
	               WHEN s.n <= 50 AND s.n % 5 < 2 THEN ' tìm kiếm'
	               ELSE '' END, 'comment'
	FROM sizes s JOIN issue i ON i.workspace_id = $1 AND i.number = s.number
	CROSS JOIN LATERAL (
		SELECT left(string_agg(left(md5((s.n * 401 + word)::text), 4 + word % 5), ' ' ORDER BY word),
		            s.bytes * CASE WHEN s.bytes < 1000 THEN 45 WHEN s.bytes < 2000 THEN 40 ELSE 41 END / 100) AS body
		FROM generate_series(1, 155) word
	) tokens`, workspaceID, testUserID, issueCount, commentCount)
	dbfx.Exec(t, "ANALYZE issue; ANALYZE comment; ANALYZE comment_search_body")

	var count int
	var bytes, trigrams []int32
	err := testPool.QueryRow(t.Context(), `SELECT count(*),
		percentile_disc(ARRAY[0.5,0.95]) WITHIN GROUP (ORDER BY octet_length(folded_content)),
		percentile_disc(ARRAY[0.5,0.95]) WITHIN GROUP (ORDER BY cardinality(show_trgm(folded_content)))
		FROM comment_search_body WHERE workspace_id = $1`, workspaceID).Scan(&count, &bytes, &trigrams)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("fixture issues=%d comments=%d folded bytes p50/p95=%v distinct trigrams p50/p95=%v", issueCount, count, bytes, trigrams)
	if count != commentCount || trigrams[0] < 390 || trigrams[0] > 440 || trigrams[1] < 755 || trigrams[1] > 851 {
		t.Fatal("fixture outside the calibrated live volume or trigram range")
	}
	var buffers, workMem, workers, perGather, processes string
	if err := testPool.QueryRow(t.Context(), `SELECT current_setting('shared_buffers'),
		current_setting('work_mem'), current_setting('max_parallel_workers'),
		current_setting('max_parallel_workers_per_gather'), current_setting('max_worker_processes')`).
		Scan(&buffers, &workMem, &workers, &perGather, &processes); err != nil {
		t.Fatal(err)
	}
	t.Logf("postgres shared_buffers=%s work_mem=%s max_parallel_workers=%s max_parallel_workers_per_gather=%s max_worker_processes=%s handler_work_mem_mb=%d",
		buffers, workMem, workers, perGather, processes, configuredSearchWorkMemMB)

	h, recorder := newPerfRecordingHandler(t)
	for _, tc := range []struct {
		name, query   string
		includeClosed bool
		wantCount     int
	}{
		{name: "no_match", query: "zzqxjv wkpq"},
		{name: "typo_deployment", query: "deploymnet", wantCount: 2},
		{name: "typo_notification", query: "notificaiton", wantCount: 2},
		{name: "two_word_typo", query: "databse engne", wantCount: 2},
		{name: "closed_diacritics", query: "tim kiem", includeClosed: true, wantCount: 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Score the original comment bodies without the endpoint deadline or
			// derived storage. This fixture has only comment-source matches.
			rows, err := testPool.Query(t.Context(), `WITH matches AS (
				SELECT i.id::text AS id, i.updated_at, c.content,
				       word_similarity(public.search_fold($2), public.search_fold(lower(c.content))) AS score
				FROM comment c JOIN issue i ON i.id = c.issue_id
				WHERE c.workspace_id = $1 AND i.workspace_id = $1 AND ($3 OR i.status <> 'done')
			), best AS (
				SELECT DISTINCT ON (id) * FROM matches WHERE
				  CASE WHEN $3 THEN public.search_fold(lower(content)) LIKE '%' || $2 || '%'
				       ELSE score >= 0.4 END
				ORDER BY id, score DESC
			)
			SELECT id, content FROM best ORDER BY score DESC, updated_at DESC, id`, workspaceID, tc.query, tc.includeClosed)
			if err != nil {
				t.Fatal(err)
			}
			type hit struct{ id, snippet string }
			var expected []hit
			for rows.Next() {
				var id, content string
				if err := rows.Scan(&id, &content); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				expected = append(expected, hit{id, extractSnippet(content, tc.query)})
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if len(expected) != tc.wantCount {
				t.Fatalf("oracle returned %d hits, want %d", len(expected), tc.wantCount)
			}
			// Strict ranking differs from fuzzy ranking. All 20 strict matches
			// fit on the first page, so compare membership and snippets.
			byID := func(a, b hit) int { return cmp.Compare(a.id, b.id) }
			if tc.includeClosed {
				slices.SortFunc(expected, byID)
			}

			const samples = 20
			var timings []time.Duration
			var incomplete, failed, unequal int
			for n := -2; n < samples; n++ {
				params := url.Values{"q": {tc.query}, "allow_partial": {"true"}}
				if tc.includeClosed {
					params.Set("include_closed", "true")
				}
				req := httptest.NewRequest(http.MethodGet, "/api/issues/search?"+params.Encode(), nil)
				req.Header.Set("X-User-ID", testUserID)
				req.Header.Set("X-Workspace-ID", workspaceID)
				rec := httptest.NewRecorder()
				start := time.Now()
				h.SearchIssues(rec, req)
				elapsed := time.Since(start)
				stmts := recorder.take()
				if n < 0 {
					continue
				}
				timings = append(timings, elapsed)
				var payload struct {
					Issues             []SearchIssueResponse `json:"issues"`
					CommentsIncomplete bool                  `json:"comments_incomplete"`
				}
				if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &payload) != nil {
					failed++
					t.Logf("sample=%d status=%d response=%s", n+1, rec.Code, rec.Body.String())
					continue
				}
				if payload.CommentsIncomplete || (!tc.includeClosed && completeFuzzySample(stmts) != nil) {
					incomplete++
				}
				var actual []hit
				for _, issue := range payload.Issues {
					var snippet string
					if issue.MatchedCommentSnippet != nil {
						snippet = *issue.MatchedCommentSnippet
					}
					actual = append(actual, hit{issue.ID, snippet})
				}
				if tc.includeClosed {
					slices.SortFunc(actual, byID)
				}
				if !slices.Equal(actual, expected) {
					unequal++
				}
			}
			slices.Sort(timings)
			p50, p95 := timings[9], timings[18]
			t.Logf("n=%d p50=%s p95=%s hits=%d incomplete=%d http_errors=%d unequal=%d",
				samples, p50, p95, len(expected), incomplete, failed, unequal)
			if p95 > 750*time.Millisecond || incomplete+failed+unequal > 0 {
				t.Error("endpoint missed the 750 ms, completeness or parity gate")
			}
		})
	}
}
