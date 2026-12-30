//go:build unix

package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/daemon/updatetx"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func writeUpdatePhase(t *testing.T, dir, phase string) {
	t.Helper()
	body := []byte(fmt.Sprintf(`{"ID":"a1","Phase":%q}`, phase))
	if err := os.WriteFile(filepath.Join(dir, "journal.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func healthOf(t *testing.T, d *Daemon) HealthResponse {
	t.Helper()
	w := httptest.NewRecorder()
	d.healthHandler(time.Now()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health", nil))
	var res HealthResponse
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// A daemon started under an unfinished attempt claims nothing, and proves
// itself only once the server answered a heartbeat for each of its runtimes.
func TestTrialDaemonHoldsClaimsAndAcksAfterServerHeartbeat(t *testing.T) {
	dir := t.TempDir()
	writeUpdatePhase(t, dir, "trial")
	f := newDrainDaemon(t, t.TempDir(), 1)
	d := f.d
	d.updateGate = newUpdateGate(dir)

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.runBatchPoller(ctx, ctx, newTaskSlotSemaphore(1), make(chan struct{}, 1), &wg)
	}()
	defer func() { cancel(); <-done; wg.Wait() }()

	select {
	case <-f.claims:
		t.Fatal("claimed under an unfinished attempt")
	case <-time.After(200 * time.Millisecond):
	}
	if h := healthOf(t, d); h.UpdateAck != nil || h.ClaimsPausedReason == "" {
		t.Fatalf("before a heartbeat: ack=%+v reason=%q", h.UpdateAck, h.ClaimsPausedReason)
	}

	d.handleHeartbeatActions(ctx, "rt-1", &HeartbeatResponse{RuntimeID: "rt-1"})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	want := UpdateAck{AttemptID: "a1", SHA256: fmt.Sprintf("%x", sha256.Sum256(image))}
	if h := healthOf(t, d); h.UpdateAck == nil || *h.UpdateAck != want {
		t.Fatalf("ack = %+v, want %+v", h.UpdateAck, want)
	}

	writeUpdatePhase(t, dir, "committed")
	select {
	case <-f.claims:
	case <-time.After(3 * time.Second):
		t.Fatal("no claim after the attempt committed")
	}
}

// A process that was already running when the attempt opened stops claiming but
// never answers for it, and a journal nobody can read keeps claims held.
func TestPredecessorNeverAcksAndUnreadableJournalHoldsClaims(t *testing.T) {
	dir := t.TempDir()
	d := newDrainDaemon(t, t.TempDir(), 1).d
	d.updateGate = newUpdateGate(dir)
	if !d.tryEnterClaim() {
		t.Fatal("no attempt is open")
	}
	d.exitClaim()

	writeUpdatePhase(t, dir, "swap")
	d.handleHeartbeatActions(context.Background(), "rt-1", &HeartbeatResponse{})
	if d.tryEnterClaim() || healthOf(t, d).UpdateAck != nil {
		t.Fatal("predecessor claimed or acknowledged the attempt")
	}
	if err := os.WriteFile(filepath.Join(dir, "journal.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if d.tryEnterClaim() {
		t.Fatal("claimed beside an unreadable journal")
	}
}

// Liveness of a predecessor is its held lock, not its PID: a reused PID must
// neither keep a dead one alive nor hide a live one.
func TestDrainPeerLivenessIgnoresReusedPID(t *testing.T) {
	root := t.TempDir()
	old, next := newDrainDaemon(t, root, 3), newDrainDaemon(t, root, 3)
	old.d.cfg.ServerBaseURL = next.d.cfg.ServerBaseURL
	old.d.drainPID = os.Getppid()
	old.d.activeTasks.Add(1)
	old.d.holdTask("a")
	if res := old.d.BeginDrain(); res.Status != "draining" {
		t.Fatalf("BeginDrain = %+v", res)
	}
	next.d.drainPID = os.Getppid() // the successor was handed the same PID
	if got := next.d.drainPeerTasks(); len(got) != 1 {
		t.Fatalf("live predecessor hidden by its PID: %v", got)
	}
	next.d.drainPID = 0
	if err := old.d.drainLock.Load().Close(); err != nil { // the predecessor dies
		t.Fatal(err)
	}
	if got := next.d.drainPeerTasks(); got != nil {
		t.Fatalf("dead predecessor kept alive by its reused PID: %v", got)
	}
}

// The helper installs only on a daemon that can acknowledge: it has runtimes and
// the server answered each of them recently.
func TestManagedDaemonReportsWhetherItCanAcknowledge(t *testing.T) {
	dir := t.TempDir()
	d := newDrainDaemon(t, t.TempDir(), 1).d
	d.updateGate = newUpdateGate(dir)
	if h := healthOf(t, d); h.UpdateReady != "" {
		t.Fatal("ready before any server answer")
	}
	d.handleHeartbeatActions(context.Background(), "rt-1", &HeartbeatResponse{})
	if h := healthOf(t, d); h.UpdateReady != dir {
		t.Fatalf("ready = %q", h.UpdateReady)
	}
	d.updateGate.acked["rt-1"] = time.Now().Add(-3 * time.Hour) // the server now refuses it
	if h := healthOf(t, d); h.UpdateReady != "" {
		t.Fatal("ready on a stale answer")
	}
	if got := d.updateGate.ready(nil, time.Minute); got != "" {
		t.Fatal("ready with no runtimes")
	}
}

// Self-exec skips the unit's launch guard and an in-process update skips the
// installation lock.
func TestManagedDaemonNeverRestartsItself(t *testing.T) {
	dir := t.TempDir()
	d := newDrainDaemon(t, t.TempDir(), 1).d
	d.updateGate = newUpdateGate(dir)
	d.cfg.AutoUpdateEnabled, d.cfg.AutoReloadEnabled, d.cfg.CLIVersion = true, true, "v1.0.0"
	done := make(chan struct{})
	go func() { d.autoUpdateLoop(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("auto-update ran on a managed install")
	}
	if d.scheduleRestart("/bin/true", nil) || d.triggerRestart() || d.RestartBinary() != "" {
		t.Fatal("restarted in place") // no attempt is open
	}
}

func TestManagedDaemonRefusesAServerRequestedUpdate(t *testing.T) {
	var report map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&report)
	}))
	defer srv.Close()
	d := newDrainDaemonOn(t, &drainFixture{}, t.TempDir(), 1, srv.URL)
	d.updateGate = newUpdateGate(t.TempDir())
	d.runUpdateFn = func(string) (string, error) {
		t.Fatal("updated a managed install in process")
		return "", nil
	}
	d.handleUpdate(context.Background(), "rt-1", &PendingUpdate{ID: "u1", TargetVersion: "v9.9.9"})
	if report["status"] != "failed" || d.updating.Load() {
		t.Fatalf("report = %v", report)
	}
}

