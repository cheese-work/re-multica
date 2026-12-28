package handler

import (
	"fmt"
	"strings"
)

// buildCommentSearchInput returns the probe CTE, the comment rows to score and
// the final scope. The probe aliases stored folds as c to reuse the comment scope.
func buildCommentSearchInput(phrase string, terms []string, hasNum bool, phraseContainsParam string, termContainsParams []string, commentWhere string) (string, string, string) {
	// A small probe chooses the cheaper plan; it never bounds search results.
	// Sparse matches use GIN; broad matches scan the stored folds.
	const commentJoin = "comment c JOIN comment_search_body f ON f.comment_id = c.id AND f.workspace_id = c.workspace_id"
	const commentProjection = "c.issue_id, c.id, c.created_at, c.workspace_id, c.content, f.folded_content"
	commentInput := "(SELECT " + commentProjection + " FROM " + commentJoin + ") c"
	commentProbe := ""
	if indexableSearchTerms(phrase, terms) {
		patterns := append([]string{phraseContainsParam}, termContainsParams...)
		predicates := make([]string, 0, len(patterns))
		for _, pattern := range patterns {
			predicates = append(predicates, "c.folded_content LIKE "+indexedFoldSQL(pattern))
		}
		predicate := "(" + strings.Join(predicates, " OR ") + ")"
		// A sparse probe already contains all candidate IDs. Hydrate those
		// rows directly instead of repeating the same GIN rechecks.
		commentProbe = fmt.Sprintf(`comment_probe AS MATERIALIZED (
			SELECT c.comment_id FROM comment_search_body c WHERE %s AND %s LIMIT 64
		),`, commentWhere, predicate)
		commentInput = fmt.Sprintf(`(
      SELECT %[1]s FROM %[2]s JOIN comment_probe cp ON cp.comment_id = c.id
      WHERE (SELECT count(*) FROM comment_probe)<64
      UNION ALL
      SELECT %[1]s FROM %[2]s WHERE %[3]s AND (SELECT count(*) FROM comment_probe)=64
     ) c`, commentProjection, commentJoin, commentWhere)
	} else if !hasNum && len(termContainsParams) > 1 {
		// A match must contain each term somewhere on the issue. If one term
		// has a usable trigram, first find its issues across title/description
		// and comments, then keep ALL comments on those issues for short terms.
		for n, term := range terms {
			if !indexableSearchTerms(term, nil) {
				continue
			}
			commentProbe = fmt.Sprintf(`short_term_issues AS MATERIALIZED (
       SELECT im.issue_id FROM issue_matches im WHERE im.title_term_%d OR im.description_term_%d
       UNION SELECT c.issue_id FROM comment_search_body c WHERE %s AND c.folded_content LIKE %s
      ),`, n, n, commentWhere, indexedFoldSQL(termContainsParams[n]))
			commentWhere += " AND c.issue_id IN (SELECT issue_id FROM short_term_issues)"
			break
		}
	}
	return commentProbe, commentInput, commentWhere
}
