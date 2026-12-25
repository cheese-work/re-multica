//go:build unix

package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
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
