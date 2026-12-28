package scheduler

import (
	"context"
	"testing"
	"time"
)

func TestCacheAlarmJobChecksEachCompletedHour(t *testing.T) {
	var got time.Time
	job := CacheAlarmJob(func(_ context.Context, day time.Time) (int, error) {
		got = day
		return 2, nil
	})
	if err := job.validate(); err != nil {
		t.Fatal(err)
	}
	result, err := job.Handler(context.Background(), HandlerInput{PlanTime: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)})
	if err != nil || result.RowsAffected != 2 || got != time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC) || job.Cadence != time.Hour {
		t.Fatalf("day = %s, rows = %d, err = %v", got.Format(time.DateOnly), result.RowsAffected, err)
	}
}
