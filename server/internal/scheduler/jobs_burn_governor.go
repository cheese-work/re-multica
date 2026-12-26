package scheduler

import (
	"context"
	"time"
)

// BurnGovernorJob records the burn governor's decision every 15 minutes. It
// reads stored quota only, so it spends no model tokens.
func BurnGovernorJob(tick func(context.Context, time.Time) error) JobSpec {
	return JobSpec{
		Name: "burn_governor", Cadence: 15 * time.Minute, CatchUpMode: CatchUpLatestOnly, CatchUpWindow: 15 * time.Minute,
		RunTimeout: 2 * time.Minute, StaleTimeout: 3 * time.Minute, HeartbeatInterval: 30 * time.Second,
		AllowStaleReentry: true, MaxAttempts: 1, Scopes: StaticScopes(ScopeGlobal),
		Handler: func(ctx context.Context, in HandlerInput) (HandlerResult, error) {
			return HandlerResult{}, tick(ctx, in.PlanTime)
		},
	}
}
