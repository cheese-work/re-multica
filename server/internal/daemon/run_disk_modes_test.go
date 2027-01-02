package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiskAdmissionLogAndUnreadableDisk(t *testing.T) {
	const critical = 20 << 30
	d := &Daemon{
		cfg:    Config{GCDiskCriticalWatermark: critical, GCDiskCriticalWatermarkSet: true},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	d.diskSpaceProbe = func(string) (int64, int64, error) {
		return critical + (3 << 30), 512 << 30, nil
	}
	if got := len(d.reserveRunDisk(diskModeLog, 2)); got != 2 {
		t.Fatalf("log mode admitted %d slots, want 2", got)
	}
	d.diskSpaceProbe = func(string) (int64, int64, error) {
		return 0, 0, errors.New("stat failed")
	}
	if got := len(d.reserveRunDisk(diskModeOn, 2)); got != 2 {
		t.Fatalf("unreadable disk admitted %d slots, want 2", got)
	}
}

func TestDiskAdmissionGrowthAndRestart(t *testing.T) {
	const critical = 20 << 30
	var free int64 = critical + (6 << 30)
	cfg := Config{GCDiskCriticalWatermark: critical, GCDiskCriticalWatermarkSet: true}
	probe := func(string) (int64, int64, error) { return free, 512 << 30, nil }
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := &Daemon{cfg: cfg, logger: log, diskSpaceProbe: probe}
	lease := d.reserveRunDisk(diskModeOn, 1)[0]
	lease.written = 4 << 30
	free -= lease.written
	if got := len(d.reserveRunDisk(diskModeOn, 1)); got != 0 {
		t.Fatalf("growth past reservation admitted %d slots with 2 GiB available, want 0", got)
	}
	free += 1 << 30
	if got := len(d.reserveRunDisk(diskModeOn, 1)); got != 1 {
		t.Fatalf("growth past reservation admitted %d slots with 3 GiB available, want 1", got)
	}
	restarted := &Daemon{cfg: cfg, logger: log, diskSpaceProbe: probe}
	if got := len(restarted.reserveRunDisk(diskModeOn, 1)); got != 1 {
		t.Fatalf("new daemon admitted %d slots with 3 GiB available, want 1", got)
	}
}

func TestRunFolderLimitModesKeepFiles(t *testing.T) {
	for _, mode := range []diskMode{diskModeLog, diskModeOn} {
		t.Run(string(mode), func(t *testing.T) {
			t.Setenv("MULTICA_DAEMON_RUN_FOLDER_LIMIT", string(mode))
			root := t.TempDir()
			runRoot := filepath.Join(root, "run")
			if err := os.Mkdir(runRoot, 0700); err != nil {
				t.Fatal(err)
			}
			work := filepath.Join(runRoot, "uncommitted.txt")
			payload := []byte("local work\n")
			if err := os.WriteFile(work, payload, 0600); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			d := &Daemon{cfg: Config{WorkspacesRoot: root}}
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			lease := &runDiskReservation{expected: runDiskDefault}
			ctx = context.WithValue(ctx, runDiskContextKey{}, runDiskWatch{cancel: cancel, lease: lease, newRoot: runRoot})
			stop := d.watchRunDisk(ctx, runRoot, 1, log)
			if mode == diskModeOn {
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second):
					stop()
					t.Fatal("folder limit did not cancel the run")
				}
			}
			stop()
			if !strings.Contains(logs.String(), "run folder limit reached") {
				t.Fatal("expected folder-limit decision in log")
			}
			if got := runDiskLimitCause(ctx) != nil; got != (mode == diskModeOn) {
				t.Fatalf("limit cancellation = %v in %s mode", got, mode)
			}
			if got, err := os.ReadFile(work); err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("workspace file changed: %q, %v", got, err)
			}
		})
	}
}

func TestRunBatchPollerLeavesDiskRefusalQueued(t *testing.T) {
	t.Setenv("MULTICA_DAEMON_DISK_RESERVATION", "on")
	claimed := make(chan int, 8)
	var claimCount atomic.Int32
	var taskFailed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/fail") {
			taskFailed.Store(true)
		}
		if strings.Contains(r.URL.Path, "/claim") {
			attempt := int(claimCount.Add(1))
			select {
			case claimed <- attempt:
			default:
			}
			switch attempt {
			case 1:
				http.Error(w, "temporary claim failure", http.StatusServiceUnavailable)
				return
			case 3:
				_, _ = io.WriteString(w, `{"tasks":[{"id":"task-1","runtime_id":"rt-1"}]}`)
				return
			}
		}
		_, _ = io.WriteString(w, `{"tasks":[]}`)
	}))
	defer srv.Close()
	const critical = 20 << 30
	var free atomic.Int64
	free.Store(critical + (2 << 30))
	d := New(Config{
		ServerBaseURL: srv.URL, HeartbeatInterval: time.Hour,
		PollInterval: 20 * time.Millisecond, MaxConcurrentTasks: 1,
		GCDiskCriticalWatermark: critical, GCDiskCriticalWatermarkSet: true,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d.workspaces["ws-1"] = &workspaceState{workspaceID: "ws-1", runtimeIDs: []string{"rt-1"}}
	probed := make(chan struct{}, 1)
	d.diskSpaceProbe = func(string) (int64, int64, error) {
		value := free.Load()
		select {
		case probed <- struct{}{}:
		default:
		}
		return value, 512 << 30, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var tasks sync.WaitGroup
	go func() {
		defer close(done)
		d.runBatchPoller(ctx, ctx, newTaskSlotSemaphore(1), make(chan struct{}, 1), &tasks)
	}()
	defer func() { cancel(); <-done; tasks.Wait() }()
	select {
	case <-probed:
	case <-time.After(5 * time.Second):
		t.Fatal("poller never probed disk")
	}
	select {
	case <-claimed:
		t.Fatal("low headroom submitted a claim")
	case <-time.After(75 * time.Millisecond):
	}
	if reason := d.claimsPausedReason(); !strings.Contains(reason, "outstanding reservations") {
		t.Fatalf("health pause = %q, want disk reservation reason", reason)
	}
	free.Store(critical + (3 << 30))
	for attempt := 1; attempt <= 4; attempt++ {
		select {
		case got := <-claimed:
			if got != attempt {
				t.Fatalf("claim attempt %d, want %d", got, attempt)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("claim %d blocked after disk recovery or lease release", attempt)
		}
	}
	if !taskFailed.Load() {
		t.Fatal("claimed task did not reach its terminal callback")
	}
	if reason := d.claimsPausedReason(); reason != "" {
		t.Fatalf("health pause after recovery = %q", reason)
	}
}
