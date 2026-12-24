package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon"
)

func TestDaemonConcurrency_RejectsManagedTaskContext(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MULTICA_TASK_ID", "11111111-1111-1111-1111-111111111111")

	rootCmd.SetArgs([]string{"daemon", "concurrency", "24"})
	if err := rootCmd.Execute(); err == nil {
		t.Fatal("expected daemon concurrency to fail inside a daemon-managed task")
	}
}

func TestDaemonConcurrency_RejectsOutOfRange(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MULTICA_TASK_ID", "")

	for _, arg := range []string{"0", "101", "many"} {
		rootCmd.SetArgs([]string{"daemon", "concurrency", arg})
		if err := rootCmd.Execute(); err == nil {
			t.Fatalf("daemon concurrency %s succeeded, want a validation error", arg)
		}
	}
}

func TestDaemonConcurrency_ForwardsToRunningDaemon(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MULTICA_TASK_ID", "")

	var got daemon.MaxConcurrentTasksRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			json.NewEncoder(w).Encode(map[string]any{"status": "running", "pid": os.Getpid(), "profile": ""})
		case "/config/max-concurrent-tasks":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&got)
			json.NewEncoder(w).Encode(daemon.MaxConcurrentTasksResponse{PreviousMaxConcurrentTasks: 10, MaxConcurrentTasks: got.MaxConcurrentTasks, ActiveTaskCount: 10})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	port, err := strconv.Atoi(srv.URL[strings.LastIndex(srv.URL, ":")+1:])
	if err != nil {
		t.Fatal(err)
	}
	if err := publishDaemonPort("", daemonPortRecord{Port: port, PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	rootCmd.SetOut(&out)
	defer rootCmd.SetOut(nil)
	rootCmd.SetArgs([]string{"daemon", "concurrency", "24"})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("daemon concurrency via live daemon failed: %v", err)
	}
	if got.MaxConcurrentTasks != 24 {
		t.Fatalf("forwarded max_concurrent_tasks = %d, want 24", got.MaxConcurrentTasks)
	}
	if want := "max_concurrent_tasks: 10 -> 24 (active: 10, zero tasks dropped)"; !strings.Contains(out.String(), want) {
		t.Fatalf("output = %q, want it to contain %q", out.String(), want)
	}
}

func TestDaemonStatusReportShowsTaskSlots(t *testing.T) {
	var out strings.Builder
	printDaemonStatusReport(&out, "Daemon", map[string]any{
		"pid": float64(1), "uptime": "1m", "max_concurrent_tasks": float64(24), "active_task_count": float64(6),
	})
	if !strings.Contains(out.String(), "6 active / 24 max") {
		t.Fatalf("status report has no task slot row:\n%s", out.String())
	}

	out.Reset()
	printDaemonStatusReport(&out, "Daemon", map[string]any{"pid": float64(1), "uptime": "1m"})
	if strings.Contains(out.String(), "Task slots") {
		t.Fatalf("older daemon without max_concurrent_tasks rendered a task slot row:\n%s", out.String())
	}
}
