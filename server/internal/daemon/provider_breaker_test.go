package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func at(clock string) time.Time {
	t, err := time.Parse("15:04:05", clock)
	if err != nil {
		panic(err)
	}
	return t
}

// One agent's runs through a recorded provider outage: start, attempt, ok.
var replayRuns = []struct {
	start   string
	attempt int
	ok      bool
}{
	{"10:33:12", 1, false}, {"10:40:51", 2, false}, {"10:41:52", 3, false}, {"10:42:52", 4, false},
	{"10:47:01", 1, false}, {"10:48:01", 2, false}, {"10:48:11", 1, false}, {"10:49:12", 2, false},
	{"10:54:30", 1, true}, {"10:59:21", 1, false}, {"11:00:21", 2, false}, {"11:13:01", 1, false},
	{"11:14:01", 2, false}, {"11:32:04", 1, false}, {"11:33:04", 2, false}, {"11:35:37", 1, true},
	{"11:39:40", 1, true}, {"11:51:00", 1, false}, {"11:52:00", 2, false}, {"11:52:30", 1, false},
	{"11:53:30", 2, false}, {"12:10:39", 1, false}, {"12:10:55", 1, false}, {"12:11:39", 2, false},
	{"12:11:55", 2, false}, {"12:26:19", 1, false}, {"12:27:20", 2, false}, {"14:49:18", 1, false},
	{"14:50:18", 2, false}, {"14:59:36", 1, false}, {"15:00:37", 2, false}, {"15:24:21", 1, false},
	{"15:30:27", 1, true},
}

// Replays the day against the breaker with one worker: each first attempt is a
// task arriving, a run takes a minute, the server retries a failure once, and a
// run meets what the next real run met.
func TestProviderBreakerReplaysOutage(t *testing.T) {
	answers := func(now time.Time) bool {
		for _, r := range replayRuns {
			if !at(r.start).Before(now) {
				return r.ok
			}
		}
		return true
	}
	var b providerBreaker
	var queue []int // attempt number of each queued task
	var failed, completed, lost, next int
	for now := at("10:33:00"); now.Before(at("16:30:00")); now = now.Add(time.Second) {
		for ; next < len(replayRuns) && !at(replayRuns[next].start).After(now); next++ {
			if replayRuns[next].attempt == 1 {
				queue = append(queue, 1)
			}
		}
		if len(queue) == 0 {
			continue
		}
		if n, restricted := b.allowance("codex/", now); restricted && n == 0 {
			continue
		}
		attempt := queue[0]
		queue = queue[1:]
		b.admit("codex/", "t")
		ok, end := answers(now), now.Add(time.Minute)
		now = end
		if ok {
			completed++
			b.succeeded("codex/")
		} else {
			failed++
			b.failed("codex/", "t", "no progress", end, time.Time{})
			if attempt < 2 {
				queue = append([]int{attempt + 1}, queue...)
			} else {
				lost++
			}
		}
		b.release("codex/", "t")
	}
	t.Logf("failed runs %d (29 as recorded), completed %d, tasks lost %d, still queued %d", failed, completed, lost, len(queue))
	if len(queue) != 0 || failed > 17 {
		t.Fatalf("failed=%d queued=%d, want at most 17 failed runs and a drained queue", failed, len(queue))
	}
}

func TestProviderBreakerThresholdOnReplay(t *testing.T) {
	// The first four recorded failures, by end time.
	ends := []string{"10:40:21", "10:41:52", "10:42:52", "10:43:53"}
	var b providerBreaker
	for i, end := range ends {
		if opened := b.failed("codex/", "t", "x", at(end), time.Time{}); opened != (i == 2) {
			t.Fatalf("failure %d at %s: opened=%v, want open on the third", i+1, end, opened)
		}
	}
	// A two-minute window would have missed both of the first two triples.
	for i := 0; i+2 < len(ends); i++ {
		if d := at(ends[i+2]).Sub(at(ends[i])); d <= 2*time.Minute {
			t.Fatalf("failures %d-%d span %s", i+1, i+3, d)
		}
	}
}

