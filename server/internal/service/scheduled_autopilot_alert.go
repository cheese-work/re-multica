package service

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (s *TaskService) NoticeScheduledAutopilotFailures(ctx context.Context) error {
	return s.noticeScheduledAutopilotFailures(ctx, pgtype.UUID{}, pgtype.UUID{})
}

func (s *TaskService) noticeScheduledAutopilotFailures(ctx context.Context, ws, autopilot pgtype.UUID) error {
	since := pgtype.Timestamptz{Time: s.now().Add(-24 * time.Hour), Valid: true}
	rows, err := s.Queries.ListScheduledAutopilotFailures(ctx, db.ListScheduledAutopilotFailuresParams{Workspace: ws, Autopilot: autopilot, RecentSince: since})
	if err != nil {
		return err
	}
	var errs []error
	for _, row := range rows {
		if err := s.noticeScheduledAutopilotFailure(ctx, row, since); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *TaskService) noticeScheduledAutopilotFailure(ctx context.Context, row db.ListScheduledAutopilotFailuresRow, since pgtype.Timestamptz) error {
	var pending inbox.Deferred
	err := s.runInTx(ctx, func(q *db.Queries) error {
		if err := q.LockProviderOutageNotice(ctx, db.LockProviderOutageNoticeParams{
			WorkspaceID: row.WorkspaceID, Provider: "scheduled-autopilot/" + util.UUIDToString(row.ID),
		}); err != nil {
			return err
		}
		current, err := q.ListScheduledAutopilotFailures(ctx, db.ListScheduledAutopilotFailuresParams{Workspace: row.WorkspaceID, Autopilot: row.ID, RecentSince: since})
		if err != nil || len(current) == 0 {
			return err
		}
		row = current[0]
		_, err = q.ClaimScheduledAutopilotAlert(ctx, db.ClaimScheduledAutopilotAlertParams{AutopilotID: row.ID, Incident: row.Incident})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		owners, err := listStuckWorkOwners(ctx, q, row.WorkspaceID)
		if err != nil {
			return err
		}
		for _, owner := range owners {
			member, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
				WorkspaceID: owner.WorkspaceID, UserID: owner.UserID,
			})
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && !capability.Can(member.Role, capability.StuckWorkNotice, capability.Resource{Visible: true})) {
				continue
			}
			if err != nil {
				return err
			}
			hidden, err := projectaccess.ForMember(ctx, q, member)
			if err != nil {
				return err
			}
			if !hidden.CanSeeProject(row.ProjectID) {
				continue
			}
			body := row.Title + " failed or was cancelled on at least two scheduled runs since its last success. Open the autopilot run history and check the failures."
			if err := deliverStuckWorkNotice(ctx, q, &pending, owner, inbox.TypeScheduledAutopilotFailed, "Scheduled autopilot failed twice", body, stuckWorkNoticeRefs{AutopilotID: util.UUIDToString(row.ID)}); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		pending.Flush(s.Bus)
	}
	return err
}

func (s *TaskService) NoticeScheduledAutopilotFailure(ctx context.Context, ws, autopilot pgtype.UUID) error {
	return s.noticeScheduledAutopilotFailures(ctx, ws, autopilot)
}
