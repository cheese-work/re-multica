package ghsnapshot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type rateWindow struct {
	remaining int
	limit     int
	reset     time.Time
	observed  time.Time
}

func floorFromEnv() *int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("GITHUB_API_HEADROOM_FLOOR")))
	if err != nil || n < 0 {
		return nil
	}
	return &n
}

func (c *Client) floorFor(limit int) int {
	if c.floorOverride != nil {
		return *c.floorOverride
	}
	return max(500, limit/10)
}

func (c *Client) observeRate(id int64, graphql bool, h http.Header) {
	resource := "core"
	if graphql {
		resource = "graphql"
	}
	if reported := h.Get("X-RateLimit-Resource"); reported != "" && reported != resource {
		return
	}
	remaining, remErr := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	reset, resetErr := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	window := rateWindow{remaining: remaining, reset: time.Unix(reset, 0)}
	if remErr != nil || remaining < 0 || resetErr != nil || !window.reset.After(c.now()) {
		return
	}
	window.limit, _ = strconv.Atoi(h.Get("X-RateLimit-Limit"))
	c.recordRate(id, graphql, window)
}

func (c *Client) recordRate(id int64, graphql bool, window rateWindow) {
	window.observed = c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	rates := &c.rates
	if graphql {
		rates = &c.graphqlRates
	}
	prev := (*rates)[id]
	if window.reset.Before(prev.reset) {
		return
	}
	if window.reset.Equal(prev.reset) {
		// Concurrent responses can arrive out of order.
		window.remaining = min(window.remaining, prev.remaining)
	}
	if window.limit <= 0 {
		window.limit = prev.limit
	}
	if *rates == nil {
		*rates = make(map[int64]rateWindow)
	}
	(*rates)[id] = window
}

// Sweeps use twice the normal floor to leave room for targeted reads.
func (c *Client) readPause(id int64, multiplier int) time.Duration {
	if c == nil {
		return 0
	}
	return c.bucketPause(id, false, multiplier)
}

func (c *Client) bucketPause(id int64, graphql bool, multiplier int) time.Duration {
	c.mu.Lock()
	window := c.rates[id]
	if graphql {
		window = c.graphqlRates[id]
	}
	c.mu.Unlock()
	floor := c.floorFor(window.limit)
	left := window.reset.Sub(c.now())
	if left <= 0 || floor == 0 || window.remaining/floor >= multiplier {
		return 0
	}
	return min(max(left, time.Second), 5*time.Minute)
}

const (
	maxReadCacheEntries = 1024
	maxReadCacheBytes   = 64 << 20
)

type cachedRead struct {
	body      json.RawMessage
	etag      string
	validated time.Time
}

type readCache struct {
	singleflight.Group
	mu      sync.Mutex
	entries map[string]cachedRead
	bytes   int
}

func (r *readCache) get(key string) cachedRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.entries[key]
}

func (r *readCache) store(key string, entry cachedRead) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bytes -= len(r.entries[key].body)
	if entry.etag == "" {
		delete(r.entries, key)
		return
	}
	if r.entries == nil {
		r.entries = make(map[string]cachedRead)
	}
	r.entries[key] = entry
	r.bytes += len(entry.body)
	for len(r.entries) > maxReadCacheEntries || r.bytes > maxReadCacheBytes {
		oldestKey := key
		for k, candidate := range r.entries {
			if candidate.validated.Before(r.entries[oldestKey].validated) {
				oldestKey = k
			}
		}
		r.bytes -= len(r.entries[oldestKey].body)
		delete(r.entries, oldestKey)
	}
}

func (c *Client) sharedRead(ctx context.Context, id int64, path string) (json.RawMessage, error) {
	key := strconv.FormatInt(id, 10) + "|" + path
	for attempt := 0; ; attempt++ {
		led := false
		result, err, _ := c.reads.Do(key, func() (any, error) {
			led = true
			if wait := c.readPause(id, 1); wait > 0 {
				c.countCaller(id, http.MethodGet, path, CallerStat{Shed: 1})
				return nil, &RateLimitError{RetryAfter: wait, Shed: true}
			}
			fresh, err := c.restDo(ctx, id, http.MethodGet, path, nil, c.reads.get(key))
			if err == nil {
				c.reads.store(key, fresh)
			}
			return fresh, err
		})
		if !led {
			c.countCaller(id, http.MethodGet, path, CallerStat{Deduped: 1})
		}
		// A canceled leader must not fail a follower with an active context.
		if !led && attempt == 0 && ctx.Err() == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return result.(cachedRead).body, nil
	}
}