func TestProviderBreakerProbeAndDrain(t *testing.T) {
	var b providerBreaker
	now := at("10:00:00")
	for range breakerThreshold {
		b.failed("codex/", "old", "x", now, time.Time{})
	}
	want := func(when time.Time, n int, restricted bool) {
		t.Helper()
		if gotN, got := b.allowance("codex/", when); gotN != n || got != restricted {
			t.Fatalf("allowance = %d, %v; want %d, %v", gotN, got, n, restricted)
		}
	}
	want(now, 0, true)
	if _, restricted := b.allowance("claude/", now); restricted {
		t.Fatal("another provider is held")
	}

	// Exactly one probe; failure doubles the wait.
	now = now.Add(breakerFirstWait)
	want(now, 1, true)
	b.admit("codex/", "p1")
	want(now, 0, true)
	b.failed("codex/", "old", "x", now, time.Time{}) // a late run changes nothing
	b.failed("codex/", "p1", "x", now, time.Time{})
	b.release("codex/", "p1")
	want(now.Add(breakerFirstWait), 0, true)

	// A probe with no verdict hands over to the next task.
	now = now.Add(2 * breakerFirstWait)
	b.admit("codex/", "p2")
	b.release("codex/", "p2")
	want(now, 1, true)

	// Success drains 1, 2, 4, then without limit.
	b.admit("codex/", "p3")
	b.succeeded("codex/")
	b.release("codex/", "p3")
	for _, n := range []int{1, 2, 4} {
		want(now, n, true)
		b.succeeded("codex/")
	}
	want(now, 0, false)

	// A known reset time replaces the delay.
	reset := now.Add(3 * time.Hour)
	for range breakerThreshold {
		b.failed("codex/", "old", "x", now, reset)
	}
	want(reset.Add(-time.Second), 0, true)
	want(reset, 1, true)
}

func TestProviderBreakerCountsOnlyProviderFailures(t *testing.T) {
	d := &Daemon{logger: slog.Default()}
	d.runtimeIndex = map[string]Runtime{"rt": {ID: "rt", Provider: "codex"}}
	task := Task{ID: "t", RuntimeID: "rt"}
	observe := func(reason, msg string) {
		for range breakerThreshold {
			d.observeProviderOutcome(task, false, reason, msg)
		}
	}
	observe(taskfailure.ReasonAgentUnknown.String(), "tests failed")
	observe("codex_semantic_inactivity", agent.CodexSemanticInactivityMarker+" after 10m")
	if held := d.breaker.held(); len(held) != 0 {
		t.Fatalf("task failures opened the breaker: %v", held)
	}
	observe("codex_semantic_inactivity", agent.CodexFirstTurnNoProgressMarker+" after 1m0s")
	if held := d.breaker.held(); len(held) != 1 || !strings.HasPrefix(held[0], "codex: provider failing (no progress after turn start)") {
		t.Fatalf("held = %v", held)
	}
}

// A held provider is left out of the claim; a task that fallback moves to another
// provider's runtime is claimed, and the held one gets exactly one probe.
func TestClaimUnheldSkipsHeldProviders(t *testing.T) {
	var mu sync.Mutex
	var claims []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			IDs []string `json:"runtime_ids"`
			Max int      `json:"max_tasks"`
		}
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		slices.Sort(body.IDs)
		claims = append(claims, strings.Join(body.IDs, ",")+" x"+string(rune('0'+body.Max)))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[]}`))
	}))
	defer srv.Close()
	d := New(Config{ServerBaseURL: srv.URL}, slog.New(slog.NewTextHandler(noopWriter{}, nil)))
	d.runtimeIndex["a"] = Runtime{ID: "a", Provider: "codex"}
	d.runtimeIndex["b"] = Runtime{ID: "b", Provider: "codex"}
	d.runtimeIndex["c"] = Runtime{ID: "c", Provider: "claude"}
	claim := func(want ...string) {
		t.Helper()
		claims = nil
		if _, err := d.claimUnheld(context.Background(), []string{"a", "b", "c"}, 4, nil); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(claims, want) {
			t.Fatalf("claims = %q, want %q", claims, want)
		}
	}
	claim("a,b,c x4")
	for range breakerThreshold {
		d.breaker.failed("codex/", "old", "x", time.Now(), time.Time{})
	}
	claim("c x4")
	d.breaker.scopes["codex/"].nextProbe = time.Now()
	claim("c x4", "a,b x1")
}
