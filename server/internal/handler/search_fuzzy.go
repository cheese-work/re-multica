package handler

import (
	"context"
	"fmt"
	"log/slog"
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

// withTypoFallback fills an empty first page with near matches, best effort.
func (h *Handler) withTypoFallback(ctx context.Context, found []searchResult, query string, offset, limit int, workspaceID pgtype.UUID, includeClosed bool, terminalStatusKeys []string, projectID pgtype.UUID, hiddenProjectIDs ...pgtype.UUID) []searchResult {
	if !shouldRunFuzzyFallback(query, offset, len(found)) {
		return found
	}
	sqlQuery, args := buildFuzzySearchQuery(query, workspaceID, limit, includeClosed, terminalStatusKeys, projectID, hiddenProjectIDs...)
	ctx, cancel := context.WithTimeout(ctx, fuzzySearchTimeout)
	defer cancel()
	near, err := dbreader.ReadTx(ctx, h.ReadSelector, dbreader.BusinessIssueSearch, dbreader.EventualConsistency, h.TxStarter,
		func(ctx context.Context, starter dbreader.TxStarter) ([]searchResult, error) {
			return readIssueSearchResults(ctx, starter, sqlQuery, args)
		})
	if err != nil {
		slog.Warn("typo-tolerant issue search failed", "error", err, "workspace_id", uuidToString(workspaceID))
		return found
	}
	return near
}

func fuzzyScore(column string) string {
	return fmt.Sprintf("word_similarity(%s, %s)", foldParam("LOWER($1)"), foldSQL("LOWER(COALESCE("+column+", ''))"))
}

// buildFuzzySearchQuery keeps the columns and scope of buildSearchQuery.
func buildFuzzySearchQuery(query string, workspaceID pgtype.UUID, limit int, includeClosed bool, terminalStatusKeys []string, projectID pgtype.UUID, hiddenProjectIDs ...pgtype.UUID) (string, []any) {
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

	return fmt.Sprintf(`WITH hits AS (
		SELECT i.id, 0 AS class, 'title' AS source, %[1]s AS score, NULL::uuid AS comment_id
		FROM issue i WHERE %[4]s
		UNION ALL
		SELECT i.id, 1, 'description', %[2]s, NULL::uuid
		FROM issue i WHERE %[4]s
		UNION ALL
		SELECT i.id, 1, 'comment', %[3]s, c.id
		FROM comment c JOIN issue i ON i.id = c.issue_id
		WHERE c.workspace_id = $2 AND %[4]s
	),
	best AS (
		SELECT DISTINCT ON (id) id, class, source, score, comment_id
		FROM hits WHERE score >= %[5]v
		ORDER BY id, class, score DESC, source DESC, comment_id
	)
	SELECT i.id, i.workspace_id, i.title, i.description, i.status, i.priority,
		i.assignee_type, i.assignee_id, i.creator_type, i.creator_id, i.requester_user_id,
		i.parent_issue_id, i.acceptance_criteria, i.context_refs, i.position,
		i.start_date, i.due_date, i.created_at, i.updated_at, i.last_activity_at, i.number, i.project_id,
		i.revision, i.duplicate_of_issue_id,
		best.source AS match_source,
		COALESCE(c.content, '') AS matched_comment_content
	FROM best
	JOIN issue i ON i.id = best.id AND i.workspace_id = $2
	LEFT JOIN comment c ON c.id = best.comment_id AND c.workspace_id = $2
	ORDER BY best.class, best.score DESC, i.updated_at DESC, i.id
	LIMIT %[6]s`,
		fuzzyScore("i.title"), fuzzyScore("i.description"), fuzzyScore("c.content"),
		scope, fuzzySearchThreshold, nextArg(limit)), args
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

	return fmt.Sprintf(`SELECT p.id, p.workspace_id, p.title, p.description, p.icon,
		p.status, p.priority, p.lead_type, p.lead_id,
		p.start_date, p.due_date,
		p.created_at, p.updated_at, p.visibility, p.creator_type, p.creator_id,
		p.archived_at, p.archived_by_type, p.archived_by_id,
		CASE WHEN %[1]s >= %[3]v THEN 'title' ELSE 'description' END AS match_source
	FROM project p
	WHERE %[4]s AND GREATEST(%[1]s, %[2]s) >= %[3]v
	ORDER BY (%[1]s >= %[3]v) DESC, GREATEST(%[1]s, %[2]s) DESC, p.updated_at DESC
	LIMIT %[5]s`, title, description, fuzzySearchThreshold, scope, nextArg(limit)), args
}
