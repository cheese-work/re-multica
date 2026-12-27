package runpreset

import (
	"math"
	"slices"
	"time"
)

// Candidate is an already authorized, usable entry in runtime_order.
type Candidate struct{ Runtime, Lab, Model string }

// Surplus ranks complete real readings by the smaller remaining quota window.
// Each account must have both windows; the least available account limits its
// lab. Stable ties preserve runtime_order. Missing evidence preserves order.
// authors is nil for non-review work; an unknown author prevents a proposal.
func Surplus(entries []Candidate, rows []map[string]any, authors []string, resumed bool, now time.Time) (Candidate, string) {
	if len(entries) == 0 {
		return Candidate{}, "no_candidate"
	}
	first := entries[0]
	if resumed {
		return first, "session_affinity"
	}
	for _, lab := range authors {
		if lab == "" {
			return first, "author_unknown"
		}
	}
	eligible := []Candidate{}
	for _, e := range entries {
		if e.Lab != "" && !slices.Contains(authors, e.Lab) {
			eligible = append(eligible, e)
		}
	}
	if len(eligible) == 0 {
		return first, "no_independent_lab"
	}
	type account struct {
		lab     string
		windows map[string]float64
	}
	accounts := map[int64]*account{}
	for _, row := range rows {
		id, ok := row["account_id"].(int64)
		if !ok {
			continue
		}
		lab, _ := row["platform"].(string)
		window, _ := row["window"].(string)
		if window != "5h" && window != "7d" {
			continue
		}
		a := accounts[id]
		if a == nil {
			a = &account{lab, map[string]float64{}}
			accounts[id] = a
		}
		used, known := row["used_percent"].(float64)
		observed, _ := row["observed_at"].(string)
		at, err := time.Parse(time.RFC3339, observed)
		reset, _ := row["resets_at"].(string)
		end, rerr := time.Parse(time.RFC3339, reset)
		estimated, _ := row["estimated"].(bool)
		blocked, _ := row["traffic_unavailable"].(bool)
		value := -1.0
		if known && !math.IsNaN(used) && used >= 0 && used <= 100 && err == nil && rerr == nil && !at.After(now) && now.Sub(at) <= time.Hour && end.After(now) && !estimated && !blocked && a.lab == lab {
			value = 100 - used
		}
		if old, duplicate := a.windows[window]; duplicate {
			value = min(value, old)
		}
		a.windows[window] = value
	}
	best, score := eligible[0], -1.0
	for _, e := range eligible {
		remaining, found := 100.0, false
		for _, a := range accounts {
			if a.lab == e.Lab {
				five, f := a.windows["5h"]
				week, w := a.windows["7d"]
				if !f || !w || five < 0 || week < 0 {
					return eligible[0], "quota_unknown"
				}
				remaining, found = min(remaining, five, week), true
			}
		}
		if !found {
			return eligible[0], "quota_unknown"
		}
		if remaining > score {
			best, score = e, remaining
		}
	}
	return best, "surplus"
}
