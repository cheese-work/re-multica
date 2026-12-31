package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// StrandedWaitReasons returns the candidate issues with no effective wakeup.
// A stranded issue with no armed wakeups has an empty reason list.
func (s *IssueWakeupService) StrandedWaitReasons(ctx context.Context, tx pgx.Tx, workspaceID pgtype.UUID, ids []pgtype.UUID, hidden projectaccess.Hidden) (map[pgtype.UUID][]string, error) {
	return s.strandedWaitReasons(ctx, tx, workspaceID, ids, hidden, nil)
}

func (s *IssueWakeupService) strandedWaitReasons(ctx context.Context, tx pgx.Tx, workspaceID pgtype.UUID, ids []pgtype.UUID, hidden projectaccess.Hidden, dependencies map[pgtype.UUID][]pgtype.UUID) (map[pgtype.UUID][]string, error) {
	stranded := make(map[pgtype.UUID][]string, len(ids))
	if len(ids) == 0 {
		return stranded, nil
	}
	for _, id := range ids {
		stranded[id] = nil
	}

	q := db.New(tx)
	wakeups, err := q.ListArmedWakeupsForStrandedCheck(ctx, db.ListArmedWakeupsForStrandedCheckParams{
		WorkspaceID: workspaceID, IssueIds: ids,
	})
	if err != nil {
		return nil, err
	}
	for _, w := range wakeups {
		reasons, candidate := stranded[w.IssueID]
		if !candidate || (w.SystemRule.String == "blockers_done" && len(dependencies[w.IssueID]) > 0) {
			continue
		}
		reason, err := s.ineffectiveWakeupReason(ctx, tx, q, w, hidden)
		if err != nil {
			return nil, err
		}
		if reason == "" {
			delete(stranded, w.IssueID)
		} else if !slices.Contains(reasons, reason) {
			stranded[w.IssueID] = append(reasons, reason)
		}
	}
	return stranded, nil
}

func (s *IssueWakeupService) ineffectiveWakeupReason(ctx context.Context, tx pgx.Tx, q *db.Queries, w db.IssueWakeup, hidden projectaccess.Hidden) (string, error) {
	if w.SystemRule.Valid || !hasWakeupCondition(w.Condition) {
		return "", nil
	}
	var c WakeupCondition
	if err := json.Unmarshal(w.Condition, &c); err != nil {
		return "", err
	}
	if c.Type == "pull_request" && c.Event == "conflicts" {
		return "Wakeup only watches for merge conflicts", nil
	}
	// A report reader must be able to see the target before its status can
	// affect the report. The workspace-wide scheduled check has no hidden set.
	if c.Type == "other_issue" && !hidden.Empty() {
		targetID, err := util.ParseUUID(c.IssueID)
		if err != nil {
			return "", err
		}
		target, err := q.GetIssue(ctx, targetID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if target.WorkspaceID != w.WorkspaceID || !hidden.CanSeeProject(target.ProjectID) {
			return "", nil
		}
	}
	met, fingerprint, observed, err := s.evaluateCondition(ctx, tx, q, w)
	if conditionDiagnostic(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if c.Type == "other_issue" {
		switch observed["status"] {
		case "backlog":
			return "Wakeup target is in backlog", nil
		case "cancelled":
			return "Wakeup target is cancelled", nil
		}
	}
	// A checks rule registered against a finished head is armed to see the
	// next result. Its baseline alone does not satisfy that wait.
	if met && (!conditionFiresOnChange(w.Condition) || conditionNewlyMet(w.ConditionState, fingerprint)) {
		return "Wakeup condition already met", nil
	}
	return "", nil
}
