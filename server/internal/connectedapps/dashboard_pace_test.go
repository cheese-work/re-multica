package connectedapps

import (
	"testing"
	"time"
)

func TestDashboardPaceWindow(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	row := Row{"account_id": int64(12), "window": "5h", "used_percent": 30.0}
	for _, example := range []struct {
		name      string
		remaining time.Duration
		known     bool
	}{
		{name: "half elapsed", remaining: 150 * time.Minute, known: true},
		{name: "just resets", remaining: 5 * time.Hour},
		{name: "expired", remaining: -time.Minute},
	} {
		t.Run(example.name, func(t *testing.T) {
			row["resets_at"] = now.Add(example.remaining).Format(time.RFC3339)
			points := sub2apiQuotaPoints(row, now)
			if len(points) != 2 || points[1].Metric != "sub2api_quota_pace_5h" {
				t.Fatalf("missing pace point: %+v", points)
			}
			value := points[1].Value
			if !example.known && value != nil || example.known && (value == nil || *value != 0.6) {
				t.Fatalf("incorrect pace: %+v", points[1])
			}
		})
	}
}
