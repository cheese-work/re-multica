package handler

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type mainCIPending struct {
	id  pgtype.UUID
	run int64
}

func (h *Handler) mainCIActiveIssue(ctx context.Context, project db.Project, run int64) (mainCIPending, error) {
	var pending mainCIPending
	err := h.DB.QueryRow(ctx, `SELECT id, abs((metadata->>$2::text)::bigint) AS run FROM issue
		WHERE workspace_id = $1 AND
		CASE WHEN jsonb_typeof(metadata->$2::text) = 'number' THEN
		    (metadata->>$2::text)::bigint > 0 OR (metadata->>$2::text)::bigint <= -$3::bigint
		ELSE false END ORDER BY run DESC LIMIT 1`,
		project.WorkspaceID, mainCIFailureKey, run).Scan(&pending.id, &pending.run)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return pending, err
}

func (h *Handler) reportMainCIRecovery(ctx context.Context, project db.Project, green mainCIRun) error {
	if green.Number == 0 {
		return nil
	}
	rows, err := h.DB.Query(ctx, `SELECT id, (metadata->>$2::text)::bigint FROM issue
		WHERE workspace_id = $1 AND
		CASE WHEN jsonb_typeof(metadata->$2::text) = 'number' THEN (metadata->>$2::text)::bigint BETWEEN 1 AND $3 ELSE false END`,
		project.WorkspaceID, mainCIFailureKey, green.Number)
	if err != nil {
		return err
	}
	issues, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mainCIPending, error) {
		var issue mainCIPending
		err := row.Scan(&issue.id, &issue.run)
		return issue, err
	})
	if err != nil {
		return err
	}
	for _, p := range issues {
		issue, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: p.id, WorkspaceID: project.WorkspaceID})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		body := fmt.Sprintf("Main CI recovered. Both `backend` and `frontend` passed on `%s` in [run %d, attempt %d](%s).", green.Head[:9], green.ID, green.Attempt, green.url())
		if err = h.noteIssueNotice(ctx, issue, body, pgtype.UUID{}, mainCINoticeID(issue.ID, "recovered", p.run)); err != nil {
			return err
		}
		if err = h.setMainCIRun(ctx, issue, -green.Number); err != nil {
			return err
		}
	}
	return nil
}
