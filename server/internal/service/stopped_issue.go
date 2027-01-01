package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// The stopped-issue check (RC-494) finds issues in progress or Cheese Decision
// with no unfinished run, no effective wakeup and no open question card. It wakes
// the responsible agent once; an issue still stopped after that, or with no
// agent to wake, carries StoppedIssueLabel until it moves again. No model call
// and no inbox notice.
const (
	// WorkspaceSettingStoppedIssueCheck turns the check on. Only true does.
	WorkspaceSettingStoppedIssueCheck = "stopped_issue_check"
	// StoppedIssueLabel is the board mark. The check owns it and removes it
	// from issues that are not stopped. Keep in step with
	// packages/views/issues/components/issue-stopped-marker.tsx.
	StoppedIssueLabel = "Stopped (auto)"

	stoppedIssueLabelColor = "#dc2626"
	// stoppedIssueNotePrefix identifies the check's own runs.
	stoppedIssueNotePrefix = "Stopped-issue check:"
	stoppedIssueNote       = stoppedIssueNotePrefix + " this issue is in progress with no run, no effective wakeup and no open question. " +
		"Continue the work, arm a wakeup for what you are waiting on, ask a person with a question card, or move the status. " +
		"A comment that only says you are waiting does not count."
	stoppedDecisionNote = stoppedIssueNotePrefix + " this issue is in Cheese Decision with no run, no effective wakeup and no open question. " +
		"Ask with a question card if a decision is still needed, or move the issue to its next workflow status."
	// stoppedIssueQuiet is how long nothing may happen before an issue counts:
	// the stranded-wait idle window. Work done outside the server only shows as
	// an occasional comment, so a shorter window reports it as stopped.
	stoppedIssueQuiet = 6 * time.Hour
)

// CheckStoppedIssues runs one pass over every workspace that has the check on
// or still holds its mark, and returns how many agents it woke.
func (s *IssueWakeupService) CheckStoppedIssues(ctx context.Context) (int, error) {
	workspaces, err := s.Tasks.Queries.ListStoppedIssueCheckWorkspaces(ctx, StoppedIssueLabel)
	if err != nil {
		return 0, err
	}
	woken := 0
	var errs []error
	for _, ws := range workspaces {
		var settings map[string]json.RawMessage
		_ = json.Unmarshal(ws.Settings, &settings)
		n, err := s.checkStoppedIssues(ctx, ws.ID, string(settings[WorkspaceSettingStoppedIssueCheck]) == "true", time.Now().Add(-stoppedIssueQuiet))
		woken += n
		if err != nil {
			errs = append(errs, fmt.Errorf("workspace %s: %w", util.UUIDToString(ws.ID), err))
		}
	}
	return woken, errors.Join(errs...)
}

// checkStoppedIssues wakes or marks the workspace's stopped issues and unmarks
// the rest. With the check off nothing is stopped, so every mark goes.
func (s *IssueWakeupService) checkStoppedIssues(ctx context.Context, workspaceID pgtype.UUID, enabled bool, quietSince time.Time) (int, error) {
	var stopped []db.ListStoppedIssuesRow
	var stranded map[pgtype.UUID][]string
	if enabled {
		var err error
		stopped, stranded, err = s.listStoppedIssues(ctx, workspaceID, quietSince)
		if err != nil {
			return 0, err
		}
	}

	woken := 0
	var errs []error
	mark := map[pgtype.UUID]bool{}
	for _, row := range stopped {
		reasons, isStranded := stranded[row.ID]
		if !isStranded {
			continue
		}
		if row.CancelledRun || row.Signalled {
			mark[row.ID] = true
			continue
		}
		outcome, err := s.wakeStoppedIssue(ctx, row, reasons)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("issue %s: %w", util.UUIDToString(row.ID), err))
		case outcome == stoppedWoken:
			woken++
		case outcome == stoppedUnreachable:
			mark[row.ID] = true
		}
	}
	if err := s.syncStoppedMarks(ctx, workspaceID, mark); err != nil {
		errs = append(errs, err)
	}
	return woken, errors.Join(errs...)
}