// A second daemon on the same binary, not told it is managed, still has to share
// the installation lock.
func TestDaemonUpdaterTakesTheInstallationLock(t *testing.T) {
	markTestBinary(t)
	d := newDrainDaemon(t, t.TempDir(), 1).d
	d.client = NewClient("http://127.0.0.1:1")
	d.cfg.UpdateSource = "server"
	old := updateViaMirror
	t.Cleanup(func() { updateViaMirror = old })
	updateViaMirror = func(context.Context, string, string, string, time.Duration) (string, error) {
		t.Fatal("wrote over an open attempt")
		return "", nil
	}
	if _, err := d.runUpdate("v9.9.9"); !errors.Is(err, updatetx.ErrPending) {
		t.Fatalf("runUpdate = %v", err)
	}
}

// markTestBinary makes the test binary a managed install with an open attempt.
func markTestBinary(t *testing.T) {
	t.Helper()
	live, err := os.Executable()
	if err == nil {
		live, err = filepath.EvalSymlinks(live)
	}
	if err != nil {
		t.Fatal(err)
	}
	dir, marker := t.TempDir(), live+".update-journal"
	t.Cleanup(func() { os.Remove(marker) })
	writeUpdatePhase(t, dir, "trial")
	if err := errors.Join(os.Chmod(dir, 0o700), os.WriteFile(marker, []byte(dir), 0o600)); err != nil {
		t.Fatal(err)
	}
}

func TestManagedDaemonReportsAServerRestartAsUnavailable(t *testing.T) {
	var reports []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report protocol.RestartReport
		_ = json.NewDecoder(r.Body).Decode(&report)
		reports = append(reports, report.Status)
		json.NewEncoder(w).Encode(protocol.RestartGrant{ID: strings.Repeat("1", 32), Receipt: strings.Repeat("2", 32)})
	}))
	defer api.Close()
	d, _ := newSelfReloadTestDaemon(t, "v1")
	d.client = NewClient(api.URL)
	rid := uuid.NewString()
	d.workspaces = map[string]*workspaceState{"ws": {runtimeIDs: []string{rid}}}
	d.ready.Store(true)
	d.EnableManualRestart(func(context.Context, string) error { return nil }, nil)
	d.updateGate = newUpdateGate(t.TempDir())
	target := filepath.Join(t.TempDir(), "multica")
	writeTestExecutable(t, target, []byte("fixture"))
	resolveSelfExecutable = func() (string, error) { return target, nil }
	d.handleRestart(rid, protocol.PendingRestart{ID: strings.Repeat("1", 32), WorkspaceID: "ws", InstanceID: d.bootID})
	if !slices.Equal(reports, []string{"unavailable"}) || d.pauseClaims || d.updating.Load() {
		t.Fatalf("reports = %v", reports)
	}
}

