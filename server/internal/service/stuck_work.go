package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	var lastWorkspace pgtype.UUID
	for _, owner := range owners {
		// Owners are ordered by workspace. Preview each issue once per sweep.
		if owner.WorkspaceID != lastWorkspace {
			lastWorkspace = owner.WorkspaceID
			s.logOverdueIssueWaitCandidates(ctx, lastWorkspace, day, plan)
			s.logMergedIssueWaitCandidates(ctx, lastWorkspace, plan)
			s.logWaitingBoardCandidates(ctx, lastWorkspace, plan)
			s.logAgentIdleIntakeCandidates(ctx, lastWorkspace, plan)
		}
		if err := s.noticeStuckWorkOwner(ctx, owner, day, plan); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

const overdueReviewInterval = 24 * time.Hour

// logOverdueIssueWaitCandidates previews due-date follow-ups and escalations.
func (s *IssueWakeupService) logOverdueIssueWaitCandidates(ctx context.Context, workspaceID pgtype.UUID, day, plan time.Time) {
	rows, err := s.Tasks.Queries.ListOverdueIssueWaitCandidates(ctx, db.ListOverdueIssueWaitCandidatesParams{
		WorkspaceID:    workspaceID,
		Today:          pgtype.Date{Time: day, Valid: true},
		FollowupBefore: pgtype.Timestamptz{Time: plan.Add(-overdueReviewInterval), Valid: true},
	})
	if err != nil {
		slog.WarnContext(ctx, "overdue issue wait audit failed", "workspace_id", workspaceID, "error", err)
		return
	}
	for _, row := range rows {
		dueDate := row.DueDate.Time.Format(time.DateOnly)
		if row.SecondMiss {
			if s.claimIssueWaitPreview(ctx, workspaceID, row.ID, "overdue_escalation", dueDate) {
				slog.InfoContext(ctx, "overdue issue wait would notify Inbox",
					"workspace_id", workspaceID, "issue_id", row.ID, "agent_id", row.AssigneeID, "due_date", dueDate,
					"cause", "deadline_still_overdue_after_followup", "next_review_at", plan.Add(overdueReviewInterval))
			}
			continue
		}
		if s.claimIssueWaitPreview(ctx, workspaceID, row.ID, "overdue", dueDate) {
			slog.InfoContext(ctx, "overdue issue wait would wake assignee",
				"workspace_id", workspaceID, "issue_id", row.ID, "agent_id", row.AssigneeID, "due_date", dueDate)
		}
	}
}

func (s *IssueWakeupService) logMergedIssueWaitCandidates(ctx context.Context, workspaceID pgtype.UUID, plan time.Time) {
	rows, err := s.Tasks.Queries.ListMergedIssueWaitCandidates(ctx, db.ListMergedIssueWaitCandidatesParams{
		WorkspaceID: workspaceID, AsOf: pgtype.Timestamptz{Time: plan, Valid: true},
	})
	if err != nil {
		slog.WarnContext(ctx, "merged issue wait audit failed", "workspace_id", workspaceID, "error", err)
		return
	}
	for _, row := range rows {
		if s.claimIssueWaitPreview(ctx, workspaceID, row.ID, "merged", row.Episode) {
			slog.InfoContext(ctx, "merged issue is still awaited for done",
				"workspace_id", workspaceID, "issue_id", row.ID, "recipient", "unresolved")
		}
	}
}

func (s *IssueWakeupService) claimIssueWaitPreview(ctx context.Context, workspaceID, issueID pgtype.UUID, reason, episode string) bool {
	_, err := s.Tasks.Queries.ClaimIssueWaitPreview(ctx, db.ClaimIssueWaitPreviewParams{
		WorkspaceID: workspaceID, IssueID: issueID, Reason: reason, Episode: episode,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		slog.WarnContext(ctx, "issue wait preview claim failed",
			"workspace_id", workspaceID, "issue_id", issueID, "reason", reason, "error", err)
	}
	return err == nil
}

func (s *IssueWakeupService) logWaitingBoardCandidates(ctx context.Context, workspaceID pgtype.UUID, plan time.Time) {
	rows, err := s.Tasks.Queries.ListWaitingBoardCandidates(ctx, db.ListWaitingBoardCandidatesParams{
		WorkspaceID: workspaceID, AsOf: pgtype.Timestamptz{Time: plan, Valid: true},
	})
	if err != nil {
		slog.WarnContext(ctx, "Waiting board audit failed", "workspace_id", workspaceID, "error", err)
		return
	}
	for _, row := range rows {
		if s.claimIssueWaitPreview(ctx, workspaceID, row.ID, "board_waiting", row.Episode) {
			slog.InfoContext(ctx, "issue would appear in Waiting",
				"workspace_id", workspaceID, "issue_id", row.ID, "reason", row.Reason)
		}
	}
}

func (s *IssueWakeupService) logAgentIdleIntakeCandidates(ctx context.Context, workspaceID pgtype.UUID, plan time.Time) {
	const observedIdleThreshold = 20
	rows, err := s.Tasks.Queries.ListAgentIdleIntakeCandidates(ctx, db.ListAgentIdleIntakeCandidatesParams{
		WorkspaceID: workspaceID, IdleThreshold: observedIdleThreshold,
		IdleBefore: pgtype.Timestamptz{Time: plan.Add(-stoppedIssueQuiet), Valid: true},
	})
	if err != nil {
		slog.WarnContext(ctx, "idle issue intake audit failed", "workspace_id", workspaceID, "error", err)
		return
	}
	for _, row := range rows {
		slog.InfoContext(ctx, "agent idle issue count above intake threshold",
			"workspace_id", workspaceID, "agent_id", row.AgentID, "idle_count", row.IdleCount,
			"observed_threshold", observedIdleThreshold)
	}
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
	edges, err := stuckWorkEdges(ctx, q, owner.WorkspaceID, hidden)
	if err != nil {
		return err
	}
	blocked, active, stranded, err := s.countStuckWork(ctx, tx, owner.WorkspaceID, hidden, plan, edges)
	if err != nil {
		return err
	}
	incomplete, err := q.ListIncompleteIssueWaits(ctx, db.ListIncompleteIssueWaitsParams{
		WorkspaceID: owner.WorkspaceID, Hidden: hidden.Param(),
		IdleBefore: pgtype.Timestamptz{Time: plan.Add(-stoppedIssueQuiet), Valid: true},
	})
	if err != nil {
		return err
	}
	total := blocked + active
	var pending inbox.Deferred
	if total > 0 || len(incomplete) > 0 {
		body := fmt.Sprintf("%d blocked and %d in progress with no effective next step.", blocked, active)
		if previous.DigestDay.Valid && previous.DigestDay.Time.Equal(day.AddDate(0, 0, -1)) {
			body += fmt.Sprintf(" Change since yesterday: %+d.", total-previous.StuckCount)
		} else {
			body += " No count is available for yesterday."
		}
		body += fmt.Sprintf(" %d idle issues without an end event, owner, or deadline.", len(incomplete))
		ranked, refs, err := stuckWorkBlockers(ctx, q, member, hidden, edges, stranded)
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

func (s *IssueWakeupService) countStuckWork(ctx context.Context, tx pgx.Tx, ws pgtype.UUID, hidden projectaccess.Hidden, plan time.Time, edges []db.ListIssueBlockersRow) (blocked, active int32, stranded map[pgtype.UUID][]string, err error) {
	dependencies := map[pgtype.UUID][]pgtype.UUID{}
	var blockers []pgtype.UUID
	for _, edge := range edges {
		if !edge.Closed.Bool {
			dependencies[edge.IssueID] = append(dependencies[edge.IssueID], edge.ID)
			blockers = append(blockers, edge.ID)
		}
	}
	rows, err := db.New(tx).ListStuckWorkCandidates(ctx, db.ListStuckWorkCandidatesParams{
		WorkspaceID: ws, Hidden: hidden.Param(), BlockerIds: blockers,
		IdleBefore: pgtype.Timestamptz{Time: plan.Add(-stoppedIssueQuiet), Valid: true},
	})
	if err != nil {
		return 0, 0, nil, err
	}
	ids := make([]pgtype.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	stranded, err = s.strandedWaitReasons(ctx, tx, ws, ids, hidden, dependencies)
	if err != nil {
		return 0, 0, nil, err
	}
	// Start with idle leaves. Propagate only through idle issues without
	// their own active run or effective wakeup. Cycles cannot seed a stall.
	stalled := map[pgtype.UUID]bool{}
	for changed := true; changed; {
		changed = false
		for _, row := range rows {
			_, noPath := stranded[row.ID]
			deps := dependencies[row.ID]
			if row.Idle && noPath && !stalled[row.ID] &&
				(len(deps) == 0 || slices.ContainsFunc(deps, func(id pgtype.UUID) bool { return stalled[id] })) {
				stalled[row.ID], changed = true, true
			}
		}
	}
	for _, row := range rows {
		if stalled[row.ID] {
			switch row.Status {
			case "blocked":
				blocked++
			case "in_progress":
				active++
			}
		}
	}
	return blocked, active, stranded, nil
}

func stuckWorkEdges(ctx context.Context, q *db.Queries, ws pgtype.UUID, hidden projectaccess.Hidden) ([]db.ListIssueBlockersRow, error) {
	ids, err := q.ListStuckWorkDependents(ctx, db.ListStuckWorkDependentsParams{WorkspaceID: ws, Hidden: hidden.Param()})
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	return q.ListIssueBlockers(ctx, db.ListIssueBlockersParams{WorkspaceID: ws, IssueIds: ids})
}

func stuckWorkBlockers(ctx context.Context, q *db.Queries, owner db.Member, hidden projectaccess.Hidden, edges []db.ListIssueBlockersRow, stranded map[pgtype.UUID][]string) ([]string, []string, error) {
	ws := owner.WorkspaceID
	type blocker struct {
		issue      db.ListIssueBlockersRow
		dependents map[pgtype.UUID]struct{}
	}
	byID := map[pgtype.UUID]*blocker{}
	for _, edge := range edges {
		if edge.Closed.Bool || !hidden.CanSeeProject(edge.ProjectID) {
			continue
		}
		if byID[edge.ID] == nil {
			byID[edge.ID] = &blocker{edge, map[pgtype.UUID]struct{}{}}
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
		return a.issue.Number < b.issue.Number
	})
	workspace, err := q.GetWorkspace(ctx, ws)
	if err != nil {
		return nil, nil, err
	}
	var lines, refs []string
	for _, b := range ranked[:min(len(ranked), 3)] {
		_, noPath := stranded[b.issue.ID]
		actor, action, err := stuckWorkNextActor(ctx, q, b.issue, ws, owner.UserID, noPath)
		if err != nil {
			return nil, nil, err
		}
		refs = append(refs, util.UUIDToString(b.issue.ID))
		lines = append(lines, fmt.Sprintf("%s-%d (%d waiting). Next: %s. Owner action: %s.",
			workspace.IssuePrefix, b.issue.Number, len(b.dependents), actor, action))
	}
	return lines, refs, nil
}

func stuckWorkNextActor(ctx context.Context, q *db.Queries, issue db.ListIssueBlockersRow, ws, owner pgtype.UUID, noPath bool) (string, string, error) {
	var name string
	var err error
	switch issue.AssigneeType.String {
	case "agent":
		agent, lookupErr := q.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: issue.AssigneeID, WorkspaceID: ws})
		name, err = agent.Name, lookupErr
	case "squad":
		squad, lookupErr := q.GetSquadInWorkspace(ctx, db.GetSquadInWorkspaceParams{ID: issue.AssigneeID, WorkspaceID: ws})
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
	if noPath {
		return name, "follow up with the assignee", nil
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
