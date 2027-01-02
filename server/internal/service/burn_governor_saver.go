package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const meterSaverSource = "quota_meter"

type meterSaverPolicy struct {
	Until      time.Time `json:"until"`
	Mode       string    `json:"mode"`
	Reason     string    `json:"reason"`
	Source     string    `json:"source"`
	HoldAgents []string  `json:"hold_agents,omitempty"`
}

type meterSaverSettings struct {
	Auto  bool                        `json:"provider_saver_auto"`
	Human map[string]json.RawMessage  `json:"provider_limits"`
	Meter map[string]meterSaverPolicy `json:"meter_provider_limits"`
}

// applyMeterSaver uses the recorded decision for this tick. The human policy
// lock protects the settings snapshot and the write, in that order.
func (s *TaskService) applyMeterSaver(ctx context.Context, ws pgtype.UUID, at time.Time) error {
	workspace, err := s.Queries.GetWorkspace(ctx, ws)
	if err != nil {
		return err
	}
	var gate struct {
		Auto bool `json:"provider_saver_auto"`
	}
	if json.Unmarshal(workspace.Settings, &gate) != nil || !gate.Auto {
		return nil
	}
	if s.TxStarter == nil {
		return errors.New("quota saver requires a transaction")
	}
	withoutRoute := map[string]int{}
	err = s.runInTxHandle(ctx, func(tx pgx.Tx, q *db.Queries) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::uuid::text || ':provider_limits', 0))`, ws); err != nil {
			return err
		}
		workspace, err := q.LockWorkspaceForRepoApproval(ctx, ws)
		if err != nil {
			return err
		}
		var cfg meterSaverSettings
		if err := json.Unmarshal(workspace.Settings, &cfg); err != nil || !cfg.Auto {
			return err
		}
		last, err := q.GetLatestBurnDecision(ctx, ws)
		if err != nil || !last.At.Time.Equal(at.Truncate(time.Microsecond)) {
			return err
		}
		var state BurnState
		if err := json.Unmarshal(last.Detail, &state); err != nil {
			return err
		}
		if state.Evaluation == nil || len(state.Providers) == 0 {
			return nil
		}
		now := time.Now().UTC()
		next := cfg.meterPolicies(state, now)
		if len(next) > 0 {
			if err := s.planMeterSaver(ctx, tx, q, ws, now, next, withoutRoute); err != nil {
				return err
			}
		} else {
			_, err := tx.Exec(ctx, `UPDATE workspace SET settings = settings - 'meter_provider_limits',
				updated_at = clock_timestamp() WHERE id = $1 AND settings ? 'meter_provider_limits'`, ws)
			return err
		}
		data, err := json.Marshal(next)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE workspace SET settings = jsonb_set(settings, '{meter_provider_limits}', $2::jsonb),
			updated_at = clock_timestamp() WHERE id = $1 AND settings->'meter_provider_limits' IS DISTINCT FROM $2::jsonb`, ws, data)
		return err
	})
	if err == nil {
		for provider, count := range withoutRoute {
			slog.Info("quota meter saver", "workspace_id", util.UUIDToString(ws), "provider", provider, "agents_without_route", count)
		}
	}
	return err
}

func (cfg meterSaverSettings) meterPolicies(state BurnState, now time.Time) map[string]meterSaverPolicy {
	next := make(map[string]meterSaverPolicy)
	for _, provider := range []string{"claude", "codex"} {
		if _, human := cfg.Human[provider]; human {
			continue
		}
		decision := state.Providers[provider]
		previous := cfg.Meter[provider]
		switch {
		case !decision.Saver || !decision.SaverReset.After(now):
			continue
		case decision.Decision == "unknown":
			if previous.Source == meterSaverSource && previous.Until.After(now) {
				previous.Until = earliestSaverReset(previous.Until, decision.SaverReset)
				next[provider] = previous
			}
		default:
			// A cached measurement cannot slide the cap forward on every tick.
			until := earliestSaverReset(decision.SaverReset, decision.LastReadingAt.Add(24*time.Hour))
			if until.After(now) {
				next[provider] = meterSaverPolicy{Until: until, Mode: "saver", Source: meterSaverSource, Reason: "Quota meter: saver"}
			}
		}
	}
	return next
}

func (s *TaskService) planMeterSaver(ctx context.Context, tx pgx.Tx, q *db.Queries, ws pgtype.UUID,
	now time.Time, next map[string]meterSaverPolicy, withoutRoute map[string]int) error {
	modes := make(map[string]string, 2)
	for _, provider := range []string{"claude", "codex"} {
		if _, ok := next[provider]; ok {
			modes[provider] = "saver"
			withoutRoute[provider] = 0
			continue
		}
		var mode string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(active_provider_limit(settings->'provider_limits', $2, $3)->>'mode', '')
			FROM workspace WHERE id = $1`, ws, provider, now).Scan(&mode); err != nil {
			return err
		}
		modes[provider] = mode
	}
	plan, err := s.planProviderBrakeRoutes(ctx, q, ws, modes, false)
	if err != nil {
		return err
	}
	for _, impact := range plan.Impacts {
		if _, ok := next[impact.Provider]; ok {
			withoutRoute[impact.Provider]++
		}
	}
	for provider, policy := range next {
		policy.HoldAgents = plan.HoldAgents[provider]
		slices.Sort(policy.HoldAgents)
		next[provider] = policy
	}
	return nil
}