func (s *IssueWakeupService) listStoppedIssues(ctx context.Context, workspaceID pgtype.UUID, quietSince time.Time) ([]db.ListStoppedIssuesRow, map[pgtype.UUID][]string, error) {
	tx, err := s.Tasks.TxStarter.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY"); err != nil {
		return nil, nil, err
	}
	q := db.New(tx)
	rows, err := q.ListStoppedIssues(ctx, db.ListStoppedIssuesParams{
		WorkspaceID: workspaceID, NotePrefix: stoppedIssueNotePrefix,
		QuietSince: pgtype.Timestamptz{Time: quietSince, Valid: true},
	})
	if err != nil {
		return nil, nil, err
	}
	ids := make([]pgtype.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	stranded, err := s.withoutEffectiveWait(ctx, tx, workspaceID, ids)
	return rows, stranded, err
}

func (s *IssueWakeupService) withoutEffectiveWait(ctx context.Context, tx pgx.Tx, workspaceID pgtype.UUID, ids []pgtype.UUID) (map[pgtype.UUID][]string, error) {
	q := db.New(tx)
	stranded, err := s.StrandedWaitReasons(ctx, tx, workspaceID, ids, projectaccess.Hidden{})
	if err != nil {
		return nil, err
	}
	// A parent or a blocked issue also waits when its sub-issue or blocker
	// has active work, as the board already shows.
	rules, err := listWaitingSystemRules(ctx, q, workspaceID, nil)
	if err != nil {
		return nil, err
	}
	for _, rule := range rules {
		delete(stranded, rule.IssueID)
	}
	return stranded, nil
}

type stoppedOutcome int

const (
	stoppedWoken       stoppedOutcome = iota
	stoppedUnreachable                // nobody to wake: mark it now
	stoppedHeld                       // the server declined the run for now
)

// wakeStoppedIssue queues one run of the responsible agent through the ordinary
// assignment path, so run admission, project access and Triage still apply.
func (s *IssueWakeupService) wakeStoppedIssue(ctx context.Context, listed db.ListStoppedIssuesRow, reasons []string) (stoppedOutcome, error) {
	q := s.Tasks.Queries
	issue, err := q.GetIssue(ctx, listed.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return stoppedHeld, nil
	}
	if err != nil {
		return stoppedHeld, err
	}
	// The pass takes time: someone may have moved or handed over the issue.
	if issue.Status != listed.Status || issue.AssigneeType != listed.AssigneeType || issue.AssigneeID != listed.AssigneeID || issue.TriageState.Valid {
		return stoppedHeld, nil
	}
	note := stoppedIssueNote
	if issue.Status == "cheese_decision" {
		pending, err := q.HasPendingResumeForIssue(ctx, db.HasPendingResumeForIssueParams{IssueID: issue.ID, WorkspaceID: issue.WorkspaceID})
		if err != nil || pending {
			return stoppedHeld, err
		}
		note = stoppedDecisionNote
	}
	if len(reasons) > 0 {
		note += " Wait details: " + strings.Join(reasons, ". ") + "."
	}
	target, err := resolveWakeTarget(ctx, q, issue)
	if err != nil {
		return stoppedHeld, err
	}
	if !target.Agent.ID.Valid {
		return stoppedUnreachable, nil
	}
	if target.Type == "squad" {
		_, err = s.Tasks.EnqueueTaskForSquadLeaderWithHandoff(ctx, issue, target.Agent.ID, target.SquadID, note, pgtype.UUID{})
	} else {
		_, err = s.Tasks.EnqueueTaskForIssueWithHandoff(ctx, issue, note, pgtype.UUID{})
	}
	if _, declined := AdmissionReason(err); declined {
		return stoppedHeld, nil
	}
	switch {
	case errors.Is(err, ErrProjectAccessDenied):
		return stoppedUnreachable, nil
	case errors.Is(err, ErrDuplicatePendingTask):
		return stoppedHeld, nil
	case err != nil:
		return stoppedHeld, err
	}
	slog.Info("stopped-issue check: woke the responsible agent", "issue_id", util.UUIDToString(issue.ID), "agent_id", util.UUIDToString(target.Agent.ID))
	return stoppedWoken, nil
}

