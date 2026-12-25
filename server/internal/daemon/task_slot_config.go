package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/multica-ai/multica/server/internal/cli"
)

// MaxConcurrentTasksRequest is the body of POST /config/max-concurrent-tasks.
type MaxConcurrentTasksRequest struct {
	MaxConcurrentTasks int `json:"max_concurrent_tasks"`
}

// MaxConcurrentTasksResponse reports the live limit after a change.
type MaxConcurrentTasksResponse struct {
	PreviousMaxConcurrentTasks int   `json:"previous_max_concurrent_tasks"`
	MaxConcurrentTasks         int   `json:"max_concurrent_tasks"`
	ActiveTaskCount            int64 `json:"active_task_count"`
}

func (d *Daemon) slotLimiter() *taskSlotLimiter {
	d.taskSlotsOnce.Do(func() {
		d.taskSlots = newTaskSlotSemaphore(d.cfg.MaxConcurrentTasks)
	})
	return d.taskSlots
}

// SetMaxConcurrentTasks saves n as this profile's max_concurrent_tasks and
// resizes the live slot limiter. Running tasks keep their slots: a lower limit
// takes effect as they finish. A flag or environment override still wins on
// the next start. It returns the limit it replaced.
func (d *Daemon) SetMaxConcurrentTasks(n int) (previous int, err error) {
	if n < 1 || n > maxDaemonConcurrentTasks {
		return 0, fmt.Errorf("max concurrent tasks must be between 1 and %d", maxDaemonConcurrentTasks)
	}
	// Save and resize together, so concurrent changes cannot leave the saved
	// limit and the live limit different.
	d.configMu.Lock()
	defer d.configMu.Unlock()
	previous = d.slotLimiter().currentLimit()
	fileCfg, err := cli.LoadCLIConfigForProfile(d.cfg.Profile)
	if err != nil {
		return previous, err
	}
	fileCfg.MaxConcurrentTasks = n
	if err := cli.SaveCLIConfigForProfile(fileCfg, d.cfg.Profile); err != nil {
		return previous, err
	}
	return previous, d.slotLimiter().resize(n)
}

// applyServerMaxConcurrentTasks applies a limit requested through the server.
// A failure leaves the old limit reported, so the server offers it again.
func (d *Daemon) applyServerMaxConcurrentTasks(n int) {
	previous, err := d.SetMaxConcurrentTasks(n)
	if err != nil {
		d.logger.Warn("apply max concurrent tasks from server failed", "to", n, "error", err)
	} else if previous != n {
		d.logger.Info("max concurrent tasks changed", "from", previous, "to", n, "source", "server")
	}
}

// maxConcurrentTasksHandler changes the live task slot limit. Like /gc it is
// served only on the 127.0.0.1 health listener.
func (d *Daemon) maxConcurrentTasksHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req MaxConcurrentTasksRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if req.MaxConcurrentTasks < 1 || req.MaxConcurrentTasks > maxDaemonConcurrentTasks {
			http.Error(w, fmt.Sprintf("max_concurrent_tasks must be between 1 and %d", maxDaemonConcurrentTasks), http.StatusBadRequest)
			return
		}
		previous, err := d.SetMaxConcurrentTasks(req.MaxConcurrentTasks)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		d.logger.Info("max concurrent tasks changed", "from", previous, "to", req.MaxConcurrentTasks)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(MaxConcurrentTasksResponse{
			PreviousMaxConcurrentTasks: previous,
			MaxConcurrentTasks:         d.slotLimiter().currentLimit(),
			ActiveTaskCount:            d.activeTasks.Load(),
		})
	}
}
