package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

func backfillCommentSearchBody(ctx context.Context, pool *pgxpool.Pool) error {
	started := time.Now()
	var cursor pgtype.UUID
	total := 0
	for {
		next, inserted, err := backfillCommentSearchBodyBatch(ctx, pool, cursor)
		if errors.Is(err, pgx.ErrNoRows) {
			slog.Info("backfilled folded comment search bodies", "rows", total, "elapsed", time.Since(started))
			return nil
		}
		if err != nil {
			return fmt.Errorf("backfill folded comment search bodies: %w", err)
		}
		cursor = next
		total += inserted
	}
}

func backfillCommentSearchBodyBatch(ctx context.Context, pool *pgxpool.Pool, cursor pgtype.UUID) (pgtype.UUID, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	// The row locks serialize the batch with edits and deletes. The trigger
	// handles new rows and concurrent changes. A retry skips committed rows.
	const batchSQL = `WITH batch AS MATERIALIZED (
        SELECT c.id, c.issue_id, c.workspace_id, c.content
        FROM comment c
        WHERE c.id >= COALESCE($1::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
          AND NOT EXISTS (SELECT 1 FROM comment_search_body f WHERE f.comment_id = c.id)
        ORDER BY c.id LIMIT 500 FOR SHARE OF c
    ), inserted AS (
        INSERT INTO comment_search_body (comment_id, issue_id, workspace_id, folded_content)
        SELECT id, issue_id, workspace_id, public.search_fold(lower(content)) FROM batch
        ON CONFLICT (comment_id) DO NOTHING RETURNING 1
    )
    SELECT id, (SELECT count(*) FROM inserted) FROM batch ORDER BY id DESC LIMIT 1`
	var next pgtype.UUID
	var inserted int
	err := pool.QueryRow(ctx, batchSQL, cursor).Scan(&next, &inserted)
	return next, inserted, err
}