// syncStoppedMarks makes the issues carrying StoppedIssueLabel equal to want.
func (s *IssueWakeupService) syncStoppedMarks(ctx context.Context, workspaceID pgtype.UUID, want map[pgtype.UUID]bool) error {
	q := s.Tasks.Queries
	label, err := stoppedLabel(ctx, q, workspaceID, len(want) > 0)
	if err != nil || !label.ID.Valid {
		return err
	}
	marked, err := q.ListIssueIDsByLabel(ctx, db.ListIssueIDsByLabelParams{LabelID: label.ID, WorkspaceID: workspaceID})
	if err != nil {
		return err
	}
	var errs []error
	has := map[pgtype.UUID]bool{}
	for _, id := range marked {
		has[id] = true
		if want[id] {
			continue
		}
		row, err := q.DetachLabelFromIssue(ctx, db.DetachLabelFromIssueParams{IssueID: id, LabelID: label.ID, WorkspaceID: workspaceID})
		if err != nil {
			errs = append(errs, err)
		} else if row.Changed {
			s.publishStoppedMark(ctx, workspaceID, id, row.IssueRevision)
		}
	}
	for id := range want {
		if has[id] {
			continue
		}
		row, err := q.AttachLabelToIssue(ctx, db.AttachLabelToIssueParams{IssueID: id, LabelID: label.ID, WorkspaceID: workspaceID})
		if err != nil {
			errs = append(errs, err)
		} else if row.Changed {
			s.publishStoppedMark(ctx, workspaceID, id, row.IssueRevision)
		}
	}
	return errors.Join(errs...)
}

// stoppedLabel finds the workspace's mark label, creating it when asked to.
func stoppedLabel(ctx context.Context, q *db.Queries, workspaceID pgtype.UUID, create bool) (db.IssueLabel, error) {
	labels, err := q.ListLabels(ctx, db.ListLabelsParams{WorkspaceID: workspaceID, ResourceType: "issue"})
	if err != nil {
		return db.IssueLabel{}, err
	}
	for _, l := range labels {
		if l.Name == StoppedIssueLabel {
			return db.IssueLabel{ID: l.ID}, nil
		}
	}
	if !create {
		return db.IssueLabel{}, nil
	}
	return q.CreateLabel(ctx, db.CreateLabelParams{
		WorkspaceID: workspaceID, ResourceType: "issue", Name: StoppedIssueLabel, Color: stoppedIssueLabelColor,
		Description: "In progress or Cheese Decision with no run, wakeup or open question. Set and removed by the server.",
	})
}

// publishStoppedMark tells open boards the issue's labels changed.
func (s *IssueWakeupService) publishStoppedMark(ctx context.Context, workspaceID, issueID pgtype.UUID, revision int64) {
	if s.Tasks.Bus == nil {
		return
	}
	labels, err := s.Tasks.Queries.ListLabelsByIssue(ctx, db.ListLabelsByIssueParams{IssueID: issueID, WorkspaceID: workspaceID})
	if err != nil {
		slog.Warn("stopped-issue check: list labels for broadcast", "issue_id", util.UUIDToString(issueID), "error", err)
		return
	}
	s.Tasks.Bus.Publish(events.Event{
		Type: protocol.EventIssueLabelsChanged, WorkspaceID: util.UUIDToString(workspaceID), ActorType: "system",
		Payload: map[string]any{"issue_id": util.UUIDToString(issueID), "labels": labelsForWire(labels), "issue_revision": revision},
	})
}

// labelsForWire is the label shape of issue_labels:changed, as handler.LabelResponse.
func labelsForWire(labels []db.IssueLabel) []map[string]any {
	out := make([]map[string]any, len(labels))
	for i, l := range labels {
		out[i] = map[string]any{
			"id": util.UUIDToString(l.ID), "workspace_id": util.UUIDToString(l.WorkspaceID), "resource_type": l.ResourceType,
			"name": l.Name, "description": l.Description, "color": l.Color, "usage_count": 0,
			"created_at": util.TimestampToString(l.CreatedAt), "updated_at": util.TimestampToString(l.UpdatedAt),
		}
	}
	return out
}
