package scheduler

import (
	"context"
	"time"
)

// StoppedIssueCheckJob runs the stopped-issue check (RC-494). It reads only
// workspaces that turned it on; one replica runs each bucket.
func StoppedIssueCheckJob(check func(context.Context) (int, error)) JobSpec {
	return JobSpec{
		Name: "stopped_issue_check", Cadence: 5 * time.Minute, CatchUpMode: CatchUpLatestOnly, CatchUpWindow: time.Hour,
		RunTimeout: 2 * time.Minute, StaleTimeout: 3 * time.Minute, HeartbeatInterval: 10 * time.Second,
		AllowStaleReentry: true, MaxAttempts: 1, Scopes: StaticScopes(ScopeGlobal),
		Handler: func(ctx context.Context, _ HandlerInput) (HandlerResult, error) {
			woken, err := check(ctx)
			return HandlerResult{RowsAffected: int64(woken)}, err
		},
	}
}
