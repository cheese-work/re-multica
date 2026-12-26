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
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// Run admission (RC-329) is one gate in front of the run queue, beside the
// Triage door. A workspace opts in with a settings.dispatch object, one setting
// per rule: a missing setting leaves its rule off. A person who names an agent
// (@mention, or "wake now") is never refused.

// DispatchPolicy is a workspace's settings.dispatch object.
type DispatchPolicy struct {
	// Paused refuses derived runs, until PausedUntil when that is set.
	Paused       bool       `json:"paused"`
	PausedReason string     `json:"paused_reason,omitempty"`
	PausedUntil  *time.Time `json:"paused_until,omitempty"`
	// Unchanged declines a repeating timer when nothing changed since the
	// agent's last completed run on the issue.
	Unchanged bool `json:"unchanged,omitempty"`
	// HeadAnswered declines another agent's request for a pull request head the
	// agent already answered.
	HeadAnswered bool `json:"head_answered,omitempty"`
	RunCap7d     int  `json:"run_cap_7d,omitempty"` // runs per issue in 7 days; 0: off
	WIPCap       int  `json:"wip_cap,omitempty"`    // started issues per agent; 0: off
	// BurnGovernor applies the burn governor's decisions (RC-659). Off, they
	// are only logged.
	BurnGovernor bool `json:"burn_governor,omitempty"`
}

// AdmitFacts is everything Admit decides on.
type AdmitFacts struct {
	Policy         *DispatchPolicy // nil: the workspace is not gated
	Now            time.Time
	HumanMention   bool // a person named the agent
	ReviewRequest  bool // another agent named the agent
	ClockWakeup    bool // a repeating issue timer fired by time alone
	InputUnchanged bool // the input fingerprint equals the agent's last completed run's
	HeadAnswered   bool // the agent already answered the current pull request head
	Runs7d         int  // runs created on the issue in the last 7 days
	Unstarted      bool
	OwnerStarted   int  // other started issues the agent holds
	PersonRequest  bool // a person's own action asked for the run
	Urgent         bool // the issue's priority is urgent
	BurnSteps      int  // the burn governor's latest decision
	BurnUrgentOnly bool
	ActiveRuns     int // the agent's queued and running tasks
	AgentLimit     int // the agent's own concurrency limit
}

// Admit returns "" when the run may be queued, else why it is declined.
func Admit(f AdmitFacts) dispatch.ReasonCode {
	p := f.Policy
	switch {
	case p == nil || f.HumanMention:
		return ""
	case p.Paused && (p.PausedUntil == nil || f.Now.Before(*p.PausedUntil)):
		return dispatch.ReasonDispatchPaused
	case p.Unchanged && f.ClockWakeup && f.InputUnchanged:
		return dispatch.ReasonUnchanged
	case p.HeadAnswered && f.ReviewRequest && f.HeadAnswered:
		return dispatch.ReasonHeadAnswered
	case p.RunCap7d > 0 && f.Runs7d >= p.RunCap7d:
		return dispatch.ReasonRunCap
	case p.WIPCap > 0 && f.Unstarted && f.OwnerStarted >= p.WIPCap:
		return dispatch.ReasonWIPFull
	case p.BurnGovernor:
		return paceDecline(f)
	}
	return ""
}

