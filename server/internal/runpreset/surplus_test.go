package runpreset

import (
	"testing"
	"time"
)

func TestSurplusDecision(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	entries := []Candidate{{Runtime: "a", Lab: "openai"}, {Runtime: "b", Lab: "anthropic"}}
	rows := []map[string]any{}
	for i, lab := range []string{"openai", "anthropic"} {
		for _, window := range []string{"5h", "7d"} {
			rows = append(rows, map[string]any{"account_id": int64(i + 1), "platform": lab, "window": window, "used_percent": float64(80 - i*60), "observed_at": now.Format(time.RFC3339), "resets_at": now.Add(time.Hour).Format(time.RFC3339)})
		}
	}
	for _, tc := range []struct {
		name         string
		rows         []map[string]any
		authors      []string
		resumed      bool
		want, reason string
	}{
		{"surplus", rows, nil, false, "b", "surplus"},
		{"missing", rows[1:], nil, false, "a", "quota_unknown"},
		{"author flipped", rows, []string{"anthropic"}, false, "a", "surplus"},
		{"unknown author", rows, []string{""}, false, "a", "author_unknown"},
		{"resumed", rows, nil, true, "a", "session_affinity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, why := Surplus(entries, tc.rows, tc.authors, tc.resumed, now)
			if got.Runtime != tc.want || why != tc.reason {
				t.Fatalf("%+v %s", got, why)
			}
		})
	}
	for _, key := range []string{"observed_at", "resets_at", "used_percent", "estimated"} {
		copyRows := make([]map[string]any, len(rows))
		copy(copyRows, rows)
		bad := map[string]any{}
		for k, v := range rows[0] {
			bad[k] = v
		}
		copyRows[0] = bad
		switch key {
		case "observed_at":
			bad[key] = now.Add(-2 * time.Hour).Format(time.RFC3339)
		case "resets_at":
			bad[key] = now.Add(-time.Second).Format(time.RFC3339)
		case "used_percent":
			bad[key] = 101.0
		case "estimated":
			bad[key] = true
		}
		got, why := Surplus(entries, copyRows, nil, false, now)
		if got.Runtime != "a" || why != "quota_unknown" {
			t.Errorf("%s: %+v %s", key, got, why)
		}
	}
}
