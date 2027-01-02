package scheduler

import (
	"context"
	"time"
)

func CommentCodeVerificationJob(run func(context.Context) (int, error)) JobSpec {
	return JobSpec{
		Name:              "comment_code_verification",
		Cadence:           time.Minute,
		CatchUpMode:       CatchUpLatestOnly,
		CatchUpWindow:     time.Hour,
		RunTimeout:        time.Minute,
		StaleTimeout:      2 * time.Minute,
		HeartbeatInterval: 20 * time.Second,
		AllowStaleReentry: true,
		MaxAttempts:       1,
		Scopes:            StaticScopes(ScopeGlobal),
		Handler: func(ctx context.Context, _ HandlerInput) (HandlerResult, error) {
			processed, err := run(ctx)
			return HandlerResult{RowsAffected: int64(processed)}, err
		},
	}
}
