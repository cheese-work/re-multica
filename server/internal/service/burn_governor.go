package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// The burn governor (RC-659) compares how much of each upstream quota window is
// used with how much of it has passed, and turns that into a number of steps
// below every agent's concurrency limit. Run admission ignores the pace
// decision. The per-provider decision can apply saver when the workspace opts in.

const (
	burnSlowDown   = 1.0  // above: one step fewer parallel runs
	burnUrgentOnly = 1.3  // above: urgent issues only
	burnSpeedUp    = 0.8  // below: one step more
	burnMinElapsed = 0.05 // floor, so a window that just reset cannot divide by ~0
	burnKeep       = 30 * 24 * time.Hour
)

var burnWindows = map[string]time.Duration{"5h": 5 * time.Hour, "7d": 7 * 24 * time.Hour}

// BurnState is what one tick decides and the next one starts from.
type BurnState struct {
	Steps      int      `json:"-"`
	UrgentOnly bool     `json:"-"`
	Pace       *float64 `json:"-"` // highest account pace; nil: no reading
	// Accounts is the pace of every account window that was read.
	Accounts map[string]float64 `json:"accounts,omitempty"`
	// Seen holds the reset time of every account window that was read. Until
	// then, a tick that cannot read it does not raise the level.
	Seen       map[string]time.Time             `json:"seen,omitempty"`
	Evaluation *BurnEvaluation                  `json:"evaluation,omitempty"`
	Providers  map[string]providerSaverDecision `json:"providers,omitempty"`
}

type BurnEvaluation struct {
	At             time.Time                `json:"at"`
	PreviousSteps  int                      `json:"previous_steps"`
	PreviousUrgent bool                     `json:"previous_urgent_only"`
	MaxSteps       int                      `json:"max_steps"`
	ReadFailed     bool                     `json:"read_failed,omitempty"`
	Complete       bool                     `json:"complete"`
	Inactive       bool                     `json:"has_inactive_window,omitempty"`
	Rejected       map[string]BurnRejection `json:"rejected,omitempty"`
}

// BurnRejection contains only the normalized account-window input and a
// fixed reason. Account names and upstream error messages never reach detail.
type BurnRejection struct {
	Reason      string `json:"reason"`
	ObservedAt  string `json:"observed_at,omitempty"`
	ResetsAt    string `json:"resets_at,omitempty"`
	LastUsedAt  string `json:"last_used_at,omitempty"`
	Unavailable bool   `json:"traffic_unavailable,omitempty"`
}

// readQuota records both the usable paces and the evidence behind omissions.
func (next *BurnState) readQuota(rows []map[string]any) {
	e := next.Evaluation
	e.Rejected = make(map[string]BurnRejection)
	next.Accounts = make(map[string]float64)
	for _, row := range rows {
		window, _ := row["window"].(string)
		// Codex's short window is a new input to the saver meter only.
		if row["saver_only"] == true {
			continue
		}
		percent, usable := row["used_percent"].(float64)
		resets := burnTime(row, "resets_at")
		length := burnWindows[window]
		id, _ := row["account_id"].(int64)
		account := strconv.FormatInt(id, 10) + "/" + window
		if usable && (window != "5h" || percent != 0) && length != 0 && resets.After(e.At) {
			passed := max(1-float64(resets.Sub(e.At))/float64(length), burnMinElapsed) * 100
			next.Accounts[account], next.Seen[account] = percent/passed, resets
			continue
		}
		reason, _ := row["rejection_reason"].(string)
		unavailable, _ := row["traffic_unavailable"].(bool)
		switch reason {
		case "no_active_window", "expired_window", "idle_account":
			delete(next.Seen, account)
			e.Inactive = true
		case "read_failed", "stale_read":
			e.Complete = false
		default:
			reason = "unknown_reading"
			if unavailable {
				delete(next.Seen, account)
			} else {
				e.Complete = false
			}
		}
		e.Rejected[account] = BurnRejection{
			Reason: reason, ObservedAt: burnTimeString(burnTime(row, "observed_at")),
			ResetsAt: burnTimeString(resets), LastUsedAt: burnTimeString(burnTime(row, "last_used_at")),
			Unavailable: unavailable,
		}
	}
	for account, resets := range next.Seen {
		if !resets.After(e.At) {
			delete(next.Seen, account)
		} else if _, read := next.Accounts[account]; !read {
			e.Complete = false
			if _, logged := e.Rejected[account]; !logged {
				e.Rejected[account] = BurnRejection{Reason: "missing_window", ResetsAt: burnTimeString(resets)}
			}
		}
	}
}

func burnTime(row map[string]any, field string) time.Time {
	value, _ := row[field].(string)
	at, _ := time.Parse(time.RFC3339, value)
	return at
}

func burnTimeString(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
}

