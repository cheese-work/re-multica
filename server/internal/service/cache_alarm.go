package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// CheckRuntimeCache notifies workspace managers and records the previous
// ICT day's list-price spend on large low-cache runs. Admission reads the same
// streak in SQL, so concurrent runs can trigger the hold between hourly checks.
func (s *TaskService) CheckRuntimeCache(ctx context.Context, at time.Time) (int, error) {
	stamp := pgtype.Timestamptz{Time: at, Valid: true}
	alarms, err := s.Queries.ListRuntimeCacheAlarms(ctx, stamp)
	if err != nil {
		return 0, err
	}
	for _, alarm := range alarms {
		slog.Warn("runtime prompt cache low", "runtime_id", util.UUIDToString(alarm.ID), "provider", alarm.Provider)
		for _, streak := range alarm.Streaks {
			noticeErr := s.noticeRuntimeManagers(ctx, alarm.WorkspaceID, pgtype.UUID{}, "agent_cache_alarm", "cache_alarm_streak",
				"cache-streak:"+util.UUIDToString(streak), alarm.Name+" is missing the prompt cache",
				"Three large "+alarm.Provider+" runs in a row read less than 70% of input from cache. Check this runtime's provider route.")
			err = errors.Join(err, noticeErr)
		}
	}
	local := at.In(time.FixedZone("ICT", 7*60*60))
	if local.Hour() == 0 {
		err = errors.Join(err, s.recordRuntimeCacheCost(ctx, local))
	}
	return len(alarms), errors.Join(err, s.Queries.StartRuntimeCacheObservation(ctx, pgtype.Timestamptz{Time: s.now(), Valid: true}))
}

func (s *TaskService) recordRuntimeCacheCost(ctx context.Context, midnight time.Time) error {
	day := midnight.AddDate(0, 0, -1)
	rows, err := s.Queries.ListRuntimeCacheAlarmCostUsage(ctx, db.ListRuntimeCacheAlarmCostUsageParams{
		Since: pgtype.Timestamptz{Time: day, Valid: true}, UntilAt: pgtype.Timestamptz{Time: midnight, Valid: true},
	})
	if err != nil {
		return err
	}
	type key struct{ workspace, runtime pgtype.UUID }
	costs := make(map[key]pgtype.Float8)
	for _, row := range rows {
		k := key{row.WorkspaceID, row.RuntimeID}
		cost, seen := costs[k]
		price, priced := metrics.PriceForRuntimeModel(row.Provider, row.Model)
		cost.Valid = (!seen || cost.Valid) && (priced || row.Model == "")
		cost.Float64 += (float64(row.InputTokens)*price.InputPerM + float64(row.OutputTokens)*price.OutputPerM +
			float64(row.CacheReadTokens)*price.CacheReadPerM + float64(row.CacheWriteTokens)*price.CacheWritePerM) / 1e6
		costs[k] = cost
	}
	for k, cost := range costs {
		err := s.Queries.UpsertMetricPoint(ctx, db.UpsertMetricPointParams{
			WorkspaceID: k.workspace, Metric: "runtime_cache_low_hit_usd", ScopeType: "runtime",
			ScopeID: util.UUIDToString(k.runtime), Value: cost, Source: "cache-alarm",
			At: pgtype.Date{Time: time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC), Valid: true},
		})
		if err != nil {
			return err
		}
	}
	return nil
}
