package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	waitDrainWithin(t, 3*time.Second, what, ok)
}

func waitDrainWithin(t *testing.T, timeout time.Duration, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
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
	if again := d.BeginDrain(); again.Status != "refused" || f.released.Load() != 1 {
		t.Fatalf("second drain must be refused: %+v released=%d", again, f.released.Load())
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
	res := d.BeginDrain()
	if res.Status != "draining" {
		t.Fatalf("BeginDrain = %+v", res)
	}

	blocked := errors.New("held by successor")
	f.reacquire.Store(&blocked)
	if res := d.CancelDrain(res.DrainID); res.Status != "refused" || !d.Draining() {
		t.Fatalf("cancel with a successor holding the lock = %+v draining=%v", res, d.Draining())
	}
	f.reacquire.Store(nil)
	if res := d.CancelDrain(res.DrainID); res.Status != "resumed" {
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

// recover-orphans fails every unfinished task of a runtime, and the successor
// shares its runtimes with the predecessor. It must not run while the
// predecessor lives; if the predecessor dies, only its own tasks are failed.
func TestSuccessorSparesLivePredecessorTasksAndRecoversADeadOne(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("rolling drain needs POSIX process signalling")
	}
	var recovered atomic.Int64
	failed := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/daemon/workspaces":
			w.Write([]byte(`[{"id":"ws-1","name":"drain"}]`))
		case r.URL.Path == "/api/daemon/register":
			w.Write([]byte(`{"runtimes":[{"id":"rt-1","provider":"claude","status":"online"}]}`))
		case strings.HasSuffix(r.URL.Path, "/recover-orphans"):
			recovered.Add(1)
			w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/fail"):
			body, _ := io.ReadAll(r.Body)
			failed <- r.URL.Path + " " + string(body)
			w.Write([]byte(`{}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	agent := filepath.Join(dir, "claude")
	if err := os.WriteFile(agent, []byte("#!/bin/sh\necho '2.1.100 (Claude Code)'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	successor := func() *Daemon {
		return New(Config{
			ServerBaseURL: srv.URL, DaemonID: "daemon-drain", WorkspacesRoot: filepath.Join(dir, "workspaces"),
			Agents: map[string]AgentEntry{"claude": {Path: agent}}, MaxConcurrentTasks: 2,
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	writeLedger := func(d *Daemon, pid int) {
		t.Helper()
		path := d.drainLedgerPath()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"pid":%d,"tasks":["held"]}`, pid)), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	d := successor()
	ctx, cancel := context.WithCancel(context.Background())
	var loop sync.WaitGroup
	loop.Add(1)
	go func() { defer loop.Done(); d.terminalReportReplayLoop(ctx) }() // Run starts it
	defer loop.Wait()
	defer cancel()
	writeLedger(d, os.Getppid())
	if err := d.syncWorkspacesFromAPI(ctx, false); err != nil {
		t.Fatal(err)
	}
	if recovered.Load() != 0 {
		t.Fatal("successor ran recover-orphans while the predecessor still runs its tasks")
	}
	d.EnableDrain(DrainOptions{Release: func() error { return nil }})
	if res := d.BeginDrain(); res.Status != "deferred" {
		t.Fatalf("second drain beside a live predecessor = %+v, want deferred", res)
	}

	writeLedger(d, 2147483000) // the predecessor died without settling
	select {
	case got := <-failed:
		if !strings.Contains(got, "/tasks/held/fail") || !strings.Contains(got, "runtime_recovery") {
			t.Fatalf("recovery report = %s", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("dead predecessor's task was never failed for retry")
	}
	waitDrain(t, "stale ledger removal", func() bool { _, err := os.Stat(d.drainLedgerPath()); return os.IsNotExist(err) })

	// A predecessor already dead at registration leaves ordinary recovery on.
	next := successor()
	writeLedger(next, 2147483000)
	if err := next.syncWorkspacesFromAPI(ctx, false); err != nil {
		t.Fatal(err)
	}
	if recovered.Load() != 1 {
		t.Fatalf("recover-orphans calls = %d, want 1 once no predecessor lives", recovered.Load())
	}
	waitDrain(t, "stale ledger removal", func() bool { _, err := os.Stat(next.drainLedgerPath()); return os.IsNotExist(err) })
}

// An API outage must not lose the dead predecessor's task IDs: the successor's
// heartbeats keep the shared runtime online, so nothing else would fail them.
func TestDeadPredecessorRecoverySurvivesAnOutage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("rolling drain needs POSIX process signalling")
	}
	previous := defaultTerminalRetrySchedule
	defaultTerminalRetrySchedule = []time.Duration{time.Nanosecond, time.Nanosecond}
	t.Cleanup(func() { defaultTerminalRetrySchedule = previous })

	var down atomic.Bool
	delivered := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/daemon/tasks/") {
			body, _ := io.ReadAll(r.Body)
			delivered <- r.URL.Path + " " + string(body)
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	// successor builds a daemon on a shared workspaces root, as a restart would.
	successor := func(root string) *Daemon {
		return New(Config{ServerBaseURL: srv.URL, DaemonID: "daemon-drain", WorkspacesRoot: root, MaxConcurrentTasks: 2},
			slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	writeLedger := func(d *Daemon, pid int) {
		t.Helper()
		path := d.drainLedgerPath()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"pid":%d,"tasks":["held"]}`, pid)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ledgerGone := func(d *Daemon) bool {
		_, err := os.Stat(d.drainLedgerPath())
		return os.IsNotExist(err)
	}
	// reconnect replays from disk in a fresh daemon and returns what arrived.
	reconnect := func(t *testing.T, root string) string {
		t.Helper()
		down.Store(false)
		successor(root).replayPendingTerminalReports(context.Background())
		select {
		case got := <-delivered:
			return got
		default:
			t.Fatal("the predecessor's recovery report was lost")
			return ""
		}
	}
	recovered := func(t *testing.T, got string) {
		t.Helper()
		if !strings.Contains(got, "/tasks/held/fail") || !strings.Contains(got, "runtime_recovery") {
			t.Fatalf("recovery report = %s", got)
		}
	}
	const deadPID = 2147483000

	t.Run("predecessor dies during the outage", func(t *testing.T) {
		root := t.TempDir()
		d := successor(root)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		writeLedger(d, os.Getppid())
		if err := d.recoverOrphans(ctx, "rt-1"); err != nil {
			t.Fatal(err)
		}
		down.Store(true)
		writeLedger(d, deadPID)
		waitDrain(t, "watcher to hand the tasks on", func() bool { return ledgerGone(d) })
		recovered(t, reconnect(t, root))
	})

	t.Run("successor restarts after the predecessor died", func(t *testing.T) {
		root := t.TempDir()
		d := successor(root)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		writeLedger(d, deadPID)
		down.Store(true)
		_ = d.recoverOrphans(ctx, "rt-1") // fails: the server is away
		waitDrain(t, "watcher to hand the tasks on", func() bool { return ledgerGone(d) })
		recovered(t, reconnect(t, root))
	})

	t.Run("ledger stays until the report is stored", func(t *testing.T) {
		root := t.TempDir()
		d := successor(root)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		blocker := filepath.Dir(d.terminalReports.dir) // a file here makes the queue unwritable
		if err := os.MkdirAll(filepath.Dir(blocker), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		writeLedger(d, os.Getppid())
		if err := d.recoverOrphans(ctx, "rt-1"); err != nil {
			t.Fatal(err)
		}
		down.Store(true)
		writeLedger(d, deadPID)
		time.Sleep(5 * drainPollInterval)
		if ledgerGone(d) {
			t.Fatal("ledger removed although no report could be stored")
		}
		if err := os.Remove(blocker); err != nil {
			t.Fatal(err)
		}
		waitDrain(t, "report to be stored", func() bool { return ledgerGone(d) })
		recovered(t, reconnect(t, root))
	})

	t.Run("a result the predecessor already queued wins", func(t *testing.T) {
		root := t.TempDir()
		d := successor(root)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := d.terminalReports.enqueue(terminalTaskReport{kind: terminalTaskReportComplete, taskID: "held", output: "done"}); err != nil {
			t.Fatal(err)
		}
		writeLedger(d, os.Getppid())
		if err := d.recoverOrphans(ctx, "rt-1"); err != nil {
			t.Fatal(err)
		}
		down.Store(true)
		writeLedger(d, deadPID)
		waitDrain(t, "watcher to settle", func() bool { return ledgerGone(d) })
		if got := reconnect(t, root); !strings.Contains(got, "/tasks/held/complete") {
			t.Fatalf("delivered = %s, want the queued completion", got)
		}
	})
}

func TestDrainTimeoutResumesAtDefaultPollWithoutKillingWork(t *testing.T) {
	f := newDrainDaemon(t, t.TempDir(), 2)
	d := f.d
	d.cfg.PollInterval = 30 * time.Second
	d.pollerWakeup = make(chan struct{}, 1)
	d.drainOpts.HandoverTimeout = 20 * time.Millisecond
	d.activeTasks.Add(1)
	d.holdTask("long")
	if res := d.BeginDrain(); res.Status != "draining" {
		t.Fatalf("BeginDrain: %+v", res)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	go d.runBatchPoller(ctx, ctx, newTaskSlotSemaphore(2), d.pollerWakeup, &wg)
	select {
	case <-f.claims:
	case <-time.After(3 * time.Second):
		t.Fatal("no claim after handover timeout with a spare slot at 30s poll")
	}
	if d.Draining() || d.activeTasks.Load() != 1 || f.cancelled.Load() != 0 {
		t.Fatal("timeout must resume claims and preserve the running task")
	}
	if _, err := os.Stat(d.drainLedgerPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ledger: %v", err)
	}
	cancel()
	wg.Wait()
}

func TestDrainTimeoutCannotTakeClaimOwnershipFromSuccessor(t *testing.T) {
	f := newDrainDaemon(t, t.TempDir(), 2)
	d := f.d
	d.drainOpts.HandoverTimeout = 20 * time.Millisecond
	var attempts atomic.Int64
	d.drainOpts.Reacquire = func() error { attempts.Add(1); return errors.New("successor owns lock") }
	d.activeTasks.Add(1)
	d.holdTask("long")
	if res := d.BeginDrain(); res.Status != "draining" {
		t.Fatalf("BeginDrain: %+v", res)
	}
	waitDrain(t, "timeout lock check", func() bool { return attempts.Load() > 0 })
	if !d.Draining() || d.tryEnterClaim() || f.cancelled.Load() != 0 {
		t.Fatal("timeout stole claims or killed work")
	}
	d.activeTasks.Add(-1)
	d.releaseHeldTask("long")
	waitDrain(t, "settled predecessor exit", func() bool { return f.cancelled.Load() == 1 })
}

// Isolated fallback replay: a queue is fed throughout drain and resumption,
// while one old task occupies a slot. No task is cancelled or delivered twice.
func TestDrainTimeoutContinuousQueueAtDefaultPoll(t *testing.T) {
	var mu sync.Mutex
	queue := []string{"long"}
	completed := map[string]int{}
	started := map[string]int{}
	var resumedClaim time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/tasks/claim") {
			var body struct {
				MaxTasks int `json:"max_tasks"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			tasks := []map[string]any{}
			for len(queue) > 0 && len(tasks) < body.MaxTasks {
				id := queue[0]
				queue = queue[1:]
				if id != "long" && resumedClaim.IsZero() {
					resumedClaim = time.Now()
				}
				tasks = append(tasks, map[string]any{"id": id, "runtime_id": "rt-1", "issue_id": "i-" + id, "agent": map[string]any{"name": "a"}})
			}
			json.NewEncoder(w).Encode(map[string]any{"tasks": tasks})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/complete") {
			parts := strings.Split(r.URL.Path, "/")
			completed[parts[len(parts)-2]]++
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	f := &drainFixture{}
	d := newDrainDaemonOn(t, f, t.TempDir(), 2, srv.URL)
	d.cfg.PollInterval = 30 * time.Second
	d.pollerWakeup = make(chan struct{}, 1)
	d.drainOpts.HandoverTimeout = 50 * time.Millisecond
	release := make(chan struct{})
	releaseLong := sync.OnceFunc(func() { close(release) })
	d.runner = taskRunnerFunc(func(ctx context.Context, task Task, _ string, _ int, _ *slog.Logger) (TaskResult, error) {
		mu.Lock()
		started[task.ID]++
		mu.Unlock()
		if task.ID == "long" {
			<-release
		} else {
			time.Sleep(20 * time.Millisecond)
		}
		return TaskResult{Status: "completed"}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	slots := newTaskSlotSemaphore(2)
	// Reserve the spare slot so the poller cannot start another claim after
	// dispatching the long task and before BeginDrain closes the claim barrier.
	spare := <-slots.ch
	pollerDone := make(chan struct{})
	go func() {
		defer close(pollerDone)
		d.runBatchPoller(ctx, ctx, slots, d.pollerWakeup, &wg)
	}()
	stop := sync.OnceFunc(func() {
		cancel()
		releaseLong()
		<-pollerDone
		wg.Wait()
	})
	defer stop()
	waitDrain(t, "long task dispatched and claim finished", func() bool {
		d.claimMu.Lock()
		defer d.claimMu.Unlock()
		return d.activeTasks.Load() == 1 && d.claimsInFlight == 0
	})
	drainAt := time.Now()
	if res := d.BeginDrain(); res.Status != "draining" {
		t.Fatalf("BeginDrain: %+v", res)
	}
	slots.put(spare)
	// Continuously submit before the deadline and after claims resume.
	for i := 0; i < 8; i++ {
		mu.Lock()
		queue = append(queue, fmt.Sprintf("q%d", i))
		mu.Unlock()
		signalPollerWakeup(d.pollerWakeup)
		time.Sleep(15 * time.Millisecond)
	}
	waitDrainWithin(t, 20*time.Second, "queued tasks completed", func() bool { mu.Lock(); defer mu.Unlock(); return len(completed) == 8 })
	waitDrain(t, "completed tasks to release their slots", func() bool { return d.activeTasks.Load() == 1 })
	if f.cancelled.Load() != 0 {
		t.Fatal("long task did not survive timeout")
	}
	releaseLong()
	waitDrain(t, "long task completed", func() bool { mu.Lock(); defer mu.Unlock(); return len(completed) == 9 })
	stop()
	mu.Lock()
	defer mu.Unlock()
	for id, n := range completed {
		if n != 1 || started[id] != 1 {
			t.Fatalf("%s: starts=%d completions=%d", id, started[id], n)
		}
	}
	t.Logf("30s poll, spare slot: drain-to-resumed-claim=%s; tasks=9, each started/completed once; successor gap=N/A (bounded fallback)", resumedClaim.Sub(drainAt))
}

func TestDrainCannotBeAdoptedOrCancelledBySecondRequest(t *testing.T) {
	d := newDrainDaemon(t, t.TempDir(), 2).d
	d.activeTasks.Store(1)
	handler := d.drainHandler()
	call := func(method, id string) (int, map[string]any) {
		req := httptest.NewRequest(method, "/drain", nil)
		req.Header.Set("X-Multica-Drain-ID", id)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	code, first := call(http.MethodPost, "")
	if code != http.StatusOK {
		t.Fatalf("first drain: %d %v", code, first)
	}
	if code, body := call(http.MethodPost, ""); code != http.StatusConflict {
		t.Errorf("second request adopted the first drain: %d %v", code, body)
	}
	if code, body := call(http.MethodDelete, "foreign"); code != http.StatusConflict {
		t.Errorf("foreign request cancelled the drain: %d %v", code, body)
	}
	if d.tryEnterClaim() {
		d.exitClaim()
		t.Error("foreign request reopened claims")
	}
	id, _ := first["drain_id"].(string)
	if id == "" {
		t.Fatal("drain has no owner ID")
	}
	if code, body := call(http.MethodDelete, id); code != http.StatusOK {
		t.Fatalf("owner could not cancel: %d %v", code, body)
	}
}
