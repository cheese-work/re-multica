package daemon

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/cli"
)

// drainFree takes every currently free slot index without blocking.
func drainFree(t *testing.T, slots *taskSlotLimiter) []int {
	t.Helper()
	free := drainAvailableSlots(slots, cap(slots.ch))
	seen := map[int]bool{}
	for _, index := range free {
		if seen[index] {
			t.Fatalf("free slot %d handed out twice", index)
		}
		seen[index] = true
	}
	return free
}

func TestTaskSlotLimiterRaiseAddsCapacityLive(t *testing.T) {
	t.Parallel()
	slots := newTaskSlotSemaphore(20)
	held := drainFree(t, slots)
	if len(held) != 20 {
		t.Fatalf("initial free slots = %d, want 20", len(held))
	}
	if err := slots.resize(24); err != nil {
		t.Fatal(err)
	}
	extra := drainFree(t, slots)
	if len(extra) != 4 {
		t.Fatalf("free slots after raising 20 -> 24 = %d, want 4", len(extra))
	}
	for _, index := range extra {
		if index < 20 || index >= 24 {
			t.Fatalf("new slot index %d collides with a held slot", index)
		}
	}
	if got := slots.currentLimit(); got != 24 {
		t.Fatalf("limit = %d, want 24", got)
	}
}

func TestTaskSlotLimiterLowerKeepsRunningTasks(t *testing.T) {
	t.Parallel()
	slots := newTaskSlotSemaphore(24)
	free := drainFree(t, slots)
	running := free[:6]
	for _, index := range free[6:] {
		slots.put(index)
	}

	if err := slots.resize(4); err != nil {
		t.Fatal(err)
	}
	if got := len(drainFree(t, slots)); got != 0 {
		t.Fatalf("free slots while 6 tasks still run under a cap of 4 = %d, want 0", got)
	}

	// The six running tasks finish normally; only four slots come back.
	for _, index := range running {
		slots.put(index)
	}
	if got := len(drainFree(t, slots)); got != 4 {
		t.Fatalf("free slots after the running tasks finish = %d, want 4", got)
	}
}

func TestTaskSlotLimiterRaiseCancelsPendingLower(t *testing.T) {
	t.Parallel()
	slots := newTaskSlotSemaphore(4)
	running := drainFree(t, slots)
	if err := slots.resize(2); err != nil {
		t.Fatal(err)
	}
	if err := slots.resize(5); err != nil {
		t.Fatal(err)
	}
	for _, index := range running {
		slots.put(index)
	}
	got := drainFree(t, slots)
	if len(got) != 5 {
		t.Fatalf("free slots after 4 -> 2 -> 5 = %d (%v), want 5", len(got), got)
	}
}

func TestTaskSlotLimiterRejectsOutOfRange(t *testing.T) {
	t.Parallel()
	slots := newTaskSlotSemaphore(3)
	for _, n := range []int{0, -1, maxDaemonConcurrentTasks + 1} {
		if err := slots.resize(n); err == nil {
			t.Fatalf("resize(%d) succeeded, want a range error", n)
		}
	}
	if got := slots.currentLimit(); got != 3 {
		t.Fatalf("limit after rejected resizes = %d, want 3", got)
	}
}

func TestSetMaxConcurrentTasksPersistsAcrossReload(t *testing.T) {
	root := t.TempDir()
	t.Setenv(cli.TaskConfigRootEnv, root)
	if err := cli.SaveCLIConfigForProfile(cli.CLIConfig{ServerURL: "https://example.test"}, "p1"); err != nil {
		t.Fatal(err)
	}

	d := &Daemon{cfg: Config{Profile: "p1", MaxConcurrentTasks: 20}}
	if _, err := d.SetMaxConcurrentTasks(24); err != nil {
		t.Fatal(err)
	}
	if got := d.slotLimiter().currentLimit(); got != 24 {
		t.Fatalf("live limit = %d, want 24", got)
	}

	reloaded, err := cli.LoadCLIConfigForProfile("p1")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.MaxConcurrentTasks != 24 {
		t.Fatalf("persisted max_concurrent_tasks = %d, want 24", reloaded.MaxConcurrentTasks)
	}
	if reloaded.ServerURL != "https://example.test" {
		t.Fatalf("persisting the cap dropped other settings: server_url = %q", reloaded.ServerURL)
	}
	if _, err := d.SetMaxConcurrentTasks(maxDaemonConcurrentTasks + 1); err == nil {
		t.Fatal("out-of-range cap was accepted")
	}
	if reloaded, _ := cli.LoadCLIConfigForProfile("p1"); reloaded.MaxConcurrentTasks != 24 {
		t.Fatalf("rejected cap was persisted: %d", reloaded.MaxConcurrentTasks)
	}
}

func TestMaxConcurrentTasksHandler(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	d := &Daemon{cfg: Config{MaxConcurrentTasks: 20}, logger: slog.New(slog.DiscardHandler)}
	handler := d.maxConcurrentTasksHandler()

	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodGet, "/config/max-concurrent-tasks", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", rec.Code)
	}

	for _, body := range []string{`{"max_concurrent_tasks":0}`, `{"max_concurrent_tasks":101}`, `nope`} {
		rec = httptest.NewRecorder()
		handler(rec, httptest.NewRequest(http.MethodPost, "/config/max-concurrent-tasks", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST %s status = %d, want 400", body, rec.Code)
		}
	}

	rec = httptest.NewRecorder()
	handler(rec, httptest.NewRequest(http.MethodPost, "/config/max-concurrent-tasks", bytes.NewBufferString(`{"max_concurrent_tasks":24}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST status = %d, body %s", rec.Code, rec.Body.String())
	}
	var resp MaxConcurrentTasksResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.MaxConcurrentTasks != 24 {
		t.Fatalf("response max_concurrent_tasks = %d, want 24", resp.MaxConcurrentTasks)
	}
	if resp.PreviousMaxConcurrentTasks != 20 {
		t.Fatalf("response previous_max_concurrent_tasks = %d, want 20", resp.PreviousMaxConcurrentTasks)
	}
	if got := d.slotLimiter().currentLimit(); got != 24 {
		t.Fatalf("live limit = %d, want 24", got)
	}
}

// A daemon full at 10/10 with work queued never drains, so a change that
// needs a restart cannot apply. Raising live must open capacity at once.
func TestTaskSlotLimiterRaiseWhileFullOpensSlotsAtOnce(t *testing.T) {
	t.Parallel()
	slots := newTaskSlotSemaphore(10)
	running := drainFree(t, slots)
	if len(running) != 10 || len(drainFree(t, slots)) != 0 {
		t.Fatalf("setup: want 10 running and no free slot, got %d running", len(running))
	}
	if err := slots.resize(24); err != nil {
		t.Fatal(err)
	}
	opened := drainFree(t, slots)
	if len(opened) != 14 {
		t.Fatalf("free slots right after raising 10 -> 24 while full = %d, want 14", len(opened))
	}
	inUse := map[int]bool{}
	for _, index := range running {
		inUse[index] = true
	}
	for _, index := range opened {
		if inUse[index] {
			t.Fatalf("new slot %d is still held by a running task", index)
		}
	}
}
