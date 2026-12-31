package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

// NoticeStuckWork delivers the daily digest without enqueuing a run.
func (s *IssueWakeupService) NoticeStuckWork(ctx context.Context, plan time.Time) error {
	return s.noticeStuckWork(ctx, pgtype.UUID{}, plan)
}

func (s *IssueWakeupService) noticeStuckWork(ctx context.Context, workspaceID pgtype.UUID, plan time.Time) error {
	owners, err := listStuckWorkOwners(ctx, s.Tasks.Queries, workspaceID)
	if err != nil {
		return err
	}
	day := plan.UTC().Truncate(24 * time.Hour)
	var errs []error
	for _, owner := range owners {
		if err := s.noticeStuckWorkOwner(ctx, owner, day, plan); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *IssueWakeupService) noticeStuckWorkOwner(ctx context.Context, owner db.ListStuckWorkOwnersRow, day, plan time.Time) error {
	tx, err := s.Tasks.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	if err := q.LockProviderOutageNotice(ctx, db.LockProviderOutageNoticeParams{
		WorkspaceID: owner.WorkspaceID, Provider: "stuck-work-digest",
	}); err != nil {
		return err
	}
	previous, err := q.GetStuckWorkDigest(ctx, db.GetStuckWorkDigestParams{
		WorkspaceID: owner.WorkspaceID, RecipientID: owner.UserID,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if previous.DigestDay.Valid && !previous.DigestDay.Time.Before(day) {
		return nil
	}
	member, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
		WorkspaceID: owner.WorkspaceID, UserID: owner.UserID,
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !capability.Can(member.Role, capability.StuckWorkNotice, capability.Resource{Visible: true})) {
		return nil
	}
	if err != nil {
		return err
	}
	hidden, err := projectaccess.ForMember(ctx, q, member)
	if err != nil {
		return err
	}
	blocked, active, err := s.countStuckWork(ctx, tx, owner.WorkspaceID, hidden, plan)
	if err != nil {
		return err
	}
	total := blocked + active
	var pending inbox.Deferred
	if total > 0 {
		body := fmt.Sprintf("%d blocked and %d in progress with no effective next step.", blocked, active)
		if previous.DigestDay.Valid && previous.DigestDay.Time.Equal(day.AddDate(0, 0, -1)) {
			body += fmt.Sprintf(" Change since yesterday: %+d.", total-previous.StuckCount)
		} else {
			body += " No count is available for yesterday."
		}
		ranked, refs, err := stuckWorkBlockers(ctx, q, member, hidden)
		if err != nil {
			return err
		}
		if len(ranked) > 0 {
			body += "\n\nIssues holding up the most work:\n" + strings.Join(ranked, "\n")
		}
		if err := deliverStuckWorkNotice(ctx, q, &pending, owner, inbox.TypeStuckWorkDigest, "Daily stuck work", body, stuckWorkNoticeRefs{IssueIDs: refs}); err != nil {
			return err
		}
	}
	if err := q.SaveStuckWorkDigest(ctx, db.SaveStuckWorkDigestParams{
		WorkspaceID: owner.WorkspaceID, RecipientID: owner.UserID,
		DigestDay: pgtype.Date{Time: day, Valid: true}, StuckCount: total,
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	pending.Flush(s.Tasks.Bus)
	return nil
}

func (s *IssueWakeupService) countStuckWork(ctx context.Context, tx pgx.Tx, ws pgtype.UUID, hidden projectaccess.Hidden, plan time.Time) (blocked, active int32, err error) {
	q := db.New(tx)
	rows, err := q.ListStrandedWaitIssues(ctx, db.ListStrandedWaitIssuesParams{
		WorkspaceID: ws, HiddenProjectIds: hidden.Param(), Statuses: []string{"blocked", "in_progress"},
		IdleBefore: pgtype.Timestamptz{Time: plan.Add(-stoppedIssueQuiet), Valid: true},
	})
	if err != nil || len(rows) == 0 {
		return 0, 0, err
	}
	ids := make([]pgtype.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	waiters, err := q.ListStuckWorkWaiters(ctx, db.ListStuckWorkWaitersParams{WorkspaceID: ws, IssueIds: ids})
	if err != nil {
		return 0, 0, err
	}
	stranded, err := s.StrandedWaitReasons(ctx, tx, ws, ids, hidden)
	if err != nil {
		return 0, 0, err
	}
	for _, id := range waiters {
		delete(stranded, id)
	}
	for _, row := range rows {
		if _, ok := stranded[row.ID]; ok {
			if row.Status == "blocked" {
				blocked++
			} else {
				active++
			}
		}
	}
	return blocked, active, nil
}

func stuckWorkBlockers(ctx context.Context, q *db.Queries, owner db.Member, hidden projectaccess.Hidden) ([]string, []string, error) {
	ws := owner.WorkspaceID
	ids, err := q.ListStuckWorkDependents(ctx, db.ListStuckWorkDependentsParams{WorkspaceID: ws, Hidden: hidden.Param()})
	if err != nil || len(ids) == 0 {
		return nil, nil, err
	}
	edges, err := q.ListIssueBlockers(ctx, db.ListIssueBlockersParams{WorkspaceID: ws, IssueIds: ids})
	if err != nil {
		return nil, nil, err
	}
	type blocker struct {
		id         pgtype.UUID
		number     int32
		dependents map[pgtype.UUID]struct{}
	}
	byID := map[pgtype.UUID]*blocker{}
	for _, edge := range edges {
		if edge.Closed.Bool || !hidden.CanSeeProject(edge.ProjectID) {
			continue
		}
		if byID[edge.ID] == nil {
			byID[edge.ID] = &blocker{edge.ID, edge.Number, map[pgtype.UUID]struct{}{}}
		}
		byID[edge.ID].dependents[edge.IssueID] = struct{}{}
	}
	ranked := make([]*blocker, 0, len(byID))
	for _, b := range byID {
		ranked = append(ranked, b)
	}
	sort.Slice(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if len(a.dependents) != len(b.dependents) {
			return len(a.dependents) > len(b.dependents)
		}
		return a.number < b.number
	})
	workspace, err := q.GetWorkspace(ctx, ws)
	if err != nil {
		return nil, nil, err
	}
	var lines, refs []string
	for _, b := range ranked[:min(len(ranked), 3)] {
		issue, err := q.GetIssue(ctx, b.id)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if !hidden.CanSeeProject(issue.ProjectID) {
			continue
		}
		actor, action, err := stuckWorkNextActor(ctx, q, issue, owner.UserID)
		if err != nil {
			return nil, nil, err
		}
		refs = append(refs, util.UUIDToString(issue.ID))
		lines = append(lines, fmt.Sprintf("%s-%d (%d waiting). Next: %s. Owner action: %s.",
			workspace.IssuePrefix, b.number, len(b.dependents), actor, action))
	}
	return lines, refs, nil
}

func stuckWorkNextActor(ctx context.Context, q *db.Queries, issue db.Issue, owner pgtype.UUID) (string, string, error) {
	var name string
	var err error
	switch issue.AssigneeType.String {
	case "agent":
		agent, lookupErr := q.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: issue.AssigneeID, WorkspaceID: issue.WorkspaceID})
		name, err = agent.Name, lookupErr
	case "squad":
		squad, lookupErr := q.GetSquadInWorkspace(ctx, db.GetSquadInWorkspaceParams{ID: issue.AssigneeID, WorkspaceID: issue.WorkspaceID})
		name, err = squad.Name, lookupErr
	case string(publicapiv1.ActorMember):
		user, lookupErr := q.GetUser(ctx, issue.AssigneeID)
		name, err = user.Name, lookupErr
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", "", err
	}
	if name == "" {
		return "workspace owner", "assign someone to the blocker", nil
	}
	if issue.AssigneeType.String == string(publicapiv1.ActorMember) && issue.AssigneeID == owner {
		return name, "review the blocker and record the next step", nil
	}
	return name, "nothing", nil
}

type stuckWorkNoticeRefs struct {
	IssueIDs    []string `json:"issue_ids,omitempty"`
	AutopilotID string   `json:"autopilot_id,omitempty"`
}

func deliverStuckWorkNotice(ctx context.Context, q *db.Queries, pending *inbox.Deferred, owner db.ListStuckWorkOwnersRow, kind, title, body string, refs stuckWorkNoticeRefs) error {
	details, err := json.Marshal(refs)
	if err != nil {
		return err
	}
	_, _, err = inbox.Deliver(ctx, q, pending, inbox.Notification{Params: db.CreateInboxItemParams{
		ID: dbid.NewV7(), WorkspaceID: owner.WorkspaceID, RecipientType: string(publicapiv1.ActorMember), RecipientID: owner.UserID,
		Details: details, Type: kind, Severity: "attention", Title: title, Body: pgtype.Text{String: body, Valid: true},
		ActorType: pgtype.Text{String: "system", Valid: true},
	}})
	return err
}

func listStuckWorkOwners(ctx context.Context, q *db.Queries, ws pgtype.UUID) ([]db.ListStuckWorkOwnersRow, error) {
	return q.ListStuckWorkOwners(ctx, db.ListStuckWorkOwnersParams{
		Workspace: ws, WorkspaceGrants: capability.BuiltInGrantees(capability.StuckWorkNotice, capability.Resource{Visible: true}),
	})
}
