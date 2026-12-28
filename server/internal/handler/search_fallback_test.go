package handler

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// slowScoringStarter stalls any typo statement that scores the named column.
type slowScoringStarter struct {
	txStarter
	column string
}

func (s slowScoringStarter) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.txStarter.Begin(ctx)
	return slowScoringTx{Tx: tx, column: s.column}, err
}

type slowScoringTx struct {
	pgx.Tx
	column string
}

func (tx slowScoringTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "word_similarity") && (strings.Contains(sql, "LOWER(COALESCE("+tx.column) || strings.Contains(sql, "LOWER("+tx.column+")")) {
		return tx.Tx.Query(ctx, cancellationSleepQuery)
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func TestSearchTypoFallbackKeepsHitsWhenBodiesTimeOut(t *testing.T) {
	title := dbfx.Issue(t, "Khuyến mãi mùa hè")
	desc := dbfx.Issue(t, "plain holder five", testutil.Cols{"description": "khuyến mãi mùa hè"})
	for column, want := range map[string][]string{
		"i.description": {title},
		"c.content":     {title, desc},
	} {
		h := *testHandler
		h.TxStarter = slowScoringStarter{txStarter: testPool, column: column}
		got := h.withTypoFallback(context.Background(), nil, "khuyen mia mua he", 0, 20, parseUUID(testWorkspaceID), true, nil, pgtype.UUID{})
		var ids []string
		for _, r := range got {
			ids = append(ids, uuidToString(r.issue.ID))
		}
		if !slices.Equal(ids, want) {
			t.Errorf("stalled %s: got %v, want %v", column, ids, want)
		}
	}
}

func TestSearchTypoFallbackStopsWhenPageIsFull(t *testing.T) {
	title := dbfx.Issue(t, "quartz zephyr")
	description := dbfx.Issue(t, "plain description holder", testutil.Cols{"description": "quartz zephyr"})
	comment := dbfx.Issue(t, "plain comment holder")
	dbfx.Comment(t, comment, "quartz zephyr")
	h, recorder := newPerfRecordingHandler(t)
	want := []string{title, description, comment}

	for _, limit := range []int{1, 2, 3} {
		got := h.withTypoFallback(t.Context(), nil, "quatrz zephyr", 0, limit, parseUUID(testWorkspaceID), true, nil, pgtype.UUID{})
		var ids []string
		for _, row := range got {
			ids = append(ids, uuidToString(row.issue.ID))
		}
		if !slices.Equal(ids, want[:limit]) {
			t.Fatalf("limit %d: got %v, want %v", limit, ids, want[:limit])
		}
		scored := 0
		for _, statement := range recorder.take() {
			if strings.Contains(statement.SQL, "word_similarity(") {
				scored++
			}
		}
		if scored != limit {
			t.Errorf("limit %d: ran %d scoring queries, want %d", limit, scored, limit)
		}
	}
}

func TestSearchAccentedQueryKeepsDescriptionSnippet(t *testing.T) {
	id := dbfx.Issue(t, "nhập liệu rồi đăng tải", testutil.Cols{"description": "nhập liệu rồi đăng tải"})
	for _, issue := range searchIssuesAs(t, testUserID, "nhập đăng") {
		if issue.ID == id && issue.MatchedDescriptionSnippet != nil {
			return
		}
	}
	t.Error("accented multi-word query lost the description snippet")
}

func TestSearchTreatsFullWidthWildcardsLiterally(t *testing.T) {
	plain := dbfx.Issue(t, "wildcard free holder")
	for _, q := range []string{"％", "＿", "﹪", "＼", "∖", "﹨"} {
		if got := searchIssueIDs(t, q); slices.Contains(got, plain) {
			t.Errorf("issue search %q matched a title without it", q)
		}
	}
}
