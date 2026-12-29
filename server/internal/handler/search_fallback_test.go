package handler

import (
	"context"
	"errors"
	"net/http"
	"net/url"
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
	fault  error
}

func (s slowScoringStarter) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.txStarter.Begin(ctx)
	return slowScoringTx{Tx: tx, column: s.column, fault: s.fault}, err
}

type slowScoringTx struct {
	pgx.Tx
	column string
	fault  error
}

func (tx slowScoringTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	scoresColumn := strings.Contains(sql, "LOWER(COALESCE("+tx.column+",") || strings.Contains(sql, ", "+tx.column+")")
	if strings.Contains(sql, "word_similarity") && scoresColumn {
		if tx.fault != nil {
			return nil, tx.fault
		}
		return tx.Tx.Query(ctx, cancellationSleepQuery)
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func TestSearchTypoFallbackKeepsHitsWhenBodiesTimeOut(t *testing.T) {
	title := dbfx.Issue(t, "Khuyến mãi mùa hè")
	desc := dbfx.Issue(t, "plain holder five", testutil.Cols{"description": "khuyến mãi mùa hè"})
	for column, want := range map[string][]string{
		"i.description":    {title},
		"f.folded_content": {title, desc},
	} {
		h := *testHandler
		h.TxStarter = slowScoringStarter{txStarter: testPool, column: column}
		got, err := h.withTypoFallback(context.Background(), nil, "khuyen mia mua he", 0, 20, parseUUID(testWorkspaceID), true, nil, pgtype.UUID{})
		if err == nil {
			t.Errorf("stalled %s returned no error", column)
		}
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
		got, err := h.withTypoFallback(t.Context(), nil, "quatrz zephyr", 0, limit, parseUUID(testWorkspaceID), true, nil, pgtype.UUID{})
		if err != nil {
			t.Fatalf("limit %d: %v", limit, err)
		}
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

func TestSearchIssuesReportsIncompleteFuzzyComments(t *testing.T) {
	query := "quatrz xenon"
	want := []string{
		dbfx.Issue(t, "first comment match"),
		dbfx.Issue(t, "second comment match"),
	}
	for _, id := range want {
		dbfx.Comment(t, id, "quartz xenon")
	}
	slices.Sort(want)
	params := url.Values{"q": {query}, "allow_partial": {"true"}}
	req := func() *http.Request { return newRequest(http.MethodGet, searchIssuesPath(params), nil) }

	var complete partialSearchResponse
	testutil.Call(t, testHandler.SearchIssues, req()).Want(http.StatusOK).JSON(&complete)
	if got := complete.ids(); !slices.Equal(got, want) || complete.CommentsIncomplete != nil {
		t.Fatalf("complete fuzzy search = %+v, want both comment hits with no incomplete flag", complete)
	}

	h := *testHandler
	h.TxStarter = slowScoringStarter{txStarter: testPool, column: "f.folded_content"}
	var partial partialSearchResponse
	testutil.Call(t, h.SearchIssues, req()).Want(http.StatusOK).JSON(&partial)
	if len(partial.Issues) != 0 || partial.CommentsIncomplete == nil || !*partial.CommentsIncomplete {
		t.Errorf("timed-out fuzzy search = %+v, want empty results with comments_incomplete=true", partial)
	}

	params.Del("allow_partial")
	testutil.Call(t, h.SearchIssues, req()).Want(http.StatusServiceUnavailable)
}

func TestSearchIssuesReportsNonTimeoutFuzzyFailure(t *testing.T) {
	query := "quatrz jasper"
	id := dbfx.Issue(t, "quartz jasper")
	h := *testHandler
	h.TxStarter = slowScoringStarter{txStarter: testPool, column: "f.folded_content", fault: errors.New("injected fuzzy comment failure")}
	params := url.Values{"q": {query}, "allow_partial": {"true"}}
	req := func() *http.Request { return newRequest(http.MethodGet, searchIssuesPath(params), nil) }
	var partial partialSearchResponse
	testutil.Call(t, h.SearchIssues, req()).Want(http.StatusOK).JSON(&partial)
	if got := partial.ids(); !slices.Equal(got, []string{id}) || partial.CommentsIncomplete == nil || !*partial.CommentsIncomplete {
		t.Fatalf("fuzzy failure response = %+v, want earlier title hit and comments_incomplete=true", partial)
	}
	params.Del("allow_partial")
	testutil.Call(t, h.SearchIssues, req()).Want(http.StatusInternalServerError)
}
