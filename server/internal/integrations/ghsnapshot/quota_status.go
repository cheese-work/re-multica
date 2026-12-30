package ghsnapshot

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
)

type RateStatus struct {
	Remaining  int       `json:"remaining"`
	Limit      int       `json:"limit"`
	ResetAt    time.Time `json:"reset_at"`
	ObservedAt time.Time `json:"observed_at"`
	Floor      int       `json:"floor"`
	Throttled  bool      `json:"throttled"`
}

type CallerStat struct {
	Class       string `json:"class"`
	Network     int64  `json:"network"`
	NotModified int64  `json:"not_modified"`
	Deduped     int64  `json:"deduped"`
	Shed        int64  `json:"shed"`
}

func (s *CallerStat) add(v CallerStat) {
	s.Network += v.Network
	s.NotModified += v.NotModified
	s.Deduped += v.Deduped
	s.Shed += v.Shed
}

func callerClass(path string) string {
	parts := strings.Split(strings.SplitN(strings.TrimPrefix(path, "/"), "?", 2)[0], "/")
	if len(parts) > 3 && parts[0] == "repos" {
		switch parts[3] {
		case "pulls", "contents", "compare", "statuses", "check-suites", "actions":
			return parts[3]
		case "commits":
			if len(parts) > 5 && parts[5] == "check-runs" {
				return "check-runs"
			}
			return "commits"
		}
	}
	return "other"
}

func (c *Client) countCaller(id int64, method, path string, delta CallerStat) {
	class := method + " " + callerClass(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.callers == nil {
		c.callers = make(map[int64]map[string]CallerStat)
	}
	if c.callers[id] == nil {
		c.callers[id] = make(map[string]CallerStat)
	}
	total := c.callers[id][class]
	total.Class = class
	total.add(delta)
	c.callers[id][class] = total
}

// QuotaStatus refreshes the core window when due and reports the last known
// observation together with counters for the supplied installations.
func (c *Client) QuotaStatus(ctx context.Context, ids []int64) (map[int64]RateStatus, []CallerStat) {
	windows := make(map[int64]RateStatus, len(ids))
	callers := []CallerStat{}
	if !c.Enabled() {
		return windows, callers
	}
	for _, id := range ids {
		if ctx.Err() == nil && c.claimQuotaProbe(id) {
			c.probeQuota(ctx, id)
		}
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	totals := make(map[string]CallerStat)
	for _, id := range ids {
		if w, ok := c.rates[id]; ok {
			floor := c.floorFor(w.limit)
			windows[id] = RateStatus{w.remaining, w.limit, w.reset, w.observed, floor, now.Before(w.reset) && w.remaining < floor}
		}
		for class, row := range c.callers[id] {
			total := totals[class]
			total.Class = class
			total.add(row)
			totals[class] = total
		}
	}
	for _, total := range totals {
		callers = append(callers, total)
	}
	slices.SortFunc(callers, func(a, b CallerStat) int {
		if n := cmp.Compare(b.Network, a.Network); n != 0 {
			return n
		}
		return cmp.Compare(a.Class, b.Class)
	})
	return windows, callers
}

func (c *Client) claimQuotaProbe(id int64) bool {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.quotaProbes[id]) < 30*time.Second {
		return false
	}
	if c.quotaProbes == nil {
		c.quotaProbes = make(map[int64]time.Time)
	}
	c.quotaProbes[id] = now
	return true
}

func (c *Client) probeQuota(ctx context.Context, id int64) {
	var response struct {
		Resources struct {
			Core struct {
				Limit, Remaining int
				Reset            int64
			}
		}
	}
	if err := c.GetFreshJSON(ctx, id, "/rate_limit", &response); err == nil {
		core := response.Resources.Core
		reset := time.Unix(core.Reset, 0)
		if core.Limit > 0 && core.Remaining >= 0 && core.Remaining <= core.Limit && reset.After(c.now()) {
			c.recordRate(id, rateWindow{remaining: core.Remaining, limit: core.Limit, reset: reset})
		}
	}
}
