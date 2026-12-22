package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/dispatch"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Run admission (RC-329) is one gate in front of the issue run queue, beside
// the Triage door. A workspace opts in with a settings.dispatch object, and
// each limit in it is off until set. A person who names an agent (@mention,
// or "wake now") is never refused: that cost is one the person chose.

// DispatchPolicy is a workspace's settings.dispatch object.
type DispatchPolicy struct {
	Paused       bool       `json:"paused"`
	PausedReason string     `json:"paused_reason,omitempty"`
	PausedUntil  *time.Time `json:"paused_until,omitempty"`
	RunCap7d     int        `json:"run_cap_7d,omitempty"`
	WIPCap       int        `json:"wip_cap,omitempty"`
}

// AdmitFacts is everything Admit decides on.
type AdmitFacts struct {
	Policy            *DispatchPolicy // nil: the workspace is not gated
	Now               time.Time
	HumanMention      bool // a person named the agent
	HumanAction       bool // a person's own action caused the run
	ClockWakeup       bool // an issue wakeup fired by time alone
	InputSinceLastRun bool // the issue or a comment changed after the agent's last completed run
	HeadAnswered      bool // the agent completed a run on the current pull request head
	Runs7d            int  // runs created on the issue in the last 7 days
	Unstarted         bool
	OwnerStarted      int // other started issues the agent holds
}

// Admit returns "" when the run may be queued, else why it is declined.
func Admit(f AdmitFacts) dispatch.ReasonCode {
	p := f.Policy
	switch {
	case p == nil || f.HumanMention:
		return ""
	case p.Paused && (p.PausedUntil == nil || f.Now.Before(*p.PausedUntil)):
		return dispatch.ReasonDispatchPaused
	case f.ClockWakeup && !f.InputSinceLastRun:
		return dispatch.ReasonUnchanged
	case f.HeadAnswered && !f.HumanAction:
		return dispatch.ReasonHeadAnswered
	case p.RunCap7d > 0 && f.Runs7d >= p.RunCap7d:
		return dispatch.ReasonRunCap
	case p.WIPCap > 0 && f.Unstarted && f.OwnerStarted >= p.WIPCap:
		return dispatch.ReasonWIPFull
	}
	return ""
}

// ParseDispatchPolicy reads the dispatch object from workspace settings: nil
// when there is none, an error for a value admission cannot use.
func ParseDispatchPolicy(settings []byte) (*DispatchPolicy, error) {
	var s struct {
		Dispatch *DispatchPolicy `json:"dispatch"`
	}
	if len(settings) > 0 {
		if err := json.Unmarshal(settings, &s); err != nil {
			return nil, fmt.Errorf("settings.dispatch: %w", err)
		}
	}
	if p := s.Dispatch; p != nil && (p.RunCap7d < 0 || p.WIPCap < 0) {
		return nil, errors.New("settings.dispatch: caps must not be negative")
	}
	return s.Dispatch, nil
}

// RunNotAdmittedError is returned by an enqueue that run admission declined.
type RunNotAdmittedError struct{ Reason dispatch.ReasonCode }

func (e *RunNotAdmittedError) Error() string { return "run not admitted: " + string(e.Reason) }

// AdmissionReason reports the decline reason carried by err, if any.
func AdmissionReason(err error) (dispatch.ReasonCode, bool) {
	var na *RunNotAdmittedError
	if errors.As(err, &na) {
		return na.Reason, true
	}
	return "", false
}

type admitRequest struct {
	IssueID, AgentID                       pgtype.UUID
	HeadSHA                                string
	HumanMention, HumanAction, ClockWakeup bool
}

// admitIssueRun applies Admit to one issue run. q is the caller's handle, so a
// transaction reads its own writes. As at the Triage door, a read error
// refuses: a run that cannot be shown to be allowed must not start.
func admitIssueRun(ctx context.Context, q *db.Queries, req admitRequest) error {
	row, err := q.GetRunAdmissionFacts(ctx, db.GetRunAdmissionFactsParams{IssueID: req.IssueID, AgentID: req.AgentID, HeadSha: req.HeadSHA})
	if errors.Is(err, pgx.ErrNoRows) { // no issue, or an issue-less run
		return nil
	}
	policy, perr := ParseDispatchPolicy(row.Settings)
	if err = errors.Join(err, perr); err != nil {
		return fmt.Errorf("run admission: %w", err)
	}
	reason := Admit(AdmitFacts{
		Policy: policy, Now: time.Now(),
		HumanMention: req.HumanMention, HumanAction: req.HumanAction, ClockWakeup: req.ClockWakeup,
		InputSinceLastRun: !row.LastCompletedAt.Valid || (row.LastInputAt.Valid && row.LastInputAt.Time.After(row.LastCompletedAt.Time)),
		HeadAnswered:      row.HeadAnswered, Runs7d: int(row.Runs7d),
		Unstarted: row.StatusCategory == issuestatus.CategoryUnstarted, OwnerStarted: int(row.OwnerStarted),
	})
	if reason == "" {
		return nil
	}
	obsmetrics.RunAdmissionDeclined.WithLabelValues(string(reason)).Inc()
	slog.Info("run not admitted", "issue_id", util.UUIDToString(req.IssueID), "agent_id", util.UUIDToString(req.AgentID), "reason", reason)
	return &RunNotAdmittedError{Reason: reason}
}

// admitTaskRun is admitIssueRun for TaskService enqueues. An issue that hits
// the run cap moves to Blocked, so it stops drawing runs until a person acts.
func (s *TaskService) admitTaskRun(ctx context.Context, issue db.Issue, req admitRequest) error {
	err := admitIssueRun(ctx, s.Queries, req)
	if reason, _ := AdmissionReason(err); reason != dispatch.ReasonRunCap || issue.Status == issuestatus.Blocked {
		return err
	}
	updated, uerr := s.Queries.UpdateIssueStatus(ctx, db.UpdateIssueStatusParams{ID: issue.ID, Status: issuestatus.Blocked, WorkspaceID: issue.WorkspaceID})
	if uerr != nil {
		slog.Warn("run cap: move issue to blocked failed", "issue_id", util.UUIDToString(issue.ID), "error", uerr)
		return err
	}
	s.broadcastIssueUpdated(ctx, updated, issue.Status)
	return err
}

// PullNextTodo frees a WIP slot: when an agent's issue closes, the agent's
// oldest todo issue without a live run is enqueued, still through admission.
func (s *TaskService) PullNextTodo(ctx context.Context, closedIssueID pgtype.UUID) {
	closed, err := s.Queries.GetIssue(ctx, closedIssueID)
	if err != nil || closed.AssigneeType.String != "agent" {
		return
	}
	if c := issuestatus.Category(ctx, s.Queries, closed.WorkspaceID, closed.Status); c != issuestatus.CategoryDone && c != issuestatus.CategoryClosed {
		return
	}
	next, err := s.Queries.GetNextTodoIssueForAgent(ctx, db.GetNextTodoIssueForAgentParams{WorkspaceID: closed.WorkspaceID, AgentID: closed.AssigneeID})
	if err != nil {
		return
	}
	if _, err := s.EnqueueTaskForIssue(ctx, next); err != nil {
		slog.Info("wip pull: todo issue not enqueued", "issue_id", util.UUIDToString(next.ID), "error", err)
	}
}
