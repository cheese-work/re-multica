package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type drainFixture struct {
	d         *Daemon
	cancelled atomic.Int64
	released  atomic.Int64
	reacquire atomic.Pointer[error]
	deregs    atomic.Int64
	claims    chan int // max_tasks of each claim request
}

func newDrainDaemon(t *testing.T, root string, max int) *drainFixture {
	t.Helper()
	f := &drainFixture{claims: make(chan int, 64)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/tasks/claim"):
			var body struct {
				MaxTasks int `json:"max_tasks"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.claims <- body.MaxTasks
			w.Write([]byte(`{"tasks":[]}`))
		case strings.Contains(r.URL.Path, "deregister"):
			f.deregs.Add(1)
			w.Write([]byte(`{}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	f.d = newDrainDaemonOn(t, f, root, max, srv.URL)
	return f
}

func newDrainDaemonOn(t *testing.T, f *drainFixture, root string, max int, url string) *Daemon {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("rolling drain needs POSIX process signalling")
	}
	d := New(Config{
		ServerBaseURL: url, WorkspacesRoot: root, DaemonID: "daemon-drain", Profile: "p",
		PollInterval: 20 * time.Millisecond, HeartbeatInterval: time.Hour, MaxConcurrentTasks: max,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d.workspaces["ws-1"] = &workspaceState{workspaceID: "ws-1", runtimeIDs: []string{"rt-1"}}
	d.runtimeIndex["rt-1"] = Runtime{ID: "rt-1", Provider: "codex"}
	d.cancelPollInterval = time.Hour
	d.cancelFunc = func() { f.cancelled.Add(1) }
	d.EnableDrain(DrainOptions{
		Release: func() error { f.released.Add(1); return nil },
		Reacquire: func() error {
			if e := f.reacquire.Load(); e != nil {
				return *e
			}
			return nil
		},
	})
	return d
}

func waitDrain(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestBeginDrainDefersAndLeavesClaimingOpen(t *testing.T) {
	cases := map[string]func(d *Daemon){
		"claim in flight":       func(d *Daemon) { d.claimsInFlight = 1 },
		"recovery pending":      func(d *Daemon) { d.markClaimRecoveryPending() },
		"another barrier owner": func(d *Daemon) { d.pauseClaims = true },
		"update running":        func(d *Daemon) { d.updating.Store(true) },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f := newDrainDaemon(t, t.TempDir(), 2)
			setup(f.d)
			barrier := f.d.pauseClaims
			if res := f.d.BeginDrain(); res.Status != "deferred" {
				t.Fatalf("status = %q, want deferred", res.Status)
			}
			if f.d.Draining() || f.d.pauseClaims != barrier || f.released.Load() != 0 {
				t.Fatalf("deferred drain changed state: draining=%v pause=%v released=%d", f.d.Draining(), f.d.pauseClaims, f.released.Load())
			}
		})
	}
}

func TestDrainKeepsTasksExitsOnceSettledAndKeepsRuntimes(t *testing.T) {
	root := t.TempDir()
	f := newDrainDaemon(t, root, 2)
	d := f.d
	d.activeTasks.Add(1)
	d.holdTask("long")

	if res := d.BeginDrain(); res.Status != "draining" || res.ActiveTasks != 1 {
		t.Fatalf("BeginDrain = %+v", res)
	}
	if d.tryEnterClaim() {
		t.Fatal("a draining daemon must not claim")
	}
	if f.released.Load() != 1 {
		t.Fatalf("profile lock released %d times, want 1", f.released.Load())
	}
	if peer := d.drainPeerTasks(); peer != nil {
		t.Fatalf("a daemon must not count its own ledger, got %v", peer)
	}
	if again := d.BeginDrain(); again.Status != "draining" || f.released.Load() != 1 {
		t.Fatalf("second drain must be idempotent: %+v released=%d", again, f.released.Load())
	}

	time.Sleep(4 * drainPollInterval)
	if f.cancelled.Load() != 0 {
		t.Fatal("daemon exited while a task was still running")
	}

	d.activeTasks.Add(-1)
	d.releaseHeldTask("long")
	waitDrain(t, "exit after the last task", func() bool { return f.cancelled.Load() == 1 })
	if _, err := os.Stat(d.drainLedgerPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ledger must be removed on exit, stat err = %v", err)
	}
	d.deregisterRuntimes()
	if f.deregs.Load() != 0 {
		t.Fatal("a drained daemon must leave its runtimes registered for the successor")
	}
}

func TestCancelDrainRestoresClaimingWithoutKillingTasks(t *testing.T) {
	f := newDrainDaemon(t, t.TempDir(), 2)
	d := f.d
	d.activeTasks.Add(1)
	d.holdTask("long")
	if res := d.BeginDrain(); res.Status != "draining" {
		t.Fatalf("BeginDrain = %+v", res)
	}

	blocked := errors.New("held by successor")
	f.reacquire.Store(&blocked)
	if res := d.CancelDrain(); res.Status != "refused" || !d.Draining() {
		t.Fatalf("cancel with a successor holding the lock = %+v draining=%v", res, d.Draining())
	}
	f.reacquire.Store(nil)
	if res := d.CancelDrain(); res.Status != "resumed" {
		t.Fatalf("CancelDrain = %+v", res)
	}
	if d.Draining() || !d.tryEnterClaim() {
		t.Fatal("claiming must resume after a cancelled drain")
	}
	d.exitClaim()
	if _, err := os.Stat(d.drainLedgerPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ledger must be removed on cancel, stat err = %v", err)
	}
	time.Sleep(4 * drainPollInterval)
	d.activeTasks.Add(-1)
	d.releaseHeldTask("long")
	time.Sleep(4 * drainPollInterval)
	if f.cancelled.Load() != 0 {
		t.Fatal("a cancelled drain must not stop the daemon")
	}
}

func TestDrainRefusesWithoutReleasingWhenSupervisorIsUnsafe(t *testing.T) {
	f := newDrainDaemon(t, t.TempDir(), 2)
	f.d.EnableDrain(DrainOptions{Release: func() error { return errors.New("unit would kill the successor") }})
	res := f.d.BeginDrain()
	if res.Status != "refused" || f.d.Draining() || !f.d.tryEnterClaim() {
		t.Fatalf("failed handoff must restore claiming: %+v draining=%v", res, f.d.Draining())
	}
	if _, err := os.Stat(f.d.drainLedgerPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ledger must not outlive a refused drain, stat err = %v", err)
	}
}

// The successor shares the host limit with the draining predecessor, claims at
// once, and never asks the server to redeliver the predecessor's tasks.
func TestSuccessorSharesCapacityWithDrainingPredecessor(t *testing.T) {
	root := t.TempDir()
	old := newDrainDaemon(t, root, 3)
	next := newDrainDaemon(t, root, 3)
	// Same daemon identity in production; each fixture has its own test server.
	old.d.cfg.ServerBaseURL = next.d.cfg.ServerBaseURL
	old.d.drainPID = os.Getppid() // a live PID other than this test process
	old.d.activeTasks.Add(2)
	old.d.holdTask("a")
	old.d.holdTask("b")
	if res := old.d.BeginDrain(); res.Status != "draining" {
		t.Fatalf("BeginDrain = %+v", res)
	}

	if got := next.d.drainPeerTasks(); len(got) != 2 {
		t.Fatalf("successor sees peer tasks %v, want a and b", got)
	}
	next.d.markClaimRecoveryPending()
	held, ok := next.d.claimRecoveryHeldTaskIDs()
	if !ok || len(held) != 2 {
		t.Fatalf("recovery held list = %v ok=%v, want the predecessor's two tasks", held, ok)
	}

	sem := newTaskSlotSemaphore(3)
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go next.d.runBatchPoller(ctx, ctx, sem, make(chan struct{}, 1), &wg)
	select {
	case got := <-next.claims:
		if got != 1 {
			t.Fatalf("successor claimed %d tasks, want the 1 slot the predecessor leaves", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("successor did not claim while the predecessor still runs tasks")
	}
	select {
	case got := <-old.claims:
		t.Fatalf("draining predecessor claimed %d tasks", got)
	default:
	}
}

func TestDrainLedgerOfDeadOrOwnProcessReservesNothing(t *testing.T) {
	root := t.TempDir()
	next := newDrainDaemon(t, root, 2)
	path := next.d.drainLedgerPath()
	if err := os.MkdirAll(path[:strings.LastIndex(path, "/")], 0o700); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"pid":2147483000,"tasks":["x"]}`, `not json`} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := next.d.drainPeerTasks(); got != nil {
			t.Fatalf("ledger %q reserved %v", body, got)
		}
	}
}

// Overlap receipt: a long task keeps running on the draining daemon while the
// successor claims and finishes a second task on the spare slot, and the old
// task's terminal report still reaches the server before the old daemon exits.
func TestRollingDrainOverlapKeepsOldTaskAndStartsNewOne(t *testing.T) {
	var mu sync.Mutex
	queue := []string{"long", "second"}
	maxSeen := map[string][]int{}
	var events []string
	// One shared queue behind two listeners, so each daemon's claims are told apart.
	serve := func(label string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/tasks/claim") {
				var body struct {
					MaxTasks int `json:"max_tasks"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				defer mu.Unlock()
				maxSeen[label] = append(maxSeen[label], body.MaxTasks)
				if len(queue) == 0 || body.MaxTasks < 1 {
					w.Write([]byte(`{"tasks":[]}`))
					return
				}
				id := queue[0]
				queue = queue[1:]
				w.Write([]byte(`{"tasks":[{"id":"` + id + `","runtime_id":"rt-1","issue_id":"i-` + id + `","agent":{"name":"a"}}]}`))
				return
			}
			if strings.Contains(r.URL.Path, "/complete") || strings.Contains(r.URL.Path, "/fail") {
				mu.Lock()
				events = append(events, "report:"+r.URL.Path)
				mu.Unlock()
			}
			w.Write([]byte(`{}`))
		}))
	}
	oldSrv, newSrv := serve("old"), serve("new")
	defer oldSrv.Close()
	defer newSrv.Close()
	seen := func(sub string) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, e := range events {
			if strings.Contains(e, sub) {
				return true
			}
		}
		return false
	}

	root := t.TempDir()
	oldF, newF := &drainFixture{}, &drainFixture{}
	oldD := newDrainDaemonOn(t, oldF, root, 2, oldSrv.URL)
	newD := newDrainDaemonOn(t, newF, root, 2, newSrv.URL)
	oldD.drainPID = os.Getppid()
	newD.cfg.ServerBaseURL = oldD.cfg.ServerBaseURL // one daemon identity, so one ledger path

	releaseLong := make(chan struct{})
	oldD.runner = taskRunnerFunc(func(ctx context.Context, task Task, _ string, _ int, _ *slog.Logger) (TaskResult, error) {
		<-releaseLong
		return TaskResult{Status: "completed"}, nil
	})
	newD.runner = taskRunnerFunc(func(ctx context.Context, task Task, _ string, _ int, _ *slog.Logger) (TaskResult, error) {
		return TaskResult{Status: "completed"}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var oldWG, newWG sync.WaitGroup
	go oldD.runBatchPoller(ctx, ctx, newTaskSlotSemaphore(2), make(chan struct{}, 1), &oldWG)
	waitDrain(t, "old daemon to run the long task", func() bool { return oldD.activeTasks.Load() == 1 })

	if res := oldD.BeginDrain(); res.Status != "draining" || res.ActiveTasks != 1 {
		t.Fatalf("BeginDrain = %+v", res)
	}
	mu.Lock()
	claimsAtDrain := len(maxSeen["old"])
	mu.Unlock()
	go newD.runBatchPoller(ctx, ctx, newTaskSlotSemaphore(2), make(chan struct{}, 1), &newWG)
	waitDrain(t, "successor to finish the second task", func() bool { return seen("/second/") })

	if oldD.activeTasks.Load() != 1 || oldF.cancelled.Load() != 0 || seen("/long/") {
		t.Fatal("the long task must still be running on the old daemon")
	}
	mu.Lock()
	if got := maxSeen["new"]; len(got) == 0 || got[0] != 1 {
		t.Fatalf("successor claim sizes = %v, want 1 spare slot first", got)
	}
	oldClaims := len(maxSeen["old"])
	mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	if len(maxSeen["old"]) != oldClaims || oldClaims != claimsAtDrain {
		t.Fatalf("old daemon claims = %v, want no claim after the drain", maxSeen["old"])
	}
	mu.Unlock()

	close(releaseLong)
	waitDrain(t, "terminal report of the long task", func() bool { return seen("/long/") })
	waitDrain(t, "old daemon to exit once settled", func() bool { return oldF.cancelled.Load() == 1 })
	if oldF.deregs.Load() != 0 {
		t.Fatal("old daemon must not deregister shared runtimes")
	}
	cancel()
	oldWG.Wait()
	newWG.Wait()
}
