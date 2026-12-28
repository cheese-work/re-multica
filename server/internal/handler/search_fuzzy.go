package handler

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/dbreader"
)

const (
	fuzzySearchThreshold = 0.4 // lowest pg_trgm word_similarity that matches
	fuzzySearchMinRunes  = 3   // two letters share too few trigrams
	fuzzySearchTimeout   = time.Second
)

func shouldRunFuzzyFallback(query string, offset, results int) bool {
	_, hasNum := parseQueryNumber(query)
	return results == 0 && offset == 0 && !hasNum && utf8.RuneCountInString(query) >= fuzzySearchMinRunes
}

// withTypoFallback returns completed sources' hits alongside any error.
func (h *Handler) withTypoFallback(ctx context.Context, found []searchResult, query string, offset, limit int, workspaceID pgtype.UUID, includeClosed bool, terminalStatusKeys []string, projectID pgtype.UUID, hiddenProjectIDs ...pgtype.UUID) ([]searchResult, error) {
	if !shouldRunFuzzyFallback(query, offset, len(found)) {
		return found, nil
	}
	ctx, cancel := context.WithTimeout(ctx, fuzzySearchTimeout)
	defer cancel()
	for _, source := range fuzzySources {
		if len(found) >= limit {
			break
		}
		sqlQuery, args := buildFuzzySearchQuery(source, query, workspaceID, limit, includeClosed, terminalStatusKeys, projectID, hiddenProjectIDs...)
		near, err := dbreader.ReadTx(ctx, h.ReadSelector, dbreader.BusinessIssueSearch, dbreader.EventualConsistency, h.TxStarter,
			func(ctx context.Context, starter dbreader.TxStarter) ([]searchResult, error) {
				return readIssueSearchResults(ctx, starter, fuzzySearchTimeout, sqlQuery, args)
			})
		if err != nil {
			slog.Warn("typo-tolerant issue search failed", "error", err, "source", source.name, "workspace_id", uuidToString(workspaceID))
			return found, err
		}
		for _, hit := range near {
			if len(found) < limit && !slices.ContainsFunc(found, func(r searchResult) bool { return r.issue.ID == hit.issue.ID }) {
				found = append(found, hit)
			}
		}
	}
	return found, nil
}

func fuzzyScore(column string) string {
	return fmt.Sprintf("word_similarity(%s, %s)", foldParam("LOWER($1)"), foldSQL("LOWER(COALESCE("+column+", ''))"))
}

type fuzzySource struct{ name, column, commentID, from string }

// fuzzySources run in rank order, which is also cheapest first.
var fuzzySources = []fuzzySource{
	{"title", "i.title", "NULL::uuid", "issue i WHERE"},
	{"description", "i.description", "NULL::uuid", "issue i WHERE"},
	{"comment", "c.content", "c.id", "comment c JOIN issue i ON i.id = c.issue_id WHERE c.workspace_id = $2 AND"},
}

// buildFuzzySearchQuery keeps the columns and scope of buildSearchQuery.
func buildFuzzySearchQuery(source fuzzySource, query string, workspaceID pgtype.UUID, limit int, includeClosed bool, terminalStatusKeys []string, projectID pgtype.UUID, hiddenProjectIDs ...pgtype.UUID) (string, []any) {
	args := []any{query, workspaceID}
	nextArg := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	scope := "i.workspace_id = $2"
	if !includeClosed {
		scope += fmt.Sprintf(" AND NOT (i.status = ANY(%s::text[]))", nextArg(terminalStatusKeys))
	}
	if len(hiddenProjectIDs) > 0 {
		scope += " AND " + hiddenProjectPredicate("i.project_id", nextArg(hiddenProjectIDs))
	}
	if projectID.Valid {
		scope += " AND i.project_id = " + nextArg(projectID)
	}

	// The index operator prunes impossible comments at the same threshold as
	// the numeric score. Materialize to score each surviving long body once.
	best := fmt.Sprintf(`WITH best AS (
		SELECT DISTINCT ON (i.id) i.id, %[1]s AS score, %[2]s AS comment_id
		FROM %[3]s %[4]s AND %[1]s >= %[5]v ORDER BY i.id, score DESC, comment_id
	)`, fuzzyScore(source.column), source.commentID, source.from, scope, fuzzySearchThreshold)
	if source.name == "comment" {
		body := indexedFoldSQL("LOWER(c.content)")
		param := indexedFoldSQL("LOWER($1)")
		best = fmt.Sprintf(`WITH scored AS MATERIALIZED (
			SELECT i.id, word_similarity(%s, %s) AS score, c.id AS comment_id
			FROM %s %s AND %s %%> %s
		), best AS (
			SELECT DISTINCT ON (id) id, score, comment_id FROM scored
			WHERE score >= %v ORDER BY id, score DESC, comment_id
		)`, param, foldSQL("LOWER(c.content)"), source.from, scope, body, param, fuzzySearchThreshold)
	}
	return fmt.Sprintf(`%[1]s
	SELECT i.id, i.workspace_id, i.title, i.description, i.status, i.priority, i.assignee_type, i.assignee_id,
		i.creator_type, i.creator_id, i.requester_user_id, i.parent_issue_id, i.acceptance_criteria, i.context_refs,
		i.position, i.start_date, i.due_date, i.created_at, i.updated_at, i.last_activity_at, i.number,
		i.project_id, i.revision, i.duplicate_of_issue_id, '%[2]s', COALESCE(c.content, '')
	FROM best JOIN issue i ON i.id = best.id AND i.workspace_id = $2
	LEFT JOIN comment c ON c.id = best.comment_id AND c.workspace_id = $2
	ORDER BY best.score DESC, i.updated_at DESC, i.id LIMIT %[3]s`,
		best, source.name, nextArg(limit)), args
}

func buildFuzzyProjectSearchQuery(query string, workspaceID pgtype.UUID, limit int, includeClosed, includeArchived bool, hiddenProjectIDs ...pgtype.UUID) (string, []any) {
	args := []any{query, workspaceID}
	nextArg := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	scope := "p.workspace_id = $2"
	if !includeClosed {
		scope += " AND p.status NOT IN ('completed', 'cancelled')"
	}
	if !includeArchived {
		scope += " AND p.archived_at IS NULL"
	}
	if len(hiddenProjectIDs) > 0 {
		scope += fmt.Sprintf(" AND NOT (p.id = ANY(%s::uuid[]))", nextArg(hiddenProjectIDs))
	}
	title, description := fuzzyScore("p.title"), fuzzyScore("p.description")
	return fmt.Sprintf(`SELECT p.id, p.workspace_id, p.title, p.description, p.icon, p.status, p.priority,
		p.lead_type, p.lead_id, p.start_date, p.due_date, p.created_at, p.updated_at, p.visibility,
		p.creator_type, p.creator_id, p.archived_at, p.archived_by_type, p.archived_by_id,
		CASE WHEN %[1]s >= %[3]v THEN 'title' ELSE 'description' END AS match_source
	FROM project p WHERE %[4]s AND GREATEST(%[1]s, %[2]s) >= %[3]v
	ORDER BY (%[1]s >= %[3]v) DESC, GREATEST(%[1]s, %[2]s) DESC, p.updated_at DESC LIMIT %[5]s`, title, description, fuzzySearchThreshold, scope, nextArg(limit)), args
}
