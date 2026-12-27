package handler

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5/pgtype"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// Opt-in wall-clock gate; normal CI still exercises search correctness.
func TestSearchFuzzyEndpointPerformance(t *testing.T) {
	if os.Getenv("RC798_PROFILE") == "" {
		t.Skip("set RC798_PROFILE=1")
	}
	w := seedPerfWorkspace(t, 1000)
	h, recorder := newPerfRecordingHandler(t)
	dbfx.Exec(t, `UPDATE comment SET content = content || repeat('Review deployment settings and verify retry behaviour with regression coverage. ', 60) WHERE workspace_id=$1`, w.workspaceID)
	dbfx.Exec(t, `UPDATE comment SET content = content || ' deployment configuration' WHERE workspace_id=$1 AND issue_id IN (SELECT id FROM issue WHERE workspace_id=$1 ORDER BY number LIMIT 10)`, w.workspaceID)
	dbfx.Exec(t, `ANALYZE comment`)
	for _, q := range []string{"zzqxjv wkpq", "confguration"} {
		var samples []time.Duration
		for n := 0; n < 28; n++ {
			start := time.Now()
			rec := httptest.NewRecorder()
			h.SearchIssues(rec, perfRequest(w, "/api/issues/search?include_closed=true&q="+url.QueryEscape(q)))
			elapsed := time.Since(start)
			stmts := recorder.take()
			if n == 4 && q == "zzqxjv wkpq" {
				for _, st := range stmts {
					t.Logf("actual SQL=%s args=%v", st.SQL, st.Args)
				}
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("%s status=%d %s", q, rec.Code, rec.Body.String())
			}
			var payload struct {
				Issues []SearchIssueResponse `json:"issues"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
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
		if samples[23] >= 500*time.Millisecond {
			t.Errorf("%q endpoint p95=%s exceeds 500ms", q, samples[23])
		}
	}
}
