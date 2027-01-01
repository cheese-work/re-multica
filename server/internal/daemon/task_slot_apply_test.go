package daemon

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
)

// The saved profile and the live limit must agree however POSTs interleave,
// or the next start silently brings back a different limit.
func TestConcurrentMaxConcurrentTasksPostsStayConsistent(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	d := &Daemon{cfg: Config{MaxConcurrentTasks: 20}, logger: slog.New(slog.DiscardHandler)}
	handler := d.maxConcurrentTasksHandler()

	for round := range 25 {
		var wg sync.WaitGroup
		start := make(chan struct{})
		for n := 1; n <= 16; n++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				rec := httptest.NewRecorder()
				body := strings.NewReader(fmt.Sprintf(`{"max_concurrent_tasks":%d}`, n))
				handler(rec, httptest.NewRequest(http.MethodPost, "/config/max-concurrent-tasks", body))
				if rec.Code != http.StatusOK {
					t.Errorf("POST %d status = %d: %s", n, rec.Code, rec.Body.String())
				}
			}()
		}
		close(start)
		wg.Wait()
		saved, err := cli.LoadCLIConfigForProfile("")
		if err != nil {
			t.Fatal(err)
		}
		if live := d.slotLimiter().currentLimit(); live != saved.MaxConcurrentTasks {
			t.Fatalf("round %d: live limit %d, saved %d", round, live, saved.MaxConcurrentTasks)
		}
	}
}

func TestHeartbeatAppliesPendingMaxConcurrentTasks(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	d := &Daemon{cfg: Config{MaxConcurrentTasks: 10}, logger: slog.New(slog.DiscardHandler)}

	var resp HeartbeatResponse
	if err := json.Unmarshal([]byte(`{"runtime_id":"rt","pending_max_concurrent_tasks":24}`), &resp); err != nil {
		t.Fatal(err)
	}
	d.handleHeartbeatActions(t.Context(), "rt", &resp)

	deadline := time.Now().Add(5 * time.Second)
	for d.slotLimiter().currentLimit() != 24 {
		if time.Now().After(deadline) {
			t.Fatalf("live limit = %d, want 24", d.slotLimiter().currentLimit())
		}
		time.Sleep(time.Millisecond)
	}
	// The save happens before the resize, so it is visible once the limit is.
	saved, err := cli.LoadCLIConfigForProfile("")
	if err != nil {
		t.Fatal(err)
	}
	if saved.MaxConcurrentTasks != 24 {
		t.Fatalf("saved max_concurrent_tasks = %d, want 24", saved.MaxConcurrentTasks)
	}
}

func TestRestartInstanceReportsDaemonSlots(t *testing.T) {
	d := &Daemon{cfg: Config{MaxConcurrentTasks: 12}, bootID: "boot"}
	d.activeTasks.Store(3)

	raw, err := json.Marshal(d.restartInstance())
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Active int64 `json:"active_tasks"`
		Max    int   `json:"max_concurrent_tasks"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Active != 3 || got.Max != 12 {
		t.Fatalf("heartbeat instance = %s, want active 3 of 12", raw)
	}
}

func TestClaimPressure(t *testing.T) {
	d := &Daemon{cfg: Config{MaxConcurrentTasks: 2}, bootID: "boot"}
	disk := "low"
	d.diskClaimPause.Store(&disk)
	d.trackPressure("low_disk", time.Now().Add(-3*time.Minute))
	if got := d.restartInstance(); got.Reason != "low_disk" || got.PausedSeconds < 180 {
		t.Fatal(got)
	}
	d.diskClaimPause.Store(nil)
	d.memoryGate.Store(memoryGatePaused)
	if got := d.restartInstance(); got.Reason != "low_memory" || got.PausedSeconds != 0 {
		t.Fatal(got)
	}
	d.memoryGate.Store(memoryGateOpen)
	if got := d.restartInstance(); got.Reason != "" || got.PausedSeconds != 0 {
		t.Fatal(got)
	}
}
