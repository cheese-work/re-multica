package scheduler

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func RuntimeHostSamplePruneJob(pool *pgxpool.Pool) JobSpec {
	return JobSpec{
		Name: "prune_runtime_host_samples", Cadence: time.Hour,
		RunTimeout: time.Minute, StaleTimeout: 2 * time.Minute,
		HeartbeatInterval: 30 * time.Second, MaxAttempts: 1,
		CatchUpMode: CatchUpLatestOnly, CatchUpWindow: 24 * time.Hour,
		Scopes: StaticScopes(ScopeGlobal),
		Handler: func(ctx context.Context, in HandlerInput) (HandlerResult, error) {
			result, err := pool.Exec(ctx, `DELETE FROM runtime_host_sample
				WHERE bucket < CASE WHEN coarse THEN $1::timestamptz ELSE $2::timestamptz END`,
				in.PlanTime.Add(-7*24*time.Hour), in.PlanTime.Add(-2*time.Hour))
			return HandlerResult{RowsAffected: result.RowsAffected()}, err
		},
	}
}
