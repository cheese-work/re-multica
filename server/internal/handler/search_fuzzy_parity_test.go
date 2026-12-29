package handler

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestStoredFuzzyCommentsPreserveResults(t *testing.T) {
	a := dbfx.Issue(t, "plain index holder")
	b := dbfx.Issue(t, "other index holder")
	dbfx.Comment(t, a, "kiểm thử hồi quy giao diện")
	dbfx.Comment(t, a, "kiểm thử hồi quy giao diện")
	dbfx.Comment(t, b, "configuration deployment")
	dbfx.Comment(t, b, "cấu hình máy chủ dự phòng")
	// Compare full rows (including selected comment/snippet) against the old
	// exhaustive numeric-score query, independent of the index operator.
	for _, query := range []string{"kiem thu hoi quy giao dein", "confguration", "cau hinh mya chu", "zzqxjv wkpq", "configuration", "giao dien", "cfg"} {
		for _, closed := range []bool{false, true} {
			sql, args := buildFuzzySearchQuery(fuzzySources[2], query, parseUUID(testWorkspaceID), 20, closed, []string{"done", "cancelled"}, pgtype.UUID{})
			tail := sql[strings.Index(sql, "\n\tSELECT i.id,"):]
			scope := "c.workspace_id = $2 AND i.workspace_id = $2"
			if !closed {
				scope += " AND NOT (i.status = ANY($3::text[]))"
			}
			old := fmt.Sprintf(`WITH best AS (
    SELECT DISTINCT ON (i.id) i.id, %s AS score, c.id AS comment_id
    FROM comment c JOIN issue i ON i.id=c.issue_id WHERE %s
    AND %s >= 0.4 ORDER BY i.id, score DESC, comment_id
   )`, fuzzyScore("c.content"), scope, fuzzyScore("c.content")) + tail
			got, err := readIssueSearchResults(context.Background(), testPool, 10*time.Second, sql, args, true)
			if err != nil {
				t.Fatal(err)
			}
			want, err := readIssueSearchResults(context.Background(), testPool, 10*time.Second, old, args, false)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("query=%q closed=%t indexed=%+v exhaustive=%+v", query, closed, got, want)
			}
		}
	}
}

func TestSearchShortTermsSpanComments(t *testing.T) {
	id := dbfx.Issue(t, "short-term holder")
	dbfx.Comment(t, id, "ui")
	dbfx.Comment(t, id, "login")
	title := dbfx.Issue(t, "login portal")
	dbfx.Comment(t, title, "ui")
	if got := searchIssueIDs(t, "ui login"); !slices.Contains(got, title) {
		t.Fatalf("long term in title lost: %v", got)
	}
	if got := searchIssueIDs(t, "ui login"); !slices.Contains(got, id) {
		t.Fatalf("short terms in different comments lost: %v", got)
	}
}

func TestSearchCommentProbeDoesNotLimitResults(t *testing.T) {
	token := fmt.Sprintf("probe%d", time.Now().UnixNano())
	// Exercise both sides of the plan-selection threshold and pagination.
	for n := 0; n < 80; n++ {
		id := dbfx.Issue(t, fmt.Sprintf("probe holder %d", n))
		dbfx.Comment(t, id, token+" login")
	}
	for _, limit := range []int{10, 100} {
		got := runBuiltSearchForParity(t, token, true, nil, limit, 0)
		want := min(limit, 80)
		if len(got) != want {
			t.Fatalf("limit=%d got=%d want=%d", limit, len(got), want)
		}
	}
	got := runBuiltSearchForParity(t, token, true, nil, 100, 20)
	if len(got) != 60 {
		t.Fatalf("offset=20 got=%d want=60", len(got))
	}
}

func TestStoredCommentFoldTracksWrites(t *testing.T) {
	id := dbfx.Issue(t, "fold maintenance holder")
	commentID := dbfx.Comment(t, id, "Tìm kiếm lần đầu")
	assertFold := func(want string) {
		t.Helper()
		var got string
		err := testPool.QueryRow(t.Context(),
			"SELECT folded_content FROM comment_search_body WHERE comment_id = $1 AND workspace_id = $2",
			commentID, testWorkspaceID).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("stored fold = %q, %v; want %q", got, err, want)
		}
	}
	assertFold("tim kiem lan dau")
	dbfx.Exec(t, "UPDATE comment SET content = 'Đã cập nhật' WHERE id = $1", commentID)
	assertFold("da cap nhat")
	dbfx.Exec(t, "DELETE FROM comment WHERE id = $1", commentID)
	var remaining bool
	err := testPool.QueryRow(t.Context(),
		"SELECT EXISTS (SELECT 1 FROM comment_search_body WHERE comment_id = $1)", commentID).Scan(&remaining)
	if err != nil || remaining {
		t.Fatalf("deleted comment has stored fold = %t, %v", remaining, err)
	}
}
