package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestClaimsPausedForMemory(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	d := New(Config{MinFreeMemory: 4 * testGiB}, slog.New(slog.NewTextHandler(&logs, nil)))
	var available, total int64
	readable := true
	d.memoryProbe = func() (int64, int64, bool) { return available, total, readable }
	for i, step := range []struct {
		available, total int64
		readable, paused bool
	}{
		{20, 64, true, false},
		{3, 64, true, true},
		{4, 64, true, true}, // above the floor, below the resume level
		{3, 64, true, true},
		{5, 64, true, false},
		{4, 64, true, false}, // at the floor after resuming
		{1, 64, false, false},
		{1, 64, false, false},
		{2, 16, true, false}, // floor bounded to a tenth of a small host
		{1, 16, true, true},
	} {
		available, total, readable = step.available*testGiB, step.total*testGiB, step.readable
		if got := d.claimsPausedForMemory(); got != step.paused {
			t.Errorf("step %d: paused = %v, want %v", i, got, step.paused)
		}
	}
	for msg, want := range map[string]int{"not claiming new tasks": 2, "claiming tasks again": 1, "cannot be read": 1} {
		if got := strings.Count(logs.String(), msg); got != want {
			t.Errorf("%q logged %d times, want %d", msg, got, want)
		}
	}

	d.cfg.MinFreeMemory = 0
	if available = 0; d.claimsPausedForMemory() {
		t.Error("a zero floor must disable the gate")
	}
}

func TestClaimsPausedForMemoryFromMeminfo(t *testing.T) {
	t.Parallel()
	d := New(Config{MinFreeMemory: 4 * testGiB}, slog.New(slog.DiscardHandler))
	var meminfo string
	d.memoryProbe = func() (int64, int64, bool) { return memoryFromMeminfo(meminfo) }
	const total = "MemTotal: 67108864 kB\n" // 64 GiB
	for i, step := range []struct {
		meminfo string
		paused  bool
	}{
		{total, false}, // no MemAvailable line: unreadable, claiming stays on
		{total + "MemAvailable: 0 kB\n", true},
		{total + "MemAvailable: 4194304 kB\n", true}, // at the floor, below the resume level
		{total + "MemAvailable: 5242880 kB\n", false},
	} {
		meminfo = step.meminfo
		if got := d.claimsPausedForMemory(); got != step.paused {
			t.Errorf("step %d: paused = %v, want %v", i, got, step.paused)
		}
	}
}

func TestRunBatchPollerClaimsNothingWhileMemoryIsLow(t *testing.T) {
	t.Parallel()

	var claimAttempts atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/claim") {
			claimAttempts.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tasks":[]}`))
	}))
	defer srv.Close()

	d := New(Config{
		ServerBaseURL:      srv.URL,
		HeartbeatInterval:  time.Hour,
		PollInterval:       20 * time.Millisecond,
		MaxConcurrentTasks: 1,
		MinFreeMemory:      4 * testGiB,
	}, slog.New(slog.NewTextHandler(noopWriter{}, nil)))
	d.workspaces["ws-1"] = &workspaceState{workspaceID: "ws-1", runtimeIDs: []string{"rt-1"}}
	var available atomic.Int64
	available.Store(testGiB)
	d.memoryProbe = func() (int64, int64, bool) { return available.Load(), 64 * testGiB, true }

	var taskWG sync.WaitGroup
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go d.runBatchPoller(ctx, ctx, newTaskSlotSemaphore(d.cfg.MaxConcurrentTasks), make(chan struct{}, 1), &taskWG)

	time.Sleep(200 * time.Millisecond)
	if got := claimAttempts.Load(); got != 0 {
		t.Fatalf("batch poller claimed %d times with 1 GiB available; want 0", got)
	}

	available.Store(20 * testGiB)
	deadline := time.Now().Add(10 * time.Second)
	for claimAttempts.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("batch poller did not resume claiming after memory came back")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