// NextBurnState applies one tick of quota readings to prev. The fastest
// burning account window decides. Incomplete snapshots cannot speed up.
func NextBurnState(prev BurnState, rows []map[string]any, maxSteps int, now time.Time) BurnState {
	return nextBurnState(prev, rows, maxSteps, now, false)
}

func nextBurnState(prev BurnState, rows []map[string]any, maxSteps int, now time.Time, readFailed bool) BurnState {
	e := &BurnEvaluation{
		At: now, PreviousSteps: prev.Steps, PreviousUrgent: prev.UrgentOnly,
		MaxSteps: maxSteps, Complete: !readFailed, ReadFailed: readFailed,
	}
	next := BurnState{Seen: maps.Clone(prev.Seen), Evaluation: e}
	if next.Seen == nil {
		next.Seen = map[string]time.Time{}
	}
	if readFailed {
		rows = nil
	}
	next.readQuota(rows)
	next.Providers = providerSaverDecisions(prev.Providers, rows, now, readFailed)
	for _, pace := range next.Accounts {
		if next.Pace == nil || pace > *next.Pace {
			next.Pace = &pace
		}
	}
	next.Steps, next.UrgentOnly = e.level(next.Pace)
	return next
}

// level uses only persisted decision inputs so the transition can be replayed.
func (e BurnEvaluation) level(pace *float64) (steps int, urgent bool) {
	steps, urgent = e.PreviousSteps, e.PreviousUrgent
	switch {
	case pace == nil:
		if e.Complete && e.Inactive {
			steps, urgent = steps-1, false
		}
	case *pace > burnUrgentOnly:
		steps, urgent = steps+1, true
	case *pace > burnSlowDown:
		steps, urgent = steps+1, urgent && !e.Complete
	case e.Complete:
		urgent = false
		if *pace < burnSpeedUp {
			steps--
		}
	}
	limit := max(e.MaxSteps, 0)
	if !e.Complete {
		limit = max(limit, e.PreviousSteps)
	}
	return min(max(steps, 0), limit), urgent
}

// QuotaSource reads the upstream account quota of the one workspace it is
// configured for; ok is false when there is none.
type QuotaSource interface {
	AccountQuota(ctx context.Context) (workspace pgtype.UUID, rows []map[string]any, ok bool, err error)
}

// BurnGovernor records one decision per tick and reconciles opt-in saver.
type BurnGovernor struct {
	Queries *db.Queries
	Source  QuotaSource
	Tasks   *TaskService
}

// Tick decides for the tick at `at`. A failed read is a tick without readings:
// it is recorded and never raises the level.
func (g BurnGovernor) Tick(ctx context.Context, at time.Time) error {
	workspace, rows, ok, readErr := g.Source.AccountQuota(ctx)
	if !ok {
		return readErr
	}
	var prev BurnState
	last, err := g.Queries.GetLatestBurnDecision(ctx, workspace)
	switch {
	case err == nil:
		if err := json.Unmarshal(last.Detail, &prev); err != nil {
			return fmt.Errorf("burn governor: %w", err)
		}
		prev.Steps, prev.UrgentOnly = int(last.Steps), last.UrgentOnly
	case !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("burn governor: %w", err)
	}
	limit, err := g.Queries.GetMaxAgentConcurrency(ctx, workspace)
	if err != nil {
		return fmt.Errorf("burn governor: %w", err)
	}
	next := nextBurnState(prev, rows, int(limit)-1, time.Now().UTC(), readErr != nil)
	detail, err := json.Marshal(next)
	if err != nil {
		return fmt.Errorf("burn governor: %w", err)
	}
	var pace pgtype.Float8
	if next.Pace != nil {
		pace = pgtype.Float8{Float64: *next.Pace, Valid: true}
	}
	if err := g.Queries.InsertBurnDecision(ctx, db.InsertBurnDecisionParams{
		WorkspaceID: workspace, At: pgtype.Timestamptz{Time: at, Valid: true}, Pace: pace,
		Steps: int32(next.Steps), UrgentOnly: next.UrgentOnly, Detail: detail,
	}); err != nil {
		return fmt.Errorf("burn governor: %w", err)
	}
	slog.Info("burn governor decision", "pace", pace.Float64, "readings", len(next.Accounts),
		"steps", next.Steps, "urgent_only", next.UrgentOnly)
	var applyErr error
	if g.Tasks != nil {
		applyErr = g.Tasks.applyMeterSaver(ctx, workspace, at)
	}
	return errors.Join(readErr, applyErr, g.Queries.PruneBurnDecisions(ctx, db.PruneBurnDecisionsParams{
		WorkspaceID: workspace, Before: pgtype.Timestamptz{Time: at.Add(-burnKeep), Valid: true},
	}))
}
