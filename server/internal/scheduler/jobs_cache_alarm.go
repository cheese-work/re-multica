package scheduler

import (
	"context"
	"time"
)

// CacheAlarmJob runs the daily prompt-cache alarm (RC-703). The 00:00 UTC plan
// becomes due at 01:00 UTC (08:00 in Vietnam) and judges the day before, long
// after its last usage was rolled up. run is safe to repeat.
func CacheAlarmJob(run func(ctx context.Context, day time.Time) (int, error)) JobSpec {
	return JobSpec{
		Name: "prompt_cache_alarm", Cadence: 24 * time.Hour, ScheduleDelay: time.Hour,
		CatchUpMode: CatchUpLatestOnly, CatchUpWindow: 48 * time.Hour,
		RunTimeout: 5 * time.Minute, StaleTimeout: 6 * time.Minute, HeartbeatInterval: 30 * time.Second,
		AllowStaleReentry: true, MaxAttempts: 3, RetryBackoff: []time.Duration{5 * time.Minute, 30 * time.Minute},
		Scopes: StaticScopes(ScopeGlobal),
		Handler: func(ctx context.Context, in HandlerInput) (HandlerResult, error) {
			reported, err := run(ctx, in.PlanTime.UTC().AddDate(0, 0, -1))
			return HandlerResult{RowsAffected: int64(reported)}, err
		},
	}
}
