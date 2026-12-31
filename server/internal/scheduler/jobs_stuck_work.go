package scheduler

import (
	"context"
	"time"
)

func StuckWorkDigestJob(check func(context.Context, time.Time) error) JobSpec {
	return JobSpec{
		Name: "stuck_work_digest", Scopes: StaticScopes(ScopeGlobal),
		RunTimeout: 2 * time.Minute, StaleTimeout: 3 * time.Minute, HeartbeatInterval: 10 * time.Second,
		AllowStaleReentry: true, MaxAttempts: 3, RetryBackoff: []time.Duration{time.Minute},
		PlansForScope: func(_ context.Context, _ Scope, now time.Time, latest LatestPlanInfo) ([]time.Time, error) {
			// 09:00 ICT is 02:00 UTC year-round. Catch up within the same ICT day.
			day := now.UTC().Add(7 * time.Hour).Truncate(24 * time.Hour)
			plan := day.Add(2 * time.Hour)
			if now.Before(plan) || (latest.Found && !latest.PlanTime.Before(plan) && !latest.RetryEligible(now)) {
				return nil, nil
			}
			return []time.Time{plan}, nil
		},
		Handler: func(ctx context.Context, in HandlerInput) (HandlerResult, error) {
			return HandlerResult{}, check(ctx, in.PlanTime)
		},
	}
}

func ScheduledAutopilotFailureJob(check func(context.Context) error) JobSpec {
	return JobSpec{
		Name: "scheduled_autopilot_failure", Cadence: 30 * time.Second, CatchUpMode: CatchUpLatestOnly, CatchUpWindow: time.Hour,
		RunTimeout: 20 * time.Second, StaleTimeout: 45 * time.Second, HeartbeatInterval: 10 * time.Second,
		AllowStaleReentry: true, MaxAttempts: 1, Scopes: StaticScopes(ScopeGlobal),
		Handler: func(ctx context.Context, _ HandlerInput) (HandlerResult, error) {
			return HandlerResult{}, check(ctx)
		},
	}
}
