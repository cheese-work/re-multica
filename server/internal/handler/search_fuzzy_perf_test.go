package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Opt-in wall-clock gate; normal CI still exercises search correctness.
func TestSearchFuzzyEndpointPerformance(t *testing.T) {
	if os.Getenv("RC798_PROFILE") == "" {
		t.Skip("set RC798_PROFILE=1")
	}
	w := seedPerfWorkspace(t, 1000)
	if os.Getenv("RC798_NEIGHBOR") != "" {
		neighbor := seedPerfWorkspace(t, 3000)
		dbfx.Exec(t, `UPDATE comment SET content=content || repeat('Review deployment settings and verify retry behaviour with regression coverage. ',12) || ' configuration ui login' WHERE workspace_id=$1`, neighbor.workspaceID)
	}
	h, recorder := newPerfRecordingHandler(t)
	// Synthetic discussions vary in size and include repeated long bodies.
	dbfx.Exec(t, `INSERT INTO comment (issue_id,workspace_id,author_type,author_id,content,type)
     SELECT issue_id,workspace_id,author_type,author_id,content,'comment'
     FROM comment CROSS JOIN generate_series(1,2) n WHERE workspace_id=$1`, w.workspaceID)
	dbfx.Exec(t, `UPDATE comment SET content=content || repeat('Review deployment settings and verify retry behaviour with regression coverage. ',12) WHERE workspace_id=$1`, w.workspaceID)
	dbfx.Exec(t, `UPDATE comment SET content=content || ' deployment configuration' WHERE workspace_id=$1 AND issue_id IN (SELECT id FROM issue WHERE workspace_id=$1 ORDER BY number LIMIT 10)`, w.workspaceID)
	var count, bytes int64
	if err := testPool.QueryRow(context.Background(), `SELECT count(*),sum(octet_length(content)) FROM comment WHERE workspace_id=$1`, w.workspaceID).Scan(&count, &bytes); err != nil {
		t.Fatal(err)
	}
	t.Logf("fixture issues=1000 comments=%d bytes=%d", count, bytes)
	if count < 12000 || bytes < 12000000 {
		t.Fatal("fixture below synthetic size floor")
	}
	dbfx.Exec(t, `ANALYZE comment`)
	server := httptest.NewServer(http.HandlerFunc(h.SearchIssues))
	defer server.Close()
	client := server.Client()
	queriesToRun := []string{"zzqxjv wkpq", "confguration", "ui login"}
	if os.Getenv("RC798_SHORT") != "" {
		queriesToRun = []string{"ui login"}
	}
	for _, q := range queriesToRun {
		var samples []time.Duration
		for n := 0; n < 28; n++ {
			start := time.Now()
			request, err := http.NewRequest(http.MethodGet, server.URL+"/api/issues/search?include_closed=true&q="+url.QueryEscape(q), nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("X-User-ID", testUserID)
			request.Header.Set("X-Workspace-ID", w.workspaceID)
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			elapsed := time.Since(start)
			stmts := recorder.take()
			if n == 4 {
				for _, st := range stmts {
					t.Logf("elapsed=%s err=%v SQL=%s args=%v", st.Elapsed, st.Err, st.SQL, st.Args)
				}
			}
			if err := completeFuzzySample(stmts); err != nil {
				for _, st := range stmts {
					if !strings.HasPrefix(st.SQL, "WITH scored") {
						continue
					}
					planErr := runSearchQueryWithTimeout(context.Background(), testPool, 3*time.Second, "EXPLAIN "+st.SQL, st.Args, true, func(rows pgx.Rows) error {
						for rows.Next() {
							var line string
							if err := rows.Scan(&line); err != nil {
								return err
							}
							t.Log(line)
						}
						return rows.Err()
					})
					if planErr != nil {
						t.Logf("failed-sample plan: %v", planErr)
					}
				}
				t.Fatalf("query=%q sample=%d: %v statements=%+v", q, n, err, stmts)
			}
			if response.StatusCode != http.StatusOK {
				t.Fatalf("%s status=%d %s", q, response.StatusCode, string(body))
			}
			var payload struct {
				Issues []SearchIssueResponse `json:"issues"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatal(err)
			}
			want := 0
			if q == "confguration" {
				want = 10
			}
			if len(payload.Issues) != want {
				t.Fatalf("%q returned %d issues, want %d", q, len(payload.Issues), want)
			}
			if n >= 3 {
				samples = append(samples, elapsed)
			}
		}
		strict, args := buildSearchQuery(q, strings.Fields(q), 0, false, true, nil, pgtype.UUID{})
		args[3] = parseUUID(w.workspaceID)
		args[len(args)-2], args[len(args)-1] = 20, 0
		queries := []string{strict}
		params := [][]any{args}
		for _, source := range fuzzySources {
			sql, values := buildFuzzySearchQuery(source, q, parseUUID(w.workspaceID), 20, true, nil, pgtype.UUID{})
			queries = append(queries, sql)
			params = append(params, values)
		}
		for i, sql := range queries {
			tx, err := testPool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(context.Background(), "SET LOCAL plan_cache_mode=force_custom_plan; SET LOCAL pg_trgm.word_similarity_threshold=0.4"); err != nil {
				t.Fatal(err)
			}
			rows, err := tx.Query(context.Background(), "EXPLAIN (ANALYZE, BUFFERS) "+sql, params[i]...)
			if err != nil {
				t.Fatal(err)
			}
			var lines []string
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				lines = append(lines, line)
			}
			rows.Close()
			err = rows.Err()
			_ = tx.Rollback(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("query=%q source=%d\n%s", q, i, strings.Join(lines, "\n"))
		}
		slices.Sort(samples)
		t.Logf("%q endpoint p50=%s p95=%s", q, samples[12], samples[23])
		if samples[23] > 750*time.Millisecond {
			t.Errorf("%q endpoint p95=%s exceeds 750ms", q, samples[23])
		}
	}
}

// HTTP 200 and an empty result cannot distinguish no match from a canceled
// fallback. Require all three sources to finish without a database error.
func completeFuzzySample(stmts []perfStatement) error {
	completed := 0
	for _, st := range stmts {
		if st.Err != nil {
			return fmt.Errorf("search statement failed: %w", st.Err)
		}
		if strings.Contains(st.SQL, "word_similarity(") {
			completed++
		}
	}
	if completed != 3 {
		return fmt.Errorf("completed fuzzy sources=%d, want 3", completed)
	}
	return nil
}

func TestFuzzyPerformanceRejectsIncompleteSearch(t *testing.T) {
	valid := []perfStatement{{SQL: "word_similarity("}, {SQL: "word_similarity("}, {SQL: "word_similarity("}}
	if err := completeFuzzySample(valid); err != nil {
		t.Fatal(err)
	}
	if err := completeFuzzySample(valid[:2]); err == nil {
		t.Fatal("accepted a skipped source")
	}
	valid[2].Err = context.DeadlineExceeded
	if err := completeFuzzySample(valid); err == nil {
		t.Fatal("accepted timeout with empty results")
	}
}
