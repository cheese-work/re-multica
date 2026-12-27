package handler

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestFuzzyCommentIndexPreservesResults(t *testing.T) {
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
			got, err := readIssueSearchResults(context.Background(), testPool, 10*time.Second, sql, args)
			if err != nil {
				t.Fatal(err)
			}
			want, err := readIssueSearchResults(context.Background(), testPool, 10*time.Second, old, args)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("query=%q closed=%t indexed=%+v exhaustive=%+v", query, closed, got, want)
			}
		}
	}
}
