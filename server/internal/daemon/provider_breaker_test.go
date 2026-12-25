package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func at(clock string) time.Time {
	t, err := time.Parse(time.DateTime, "2000-01-01 "+clock)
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

// Replays the day with one worker: each first attempt is a task arriving, a run
// takes a minute, the server retries a failure once, and a run or probe meets
// what the next real run met. turnProbe picks the daemon probe over task probes.
func replayOutage(turnProbe bool) (failed, completed, lost, probes, queued int, afterRecovery time.Duration) {
	answers := func(now time.Time) bool {
		for _, r := range replayRuns {
			if !at(r.start).Before(now) {
				return r.ok
			}
		}
		return true
	}
	var b providerBreaker
	probeErr := errors.New("no reply")
	if turnProbe {
		b.setTurnProbe("codex/", func(context.Context) (int64, error) { return 0, nil })
	}
	var queue []int // attempt number of each queued task
	var next int
	recovered := at("15:24:22") // just after the last failed run started
	for now := at("10:33:00"); now.Before(at("16:30:00")); now = now.Add(time.Second) {
		for ; next < len(replayRuns) && !at(replayRuns[next].start).After(now); next++ {
			if replayRuns[next].attempt == 1 {
				queue = append(queue, 1)
			}
		}
		if len(queue) == 0 {
			continue
		}
		if _, due := b.startProbe("codex/", now); due {
			probes++
			if answers(now) {
				now = now.Add(10 * time.Second)
				b.finishProbe("codex/", nil, now)
			} else {
				now = now.Add(time.Minute)
				b.finishProbe("codex/", probeErr, now)
			}
			continue
		}
		if n, restricted := b.allowance("codex/", now); restricted && n == 0 {
			continue
		}
		attempt := queue[0]
		queue = queue[1:]
		b.admit("codex/", "t")
		if afterRecovery == 0 && !now.Before(recovered) {
			afterRecovery = now.Sub(recovered)
		}
		ok := answers(now)
		now = now.Add(time.Minute)
		if ok {
			completed++
			b.succeeded("codex/", "t")
		} else {
			failed++
			b.failed("codex/", "t", "no progress", now, time.Time{})
			if attempt < 2 {
				queue = append([]int{attempt + 1}, queue...)
			} else {
				lost++
			}
		}
		b.release("codex/", "t")
	}
	return failed, completed, lost, probes, len(queue), afterRecovery
}

func TestProviderBreakerReplaysOutage(t *testing.T) {
	for _, turnProbe := range []bool{false, true} {
		failed, completed, lost, probes, queued, after := replayOutage(turnProbe)
		t.Logf("daemon probe %v: failed runs %d (29 recorded), completed %d, tasks lost %d, probes %d, first task %s after recovery",
			turnProbe, failed, completed, lost, probes, after)
		if queued != 0 {
			t.Fatalf("daemon probe %v: %d tasks never drained", turnProbe, queued)
		}
		if turnProbe && (failed != 12 || lost != 5 || probes != 20 || after != 436*time.Second) {
			t.Fatalf("failed=%d lost=%d probes=%d after=%s, want 12, 5, 20 and 7m16s", failed, lost, probes, after)
		}
	}
}

// With a daemon probe no task is claimed while held, the probe needs a queued
// task, and one real task goes first after it succeeds.
func TestTurnProbeHoldsTasksAndDrains(t *testing.T) {
	var queued atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if queued.Load() {
			_, _ = w.Write([]byte(`[{"status":"queued"}]`))
			return
		}
		_, _ = w.Write([]byte(`[{"status":"dispatched"}]`))
	}))
	defer srv.Close()
	d := New(Config{ServerBaseURL: srv.URL}, slog.New(slog.NewTextHandler(noopWriter{}, nil)))
	var probes atomic.Int64
	d.breaker.setTurnProbe("codex/", func(context.Context) (int64, error) { probes.Add(1); return 1, nil })
	for range breakerThreshold {
		d.breaker.failed("codex/", "old", "x", time.Now().Add(-time.Hour), time.Time{})
	}
	probe := func() {
		d.maybeProbe(context.Background(), "codex/", []string{"a"})
		deadline := time.Now().Add(10 * time.Second)
		for {
			d.breaker.mu.Lock()
			running := d.breaker.scopes["codex/"].probing
			d.breaker.mu.Unlock()
			if !running || time.Now().After(deadline) {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
	if n, _ := d.breaker.allowance("codex/", time.Now()); n != 0 {
		t.Fatalf("a task may be claimed while held: %d", n)
	}
	probe()
	if probes.Load() != 0 {
		t.Fatal("probed with nothing queued")
	}
	queued.Store(true)
	probe()
	if n, restricted := d.breaker.allowance("codex/", time.Now()); probes.Load() != 1 || n != 1 || !restricted {
		t.Fatalf("probes=%d allowance=%d restricted=%v, want one task first", probes.Load(), n, restricted)
	}
}

// openScope returns a breaker held on a turn probe that has failed n times.
func openScope(n int) *providerBreaker {
	b := &providerBreaker{}
	b.setTurnProbe("codex/", func(context.Context) (int64, error) { return 0, errors.New("broken") })
	for range breakerThreshold {
		b.failed("codex/", "old", "x", at("10:00:00"), time.Time{})
	}
	for i := range n {
		now := at("11:00:00").Add(time.Duration(i) * time.Hour)
		if _, due := b.startProbe("codex/", now); due {
			b.finishProbe("codex/", errors.New("broken"), now)
		}
	}
	return b
}

func TestBrokenProbeIsDroppedWhenATaskCompletes(t *testing.T) {
	now := at("20:00:00")
	if n, _ := openScope(breakerProbeFails-1).allowance("codex/", now); n != 0 {
		t.Fatalf("a task was admitted too early: %d", n)
	}
	b := openScope(breakerProbeFails)
	if n, _ := b.allowance("codex/", now); n != 1 {
		t.Fatalf("allowance = %d, want one test task", n)
	}
	b.admit("codex/", "t")
	if n, _ := b.allowance("codex/", now); n != 0 {
		t.Fatalf("second test task admitted: %d", n)
	}
	if lifted, dropped := b.succeeded("codex/", "t"); !lifted || !dropped {
		t.Fatalf("lifted=%v dropped=%v", lifted, dropped)
	}
	b.release("codex/", "t")
	// Captured again by a later task, and the provider fails again.
	b.setTurnProbe("codex/", func(context.Context) (int64, error) { return 0, nil })
	for range breakerThreshold {
		b.failed("codex/", "t2", "x", now, time.Time{})
	}
	if _, due := b.startProbe("codex/", now.Add(time.Hour)); due {
		t.Fatal("the dropped probe ran again")
	}
}

func TestTaskStartedBeforeTheHoldDoesNotLiftIt(t *testing.T) {
	now := at("10:00:00")
	for _, turnProbe := range []bool{false, true} {
		var b providerBreaker
		if turnProbe {
			b.setTurnProbe("codex/", func(context.Context) (int64, error) { return 0, nil })
		}
		b.admit("codex/", "old")
		for range breakerThreshold {
			b.failed("codex/", "other", "x", now, time.Time{})
		}
		if lifted, _ := b.succeeded("codex/", "old"); lifted {
			t.Fatalf("turn probe %v: an earlier task lifted the hold", turnProbe)
		}
		b.release("codex/", "old")
		if n, restricted := b.allowance("codex/", now); n != 0 || !restricted {
			t.Fatalf("turn probe %v: allowance=%d restricted=%v, want held", turnProbe, n, restricted)
		}
	}
}

func TestProbeAndTaskBothFailingKeepsTheHold(t *testing.T) {
	now := at("20:00:00")
	b := openScope(breakerProbeFails)
	b.admit("codex/", "t")
	b.failed("codex/", "t", "x", now, time.Time{})
	b.release("codex/", "t")
	if n, restricted := b.allowance("codex/", now.Add(time.Hour)); n != 0 || !restricted {
		t.Fatalf("allowance=%d restricted=%v, want held", n, restricted)
	}
	if _, due := b.startProbe("codex/", now.Add(time.Hour)); !due {
		t.Fatal("probing did not continue")
	}
}

func TestProbeThatNeverReturnsStillAdmitsATask(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no list", http.StatusNotFound)
	}))
	defer srv.Close()
	d := New(Config{ServerBaseURL: srv.URL}, slog.New(slog.NewTextHandler(noopWriter{}, nil)))
	d.breaker.probeTimeout = 10 * time.Millisecond
	hang := make(chan struct{})
	defer close(hang)
	d.breaker.setTurnProbe("codex/", func(context.Context) (int64, error) { <-hang; return 0, nil })
	for range breakerThreshold {
		d.breaker.failed("codex/", "old", "x", time.Now(), time.Time{})
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if n, _ := d.breaker.allowance("codex/", time.Now()); n == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the hung probe kept the queue held")
		}
		d.breaker.mu.Lock()
		d.breaker.scopes["codex/"].nextProbe = time.Time{}
		d.breaker.mu.Unlock()
		d.maybeProbe(context.Background(), "codex/", []string{"a"})
		time.Sleep(time.Millisecond)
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
	b.succeeded("codex/", "p3")
	b.release("codex/", "p3")
	for _, n := range []int{1, 2, 4} {
		want(now, n, true)
		b.succeeded("codex/", "p")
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
