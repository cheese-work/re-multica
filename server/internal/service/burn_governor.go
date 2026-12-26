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
// below every agent's concurrency limit. It records its decision every tick;
// Admit applies it only when settings.dispatch.burn_governor is true.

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
	Pace       *float64 `json:"-"` // highest pool pace; nil: no reading
	// Accounts is the pace of every account window that was read.
	Accounts map[string]float64 `json:"accounts,omitempty"`
	// Hot holds the reset time of each account window last read at burnSpeedUp
	// or above. While one of them cannot be read, the level does not rise.
	Hot map[string]time.Time `json:"hot,omitempty"`
}

// NextBurnState applies one tick of quota readings (the rows of the Sub2API
// get_account_quota query) to prev. A pool is one platform and window; its pace
// is the used share of its readable accounts over their elapsed share, so one
// spent account does not stop a pool that still has room.
func NextBurnState(prev BurnState, rows []map[string]any, maxSteps int, now time.Time) BurnState {
	next := BurnState{Steps: prev.Steps, UrgentOnly: prev.UrgentOnly, Accounts: map[string]float64{}, Hot: maps.Clone(prev.Hot)}
	if next.Hot == nil {
		next.Hot = map[string]time.Time{}
	}
	used, elapsed := map[string]float64{}, map[string]float64{}
	for _, row := range rows {
		window, _ := row["window"].(string)
		percent, ok := row["used_percent"].(float64)
		// Sub2API can report 0% for an active 5h window it has no reading of.
		if !ok || (window == "5h" && percent == 0) {
			continue
		}
		at, _ := row["resets_at"].(string)
		resets, err := time.Parse(time.RFC3339, at)
		length := burnWindows[window]
		if err != nil || length == 0 || !resets.After(now) {
			continue
		}
		passed := max(1-float64(resets.Sub(now))/float64(length), burnMinElapsed) * 100
		id, _ := row["account_id"].(int64)
		account := strconv.FormatInt(id, 10) + "/" + window
		next.Accounts[account] = percent / passed
		platform, _ := row["platform"].(string)
		used[platform+"/"+window] += percent
		elapsed[platform+"/"+window] += passed
		if percent/passed >= burnSpeedUp {
			next.Hot[account] = resets
		} else {
			delete(next.Hot, account)
		}
	}
	missingHot := false
	for account, resets := range next.Hot {
		if !resets.After(now) {
			delete(next.Hot, account)
		} else if _, read := next.Accounts[account]; !read {
			missingHot = true
		}
	}
	for pool := range used {
		if pace := used[pool] / elapsed[pool]; next.Pace == nil || pace > *next.Pace {
			next.Pace = &pace
		}
	}
	switch pace := next.Pace; {
	case pace == nil:
	case *pace > burnUrgentOnly:
		next.Steps, next.UrgentOnly = next.Steps+1, true
	case *pace > burnSlowDown:
		next.Steps++
		next.UrgentOnly = next.UrgentOnly && missingHot
	case !missingHot:
		next.UrgentOnly = false
		if *pace < burnSpeedUp {
			next.Steps--
		}
	}
	next.Steps = min(max(next.Steps, 0), max(maxSteps, 0))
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
	ws, err := g.Queries.GetWorkspace(ctx, workspace)
	if err != nil {
		return fmt.Errorf("burn governor: %w", err)
	}
	policy, err := ParseDispatchPolicy(ws.Settings)
	if err != nil {
		return fmt.Errorf("burn governor: %w", err)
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
	enforced := policy != nil && policy.BurnGovernor
	if err := g.Queries.InsertBurnDecision(ctx, db.InsertBurnDecisionParams{
		WorkspaceID: workspace, At: pgtype.Timestamptz{Time: at, Valid: true}, Pace: pace,
		Steps: int32(next.Steps), UrgentOnly: next.UrgentOnly, Enforced: enforced, Detail: detail,
	}); err != nil {
		return fmt.Errorf("burn governor: %w", err)
	}
	slog.Info("burn governor decision", "pace", pace.Float64, "readings", len(next.Accounts),
		"steps", next.Steps, "urgent_only", next.UrgentOnly, "enforced", enforced)
	return errors.Join(readErr, g.Queries.PruneBurnDecisions(ctx, db.PruneBurnDecisionsParams{
		WorkspaceID: workspace, Before: pgtype.Timestamptz{Time: at.Add(-burnKeep), Valid: true},
	}))
}
