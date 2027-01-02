package scheduler

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/doclint"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

const docsLintJob = "workspace_docs_lint"

func DocsLintJob(pool *pgxpool.Pool, workspace, issue, seed, exemptRootsJSON string) (*JobSpec, error) {
	if workspace == "" && issue == "" {
		return nil, nil
	}
	wsID, wsErr := uuid.Parse(workspace)
	issueID, issueErr := uuid.Parse(issue)
	digest, seedErr := hex.DecodeString(seed)
	if wsErr != nil || issueErr != nil || wsID == uuid.Nil || issueID == uuid.Nil || seedErr != nil || len(digest) != 32 {
		return nil, fmt.Errorf("docs lint requires a workspace UUID, issue UUID and seed SHA-256")
	}
	var exemptRoots []string
	if exemptRootsJSON != "" {
		if err := json.Unmarshal([]byte(exemptRootsJSON), &exemptRoots); err != nil {
			return nil, fmt.Errorf("docs lint exempt roots must be a JSON array of folder titles")
		}
	}
	return &JobSpec{
		Name:              docsLintJob,
		Scopes:            StaticScopes(Scope{Kind: "issue", ID: issueID.String()}),
		PlansForScope:     docsLintPlans,
		RunTimeout:        time.Minute,
		StaleTimeout:      2 * time.Minute,
		HeartbeatInterval: 30 * time.Second,
		MaxAttempts:       1,
		MaxPlansPerTick:   1,
		Handler: func(ctx context.Context, in HandlerInput) (HandlerResult, error) {
			return runDocsLint(ctx, pool, wsID, issueID, strings.ToLower(seed), exemptRoots, in)
		},
	}, nil
}

func docsLintPlans(_ context.Context, _ Scope, now time.Time, latest LatestPlanInfo) ([]time.Time, error) {
	// 08:00 ICT is 01:00 UTC. Resume later the same ICT day after downtime.
	ict := time.FixedZone("ICT", 7*60*60)
	day := now.In(ict)
	due := time.Date(day.Year(), day.Month(), day.Day(), 8, 0, 0, 0, ict).UTC()
	if now.Before(due) || !latest.PlanTime.Before(due) {
		return nil, nil
	}
	return []time.Time{due}, nil
}

func readDocsLint(ctx context.Context, pool *pgxpool.Pool, workspace uuid.UUID, exemptRoots []string) (doclint.Result, error) {
	// One SQL snapshot, with scope applied before reading either titles or bodies.
	rows, err := pool.Query(ctx, `
		SELECT false AS folder, id::text, title, COALESCE(folder_id::text, ''), content
		FROM doc WHERE workspace_id = $1 AND visibility = 'workspace' AND project_id IS NULL
		UNION ALL
		SELECT true, id::text, title, COALESCE(parent_id::text, ''), ''
		FROM doc_folder WHERE workspace_id = $1 AND visibility = 'workspace' AND project_id IS NULL
	`, workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var docs []doclint.Document
	folders := make(map[string]doclint.Folder)
	for rows.Next() {
		var folder bool
		var doc doclint.Document
		if err := rows.Scan(&folder, &doc.ID, &doc.Title, &doc.FolderID, &doc.Content); err != nil {
			return nil, err
		}
		if folder {
			folders[doc.ID] = doclint.Folder{Title: doc.Title, ParentID: doc.FolderID}
		} else {
			docs = append(docs, doc)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return doclint.Scan(docs, folders, exemptRoots)
}

func runDocsLint(ctx context.Context, pool *pgxpool.Pool, workspace, issue uuid.UUID, seed string, exemptRoots []string, in HandlerInput) (HandlerResult, error) {
	result, readErr := readDocsLint(ctx, pool, workspace, exemptRoots)
	if readErr != nil {
		result = nil
	}
	digest := result.Digest()
	audit := HandlerResult{Result: map[string]any{
		"digest": digest, "available": readErr == nil, "counts": result.Counts(),
	}}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var target uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM issue WHERE id = $1 AND workspace_id = $2 FOR UPDATE`, issue, workspace).Scan(&target)
		if err != nil {
			return fmt.Errorf("locate docs lint target in configured workspace: %w", err)
		}
		prior := seed
		err = tx.QueryRow(ctx, `
			SELECT result->>'digest' FROM sys_cron_executions
			WHERE job_name = $1 AND scope_kind = $2 AND scope_id = $3
				AND plan_time < $4 AND result ? 'digest'
			ORDER BY plan_time DESC LIMIT 1
		`, docsLintJob, in.Scope.Kind, in.Scope.ID, in.PlanTime).Scan(&prior)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read last docs lint result: %w", err)
		}
		if prior != digest {
			// Persist without publishing a dispatch event. The database also
			// excludes this system source from comment-created wakeups.
			_, err := db.New(tx).CreateComment(ctx, db.CreateCommentParams{
				ID: dbid.NewV7(), IssueID: pgtype.UUID{Bytes: issue, Valid: true},
				WorkspaceID: pgtype.UUID{Bytes: workspace, Valid: true},
				AuthorType:  "system", AuthorID: pgtype.UUID{Valid: true},
				Content: result.Report(), Type: "system",
				ActorSource: pgtype.Text{String: docsLintJob, Valid: true},
			})
			if err != nil {
				return fmt.Errorf("post docs lint result: %w", err)
			}
			audit.RowsAffected = 1
		}

		// Store the digest in the execution row transactionally with the comment.
		// A server exit before finishSuccess cannot cause the next day to repost.
		encoded, err := encodeResult(audit.Result)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE sys_cron_executions SET result = $7::jsonb, rows_affected = $8
			WHERE job_name = $1 AND scope_kind = $2 AND scope_id = $3 AND plan_time = $4
				AND runner_id = $5 AND attempt = $6 AND status = 'RUNNING'
		`, docsLintJob, in.Scope.Kind, in.Scope.ID, in.PlanTime, in.RunnerID, in.Attempt, encoded, audit.RowsAffected)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		return err
	})
	return audit, err
}
