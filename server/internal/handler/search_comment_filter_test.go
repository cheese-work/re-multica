package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

// TestBuildSearchQuery_MixedCommentFilter checks that unrelated comments on
// an anchored issue never reach raw normalization.
func TestBuildSearchQuery_MixedCommentFilter(t *testing.T) {
	issueID := dbfx.Issue(t, "mixed search fixture")
	dbfx.Comment(t, issueID, "résumé")
	dbfx.Comment(t, issueID, "ui")
	dbfx.Comment(t, issueID, "unrelated body")

	const phrase = "resume ui"
	query, args := buildSearchQuery(phrase, splitSearchTerms(phrase), 0, false, true, nil, pgtype.UUID{})
	args[3] = testWorkspaceID
	args[len(args)-2] = 20
	args[len(args)-1] = 0

	var raw []byte
	err := testPool.QueryRow(t.Context(), "EXPLAIN (ANALYZE, FORMAT JSON, TIMING OFF) "+query, args...).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	var plan []struct {
		Plan commentFilterPlanNode
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	cte := plan[0].Plan.find(func(n *commentFilterPlanNode) bool { return n.SubplanName == "CTE comment_matches" })
	if cte == nil {
		t.Fatal("missing comment_matches plan")
	}
	rows := cte.find(func(n *commentFilterPlanNode) bool { return strings.Contains(n.Filter, "comment_rows.phrase") })
	if rows == nil {
		t.Fatal("missing comment row filter")
	}
	if rows.RowsRemovedByFilter != 0 {
		t.Fatalf("%d unrelated comments reached raw normalization", rows.RowsRemovedByFilter)
	}

	got := runBuiltSearchForParity(t, phrase, true, nil, 20, 0)
	if row, ok := findSearchParityRow(got, issueID); !ok || row.matchSource != "comment" || row.matchedCommentContent != "" {
		t.Fatalf("expected a split-comment match with no same-comment snippet, got %#v", got)
	}
}

type commentFilterPlanNode struct {
	SubplanName         string                  `json:"Subplan Name"`
	Filter              string                  `json:"Filter"`
	RowsRemovedByFilter int                     `json:"Rows Removed by Filter"`
	Plans               []commentFilterPlanNode `json:"Plans"`
}

func (n *commentFilterPlanNode) find(match func(*commentFilterPlanNode) bool) *commentFilterPlanNode {
	if match(n) {
		return n
	}
	for i := range n.Plans {
		if found := n.Plans[i].find(match); found != nil {
			return found
		}
	}
	return nil
}
