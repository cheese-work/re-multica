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
// below every agent's concurrency limit. It only records that decision; run
// admission does not read it.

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
	Seen map[string]time.Time `json:"seen,omitempty"`
}

// readQuota is the one place that judges a snapshot. It returns the current
// readings, and whether every expected one is there: each row, and each account
// window read before whose reset is still ahead. It drops reset windows from
// seen and adds the ones it reads.
func readQuota(rows []map[string]any, seen map[string]time.Time, now time.Time) (paces map[string]float64, complete bool) {
	paces, complete = map[string]float64{}, true
	for _, row := range rows {
		window, _ := row["window"].(string)
		percent, ok := row["used_percent"].(float64)
		at, _ := row["resets_at"].(string)
		resets, err := time.Parse(time.RFC3339, at)
		length := burnWindows[window]
		id, _ := row["account_id"].(int64)
		account := strconv.FormatInt(id, 10) + "/" + window
		// Sub2API can report 0% for an active 5h window it has no reading of.
		if !ok || (window == "5h" && percent == 0) || err != nil || length == 0 || !resets.After(now) {
			// Keep the row as evidence that this account still exists.
			// A usable reading always wins over temporary unavailability.
			if unavailable, _ := row["traffic_unavailable"].(bool); unavailable {
				delete(seen, account)
			} else {
				complete = false
			}
			continue
		}
		passed := max(1-float64(resets.Sub(now))/float64(length), burnMinElapsed) * 100
		paces[account], seen[account] = percent/passed, resets
	}
	for account, resets := range seen {
		if !resets.After(now) {
			delete(seen, account)
		} else if _, read := paces[account]; !read {
			complete = false
		}
	}
	return paces, complete
}

// NextBurnState applies one tick of quota readings (the rows of the Sub2API
// get_account_quota query) to prev. The fastest burning account window decides.
// An incomplete snapshot can slow runs down but never speeds them up.
func NextBurnState(prev BurnState, rows []map[string]any, maxSteps int, now time.Time) BurnState {
	next := BurnState{Steps: prev.Steps, UrgentOnly: prev.UrgentOnly, Seen: maps.Clone(prev.Seen)}
	if next.Seen == nil {
		next.Seen = map[string]time.Time{}
	}
	var complete bool
	next.Accounts, complete = readQuota(rows, next.Seen, now)
	for _, pace := range next.Accounts {
		if next.Pace == nil || pace > *next.Pace {
			next.Pace = &pace
		}
	}
	switch pace := next.Pace; {
	case pace == nil:
	case *pace > burnUrgentOnly:
		next.Steps, next.UrgentOnly = next.Steps+1, true
	case *pace > burnSlowDown:
		next.Steps++
		next.UrgentOnly = next.UrgentOnly && !complete
	case complete:
		next.UrgentOnly = false
		if *pace < burnSpeedUp {
			next.Steps--
		}
	}
	// A lowered owner limit caps the steps only on a complete snapshot.
	limit := max(maxSteps, 0)
	if !complete {
		limit = max(limit, prev.Steps)
	}
	next.Steps = min(max(next.Steps, 0), limit)
	return next
}

// QuotaSource reads the upstream account quota of the one workspace it is
// configured for; ok is false when there is none.
type QuotaSource interface {
	AccountQuota(ctx context.Context) (workspace pgtype.UUID, rows []map[string]any, ok bool, err error)
}

// BurnGovernor records one decision per tick.
type BurnGovernor struct {
	Queries *db.Queries
	Source  QuotaSource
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
	next := NextBurnState(prev, rows, int(limit)-1, time.Now())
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
	return errors.Join(readErr, g.Queries.PruneBurnDecisions(ctx, db.PruneBurnDecisionsParams{
		WorkspaceID: workspace, Before: pgtype.Timestamptz{Time: at.Add(-burnKeep), Valid: true},
	}))
}