// paceDecline is the burn governor's rule. A person's request always passes.
// The steps come off the agent's own limit, so the governor never goes above
// it, and at least one run stays.
func paceDecline(f AdmitFacts) dispatch.ReasonCode {
	switch {
	case f.HumanMention || f.PersonRequest:
	case f.BurnUrgentOnly && !f.Urgent:
		return dispatch.ReasonPaceUrgentOnly
	case f.BurnSteps > 0 && f.ActiveRuns >= max(f.AgentLimit-f.BurnSteps, 1):
		return dispatch.ReasonPaceLimit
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
// Blocked is the issue a run cap moved to Blocked, for the caller to publish.
type RunNotAdmittedError struct {
	Reason            dispatch.ReasonCode
	Blocked           *db.Issue
	BlockedFromStatus string
}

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
	IssueID, AgentID pgtype.UUID
	HeadSHA          string
	Instruction      string // a wakeup's instruction, part of its input
	HumanMention     bool
	PersonRequest    bool // counts for the burn governor only
	ReviewRequest    bool
	ClockWakeup      bool
	HeldNote         string // the kept wakeup's note: a repeat is not a new decline
}

// heldNotePrefix starts the note on a wakeup that admission declined and kept.
// ListPendingWakeupInputGroups matches it.
const heldNotePrefix = "Run not admitted: "

func heldNote(reason dispatch.ReasonCode) string {
	return heldNotePrefix + string(reason) + ". The wakeup is kept and retried."
}

// lockRunAdmission takes the admission locks ahead of an issue row lock in a
// gated workspace. An enqueue takes them first and locks the issue after (a run
// cap), so a path that locks the issue and then admits must call this before.
func lockRunAdmission(ctx context.Context, q *db.Queries, issueID, agentID pgtype.UUID) error {
	row, err := q.GetRunAdmissionFacts(ctx, db.GetRunAdmissionFactsParams{IssueID: issueID, AgentID: agentID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !row.Gated) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("run admission: %w", err)
	}
	return q.LockRunAdmission(ctx, db.LockRunAdmissionParams{IssueID: issueID, AgentID: agentID})
}

// admitIssueRun applies Admit to one issue run inside the caller's insert
// transaction q. In a gated workspace it first takes the issue and agent
// admission locks, so the check and the insert are serialized. A run cap moves
// the issue to Blocked in the same transaction. It returns the run's input
// fingerprint for the task context. A read error refuses, as at the Triage door.
func admitIssueRun(ctx context.Context, q *db.Queries, req admitRequest) (string, error) {
	if !req.IssueID.Valid {
		// A chat, doc or quick-create retry has no issue: only the pause applies.
		agent, err := q.GetAgent(ctx, req.AgentID)
		if err != nil {
			return "", fmt.Errorf("run admission: %w", err)
		}
		return "", admitWorkspaceRun(ctx, q, agent.WorkspaceID)
	}
	params := db.GetRunAdmissionFactsParams{IssueID: req.IssueID, AgentID: req.AgentID, HeadSha: req.HeadSHA, Instruction: req.Instruction}
	row, err := q.GetRunAdmissionFacts(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !row.Gated) {
		return "", nil
	}
	if err == nil {
		if err = q.LockRunAdmission(ctx, db.LockRunAdmissionParams{IssueID: req.IssueID, AgentID: req.AgentID}); err == nil {
			row, err = q.GetRunAdmissionFacts(ctx, params)
		}
	}
	policy, perr := ParseDispatchPolicy(row.Settings)
	if err = errors.Join(err, perr); err != nil {
		return "", fmt.Errorf("run admission: %w", err)
	}
	facts := AdmitFacts{
		Policy: policy, Now: time.Now(),
		HumanMention: req.HumanMention, ReviewRequest: req.ReviewRequest, ClockWakeup: req.ClockWakeup,
		InputUnchanged: row.LastFingerprint != "" && row.LastFingerprint == row.InputFingerprint,
		HeadAnswered:   row.HeadAnswered, Runs7d: int(row.Runs7d),
		Unstarted: row.StatusCategory == issuestatus.CategoryUnstarted, OwnerStarted: int(row.OwnerStarted),
		PersonRequest: req.PersonRequest, Urgent: row.Urgent,
		BurnSteps: int(row.BurnSteps), BurnUrgentOnly: row.BurnUrgentOnly,
		ActiveRuns: int(row.ActiveRuns), AgentLimit: int(row.AgentLimit),
	}
	reason := Admit(facts)
	if would := paceDecline(facts); reason == "" && would != "" {
		slog.Info("burn governor would refuse (log only)", "issue_id", util.UUIDToString(req.IssueID), "agent_id", util.UUIDToString(req.AgentID), "reason", would)
	}
	if reason == "" {
		return row.InputFingerprint, nil
	}
	declined := &RunNotAdmittedError{Reason: reason}
	// Already counted, and a run cap already blocked the issue: a retry must not
	// block it again after a person unblocked it.
	if req.HeldNote == heldNote(reason) {
		return "", declined
	}
	obsmetrics.RunAdmissionDeclined.WithLabelValues(string(reason)).Inc()
	slog.Info("run not admitted", "issue_id", util.UUIDToString(req.IssueID), "agent_id", util.UUIDToString(req.AgentID), "reason", reason)
	if reason == dispatch.ReasonRunCap {
		if err := blockOnRunCap(ctx, q, req.IssueID, declined); err != nil {
			return "", err
		}
	}
	return "", declined
}

// requestedByAgent reports whether an agent asked for a "wake now" receipt.
func requestedByAgent(payload []byte) bool {
	var p struct {
		Agent string `json:"requested_by_agent"`
	}
	return json.Unmarshal(payload, &p) == nil && p.Agent != ""
}

// admitInsert applies admission inside an insert transaction q. A decline is
// kept in *declined and reported as false with a nil error, so the caller
// commits without a row and keeps a run cap's Blocked move.
func admitInsert(ctx context.Context, q *db.Queries, req admitRequest, declined *error) (bool, error) {
	_, err := admitIssueRun(ctx, q, req)
	if _, ok := AdmissionReason(err); ok {
		*declined = err
		return false, nil
	}
	return err == nil, err
}

// admitFunc applies admission inside an insert transaction. It reports false
// with a nil error on a decline, which the caller keeps itself.
type admitFunc func(q *db.Queries) (bool, error)

// admitWith returns an admitFunc for req that records a decline in *declined.
func admitWith(ctx context.Context, req admitRequest, declined *error) admitFunc {
	return func(q *db.Queries) (bool, error) { return admitInsert(ctx, q, req, declined) }
}

// blockOnRunCap moves an open issue to Blocked and records why, as a typed
// status_changed activity.
func blockOnRunCap(ctx context.Context, q *db.Queries, issueID pgtype.UUID, declined *RunNotAdmittedError) error {
	issue, err := q.GetIssue(ctx, issueID)
	if err != nil {
		return err
	}
	// Lock, then read again: a close committed while waiting must stand.
	if _, err = q.LockIssueForWrite(ctx, db.LockIssueForWriteParams{ID: issue.ID, WorkspaceID: issue.WorkspaceID}); err != nil {
		return err
	}
	if issue, err = q.GetIssue(ctx, issueID); err != nil {
		return err
	}
	category, err := issuestatus.CategoryWithError(ctx, q, issue.WorkspaceID, issue.Status)
	if err != nil || issue.Status == issuestatus.Blocked || category == issuestatus.CategoryDone || category == issuestatus.CategoryClosed {
		return err
	}
	updated, err := q.UpdateIssueStatus(ctx, db.UpdateIssueStatusParams{ID: issue.ID, Status: issuestatus.Blocked, WorkspaceID: issue.WorkspaceID})
	if err != nil {
		return err
	}
	details, _ := json.Marshal(map[string]any{"from": issue.Status, "to": issuestatus.Blocked, "source": "run_admission", "reason": declined.Reason})
	if _, err = q.CreateActivity(ctx, db.CreateActivityParams{ID: dbid.NewV7(), WorkspaceID: issue.WorkspaceID, IssueID: issue.ID,
		ActorType: util.StrToText("system"), Action: "status_changed", Details: details}); err != nil {
		return err
	}
	declined.Blocked, declined.BlockedFromStatus = &updated, issue.Status
	return nil
}

// inSavepoint runs fn under a savepoint of tx, so a failed statement in it
// cannot abort tx. A decline keeps fn's writes; any other error undoes them.
// tx is nil for a service without a transaction starter.
func inSavepoint(ctx context.Context, tx pgx.Tx, q *db.Queries, fn func(*db.Queries) error) error {
	if tx == nil {
		return fn(q)
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer sp.Rollback(ctx)
	ferr := fn(q.WithTx(sp))
	if _, declined := AdmissionReason(ferr); ferr != nil && !declined {
		return ferr
	}
	if err := sp.Commit(ctx); err != nil {
		return err
	}
	return ferr
}

// publishAdmission publishes a run-cap status change after its transaction
// committed.
func (s *TaskService) publishAdmission(ctx context.Context, err error) {
	var na *RunNotAdmittedError
	if errors.As(err, &na) && na.Blocked != nil {
		s.broadcastIssueUpdated(ctx, *na.Blocked, na.BlockedFromStatus)
	}
}

// admitWorkspaceRun refuses an issue-less derived run while the workspace is
// paused, or while the burn governor admits urgent issues only.
func admitWorkspaceRun(ctx context.Context, q *db.Queries, workspaceID pgtype.UUID) error {
	ws, err := q.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("run admission: %w", err)
	}
	policy, err := ParseDispatchPolicy(ws.Settings)
	if err != nil {
		return fmt.Errorf("run admission: %w", err)
	}
	facts := AdmitFacts{Policy: policy, Now: time.Now()}
	if policy != nil && policy.BurnGovernor {
		last, err := q.GetLatestBurnDecision(ctx, workspaceID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("run admission: %w", err)
		}
		facts.BurnUrgentOnly = last.UrgentOnly
	}
	if reason := Admit(facts); reason != "" {
		obsmetrics.RunAdmissionDeclined.WithLabelValues(string(reason)).Inc()
		return &RunNotAdmittedError{Reason: reason}
	}
	return nil
}

// PullNextTodo frees a WIP slot: when an agent's issue closes, the agent's
// oldest todo issue without a pending run is enqueued, still through admission.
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
