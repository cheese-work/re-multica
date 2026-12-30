package scheduler

import (
	"context"
	"time"
)

// CacheAlarmJob evaluates the completed hour after terminal usage arrives.
func CacheAlarmJob(run func(ctx context.Context, at time.Time) (int, error)) JobSpec {
	return hourlyUsageCheck("runtime_prompt_cache_alarm", run)
}

func DifficultyModelCheckJob(run func(ctx context.Context, at time.Time) (int, error)) JobSpec {
	return hourlyUsageCheck("difficulty_model_check", run)
}

func hourlyUsageCheck(name string, run func(context.Context, time.Time) (int, error)) JobSpec {
	return JobSpec{
		Name: name, Cadence: time.Hour, ScheduleDelay: time.Minute,
		CatchUpMode: CatchUpEveryPlan, CatchUpWindow: 48 * time.Hour, MaxPlansPerTick: 4,
		RunTimeout: 5 * time.Minute, StaleTimeout: 6 * time.Minute, HeartbeatInterval: 30 * time.Second,
		AllowStaleReentry: true, MaxAttempts: 3, RetryBackoff: []time.Duration{5 * time.Minute, 30 * time.Minute},
		Scopes: StaticScopes(ScopeGlobal),
		Handler: func(ctx context.Context, in HandlerInput) (HandlerResult, error) {
			reported, err := run(ctx, in.PlanTime.UTC())
			return HandlerResult{RowsAffected: int64(reported)}, err
		},
	}
}
