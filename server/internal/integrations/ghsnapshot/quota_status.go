package ghsnapshot

import (
	"cmp"
	"context"
	"slices"
	"strconv"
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
	Admitted    int64  `json:"admitted,omitempty"`
}

func (s *CallerStat) add(v CallerStat) {
	s.Network += v.Network
	s.NotModified += v.NotModified
	s.Deduped += v.Deduped
	s.Shed += v.Shed
	s.Admitted += v.Admitted
}

func callerClass(path string) string {
	if path == "/graphql" {
		return "graphql"
	}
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
	c.countQuotaCaller(id, method+" "+callerClass(path), delta)
}

func (c *Client) countQuotaCaller(id int64, class string, delta CallerStat) {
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
func (c *Client) QuotaStatus(ctx context.Context, ids []int64) (core, graphql map[int64]RateStatus, callers []CallerStat) {
	core = make(map[int64]RateStatus, len(ids))
	graphql = make(map[int64]RateStatus, len(ids))
	callers = []CallerStat{}
	if !c.Enabled() {
		return core, graphql, callers
	}
	for _, id := range ids {
		if ctx.Err() == nil {
			c.refreshQuota(ctx, id)
		}
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	totals := make(map[string]CallerStat)
	for _, id := range ids {
		for _, bucket := range []struct {
			source map[int64]rateWindow
			output map[int64]RateStatus
		}{
			{c.rates, core}, {c.graphqlRates, graphql},
		} {
			if w, ok := bucket.source[id]; ok {
				floor := c.floorFor(w.limit)
				bucket.output[id] = RateStatus{w.remaining, w.limit, w.reset, w.observed, floor, now.Before(w.reset) && w.remaining < floor}
			}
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
		if n := cmp.Compare(b.Network+b.Admitted+b.Shed, a.Network+a.Admitted+a.Shed); n != 0 {
			return n
		}
		return cmp.Compare(a.Class, b.Class)
	})
	return core, graphql, callers
}

func (c *Client) refreshQuota(ctx context.Context, id int64) {
	result := c.probeFlight.DoChan(strconv.FormatInt(id, 10), func() (any, error) {
		if c.claimQuotaProbe(id) {
			c.probeQuota(ctx, id)
		}
		return nil, nil
	})
	select {
	case <-result:
	case <-ctx.Done():
	}
}

// AdmitProxyRead checks both shared budgets for a gh command that can use either API.
func (c *Client) AdmitProxyRead(ctx context.Context, id int64, bucket string) time.Duration {
	if !c.Enabled() {
		return 0
	}
	if c.floorFor(0) != 0 {
		c.refreshQuota(ctx, id)
	}
	var wait time.Duration
	if bucket != "graphql" {
		wait = c.bucketPause(id, false, 1)
	}
	if bucket != "core" {
		wait = max(wait, c.bucketPause(id, true, 1))
	}
	if wait > 0 {
		c.countQuotaCaller(id, "gh read "+bucket, CallerStat{Shed: 1})
	} else {
		c.countQuotaCaller(id, "gh read "+bucket, CallerStat{Admitted: 1})
	}
	return wait
}

func (c *Client) CountRepoGrant(id int64) {
	if c.Enabled() {
		c.countQuotaCaller(id, "broker repo grant", CallerStat{Network: 1})
	}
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
	type resource struct {
		Limit, Remaining int
		Reset            int64
	}
	var response struct {
		Resources struct{ Core, GraphQL resource }
	}
	if err := c.GetFreshJSON(ctx, id, "/rate_limit", &response); err != nil {
		return
	}
	for i, quota := range []resource{response.Resources.Core, response.Resources.GraphQL} {
		reset := time.Unix(quota.Reset, 0)
		if quota.Limit > 0 && quota.Remaining >= 0 && quota.Remaining <= quota.Limit && reset.After(c.now()) {
			c.recordRate(id, i == 1, rateWindow{remaining: quota.Remaining, limit: quota.Limit, reset: reset})
		}
	}
}