// The helper's health timeout starts with the unit, so a daemon on trial beats
// at once instead of after its usual jittered interval.
func TestTrialDaemonSendsItsFirstHeartbeatAtOnce(t *testing.T) {
	beats := make(chan struct{}, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "heartbeat") {
			beats <- struct{}{}
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	writeUpdatePhase(t, dir, "trial")
	d := newDrainDaemonOn(t, &drainFixture{}, t.TempDir(), 1, srv.URL)
	d.updateGate = newUpdateGate(dir)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.heartbeatLoop(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-beats:
	case <-time.After(5 * time.Second):
		t.Fatal("no heartbeat within the health timeout")
	}
}

// A claim decided before the journal held claiming can still become a task.
func TestHealthReportsClaimsInFlight(t *testing.T) {
	d := newDrainDaemon(t, t.TempDir(), 1).d
	if !d.tryEnterClaim() {
		t.Fatal("claim refused")
	}
	if got := healthOf(t, d).ClaimsInFlight; got != 1 {
		t.Fatalf("claims_in_flight = %d", got)
	}
}

// The helper saves the journal, then reads claims_in_flight. A claim that read
// the journal first must already be counted. A FIFO pauses it inside that read.
func TestClaimIsCountedBeforeTheJournalIsRead(t *testing.T) {
	d := newDrainDaemon(t, t.TempDir(), 1).d
	dir := t.TempDir()
	d.updateGate = newUpdateGate(dir)
	journal := filepath.Join(dir, "journal.json")
	if err := syscall.Mkfifo(journal, 0o600); err != nil {
		t.Fatal(err)
	}
	entered := make(chan bool, 1)
	go func() { entered <- d.tryEnterClaim() }()
	w, err := os.OpenFile(journal, os.O_WRONLY, 0) // returns once the claim is reading
	if err != nil {
		t.Fatal(err)
	}
	d.claimMu.Lock()
	claims := d.claimsInFlight
	d.claimMu.Unlock()
	w.WriteString(`{"ID":"a1","Phase":"swap"}`)
	w.Close()
	if <-entered {
		t.Fatal("claimed during an update")
	}
	if claims != 1 {
		t.Fatalf("claims in flight while reading the journal = %d, want 1", claims)
	}
	os.Remove(journal) // /health reads it too
	if got := healthOf(t, d).ClaimsInFlight; got != 0 {
		t.Fatalf("claims in flight after the refusal = %d", got)
	}
}

// The helper needs to distinguish a confirmed idle daemon from one with
// unsettled work even if both its task and claim counts are zero.
func TestHealthReportsWorkSettled(t *testing.T) {
	cases := []struct {
		name    string
		pending func(*testing.T, *Daemon) func()
	}{
		{"claim recovery", func(_ *testing.T, d *Daemon) func() {
			d.markClaimRecoveryPending()
			return d.finishClaimRecovery
		}},
		{"pending terminal report", func(t *testing.T, d *Daemon) func() {
			if err := d.terminalReports.enqueue(terminalTaskReport{
				kind: terminalTaskReportComplete, taskID: "finished", output: "done",
			}); err != nil {
				t.Fatal(err)
			}
			d.terminalReportSend = func(context.Context, terminalTaskReport, []time.Duration) error { return nil }
			return func() {
				if pending, delivered := d.replayPendingTerminalReports(t.Context()); pending != 0 || delivered != 1 {
					t.Fatalf("replay: pending=%d, delivered=%d", pending, delivered)
				}
			}
		}},
		{"unreadable terminal queue", func(t *testing.T, d *Daemon) func() {
			dir := d.terminalReports.dir
			if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newDrainDaemon(t, t.TempDir(), 1).d
			d.terminalReports = newTerminalReportStore(Config{WorkspacesRoot: t.TempDir()})
			d.updateGate = newUpdateGate(t.TempDir())
			clear := tc.pending(t, d)
			check := func(want bool) {
				t.Helper()
				w := httptest.NewRecorder()
				d.healthHandler(time.Now()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health", nil))
				var h struct {
					Settled *bool `json:"update_work_settled"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &h); err != nil {
					t.Fatal(err)
				}
				if h.Settled == nil || *h.Settled != want {
					t.Errorf("health = %s, want update_work_settled=%t", w.Body.Bytes(), want)
				}
			}
			check(false)
			clear()
			check(true)
		})
	}
}

func TestManagedSettlementRemembersUnconfirmedTask(t *testing.T) {
	d := newDrainDaemon(t, t.TempDir(), 2).d
	d.updateGate = newUpdateGate(t.TempDir())
	d.holdTask("missing-report")
	d.releaseHeldTask("missing-report")
	d.claimMu.Lock()
	settled := d.workSettledLocked()
	d.claimMu.Unlock()
	if settled {
		t.Fatal("a run without a callback or durable report was treated as settled")
	}
}

func TestManagedDrainVerifiesUnconfirmedWorkAndRejectsSecondRequest(t *testing.T) {
	var status atomic.Value
	status.Store("running")
	checked := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/daemon/tasks/unfinished/status" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": status.Load()})
		select {
		case checked <- struct{}{}:
		default:
		}
	}))
	defer server.Close()
	d := newDrainDaemonOn(t, &drainFixture{}, t.TempDir(), 2, server.URL)
	journal := t.TempDir()
	d.updateGate = newUpdateGate(journal)
	if !d.tryEnterClaim() {
		t.Fatal("could not start a claim before the update")
	}
	d.holdTask("unfinished")
	d.activeTasks.Store(1)
	d.exitClaim()

	req := func(ctx context.Context, method, id string) int {
		r := httptest.NewRequestWithContext(ctx, method, "/update-drain", nil)
		r.Header.Set("X-Multica-Update-Attempt", id)
		r.Header.Set("X-Multica-Daemon-Pid", strconv.Itoa(os.Getpid()))
		w := httptest.NewRecorder()
		d.managedDrainHandler(w, r)
		return w.Code
	}
	writeUpdatePhase(t, journal, "swap")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	first := make(chan int, 1)
	go func() { first <- req(ctx, http.MethodPost, "a1") }()
	waitDrain(t, "daemon accepting the managed attempt", func() bool {
		d.claimMu.Lock()
		defer d.claimMu.Unlock()
		return d.managedDrainID == "a1"
	})
	if got := req(ctx, http.MethodPost, "a1"); got != http.StatusConflict {
		t.Fatalf("second drain returned %d", got)
	}
	if got := req(ctx, http.MethodDelete, "a1"); got != http.StatusMethodNotAllowed || d.tryEnterClaim() {
		t.Fatalf("managed drain reopened claims after DELETE, response %d", got)
	}
	select {
	case <-checked:
		t.Fatal("looked for terminal status while the run was active")
	default:
	}

	// Simulate the run finishing after claims were held, with neither a
	// successful callback nor a durable report.
	d.releaseHeldTask("unfinished")
	d.activeTasks.Store(0)
	select {
	case <-checked:
	case <-ctx.Done():
		t.Fatal("daemon did not check the server for the finished run")
	}
	select {
	case code := <-first:
		t.Fatalf("drain returned %d while the server still had a running task", code)
	default:
	}
	status.Store("completed")
	if code := <-first; code != http.StatusNoContent {
		t.Fatalf("drain returned %d after server settlement", code)
	}
	if d.tryEnterClaim() {
		t.Fatal("daemon admitted another claim before the install finished")
	}
}

func TestManagedDrainTimeoutLeavesRunAndReopensClaimsAfterAbort(t *testing.T) {
	f := newDrainDaemon(t, t.TempDir(), 2)
	d := f.d
	dir := t.TempDir()
	d.updateGate = newUpdateGate(dir)
	d.activeTasks.Store(1)
	d.holdTask("still-running")
	writeUpdatePhase(t, dir, "swap")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/update-drain", nil)
	r.Header.Set("X-Multica-Update-Attempt", "a1")
	r.Header.Set("X-Multica-Daemon-Pid", strconv.Itoa(os.Getpid()))
	w := httptest.NewRecorder()
	d.managedDrainHandler(w, r)
	if w.Code != http.StatusConflict || f.cancelled.Load() != 0 || d.activeTasks.Load() != 1 || len(d.heldTaskIDs()) != 1 || d.tryEnterClaim() {
		t.Fatalf("timed-out drain returned %d or changed its active run/claim gate", w.Code)
	}
	if err := os.Remove(filepath.Join(dir, "journal.json")); err != nil {
		t.Fatal(err)
	}
	if !d.tryEnterClaim() {
		t.Fatal("claims did not reopen when the update transaction aborted")
	}
	d.exitClaim()
}
