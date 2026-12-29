package daemon

// Rolling drain (RC-188): a drain-only predecessor stops claiming, keeps
// reporting for its tasks, hands the profile lock to a successor and exits once
// they settle. Nothing is killed or migrated. A ledger of its held task IDs
// lets the successor leave those slots free and skip redelivering them.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// DrainOptions connects the drain to the layer that owns the profile lock.
type DrainOptions struct {
	// HandoverTimeout bounds waiting for a successor; defaults to five minutes.
	HandoverTimeout time.Duration
	// Release gives up the profile lock; it refuses an unsafe supervisor.
	Release func() error
	// Reacquire takes the lock back; it fails once a successor holds it.
	Reacquire func() error
}

// DrainResult is the answer of /drain.
type DrainResult struct {
	Status      string `json:"status"` // draining, deferred, resumed or refused
	ActiveTasks int64  `json:"active_tasks"`
	Reason      string `json:"reason,omitempty"`
	DrainID     string `json:"drain_id,omitempty"`
}

type drainLedger struct {
	PID   int      `json:"pid"`
	Tasks []string `json:"tasks"`
	// Lock marks a predecessor that holds the ledger's lock while it lives. A
	// ledger without it was written by an older daemon and is judged by PID.
	Lock bool `json:"lock,omitempty"`
}

var drainPollInterval = 200 * time.Millisecond

func (d *Daemon) EnableDrain(o DrainOptions) { d.drainOpts = o }

func (d *Daemon) selfPID() int {
	if d.drainPID != 0 {
		return d.drainPID // tests run two daemons in one process
	}
	return os.Getpid()
}

// Draining reports that this process is a drain-only predecessor.
func (d *Daemon) Draining() bool { return d.draining.Load() }

func (d *Daemon) drainResult(status, reason string) DrainResult {
	return DrainResult{Status: status, ActiveTasks: d.activeTasks.Load(), Reason: reason}
}

func (d *Daemon) drainLedgerPath() string {
	if dir := daemonStateDir(d.cfg, ".drain"); dir != "" {
		return filepath.Join(dir, "ledger.json")
	}
	return ""
}

// BeginDrain stops claiming and hands the profile to a successor. It defers,
// with claiming still open, whenever a claim is in flight, claim recovery is
// pending or another update owns the barrier: pausing then would stall the
// only path that recovers a claim whose reply was lost.
func (d *Daemon) BeginDrain() DrainResult {
	d.drainMu.Lock()
	defer d.drainMu.Unlock()
	if d.draining.Load() {
		return d.drainResult("refused", "another request owns the drain")
	}
	if d.drainOpts.Release == nil || runtime.GOOS == "windows" || d.drainLedgerPath() == "" {
		return d.drainResult("refused", "rolling drain is not available for this daemon")
	}
	d.claimMu.Lock()
	d.claimRecoveryMu.Lock() // order: claimMu, then claimRecoveryMu
	pending := d.claimRecoveryPending
	d.claimRecoveryMu.Unlock()
	reason := ""
	switch {
	case len(d.drainPeerTasks()) > 0:
		reason = "a predecessor is still draining" // one ledger, one drain at a time
	case d.pauseClaims || d.updating.Load() || d.updateGate.holdReason() != "":
		reason = "another update owns the claim barrier"
	case d.claimsInFlight > 0:
		reason = "a claim is in flight"
	case pending:
		reason = "claim recovery is pending"
	}
	if reason != "" {
		d.claimMu.Unlock()
		return d.drainResult("deferred", reason)
	}
	d.pauseClaims = true
	d.draining.Store(true)
	d.claimMu.Unlock()

	// Ledger first, lock second.
	if err := d.writeDrainLedger(); err != nil {
		d.endDrainLocked()
		return d.drainResult("refused", "write drain ledger: "+err.Error())
	}
	if err := d.drainOpts.Release(); err != nil {
		d.endDrainLocked()
		return d.drainResult("refused", err.Error())
	}
	d.drainID = uuid.NewString()
	d.drainStop = make(chan struct{})
	timeout := d.drainOpts.HandoverTimeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	go d.drainUntilSettled(d.drainStop, timeout)
	d.logger.Info("draining: claims stopped, waiting for tasks to finish", "active_tasks", d.activeTasks.Load())
	res := d.drainResult("draining", "")
	res.DrainID = d.drainID
	return res
}

// CancelDrain restores claiming after a failed handoff; it fails once a
// successor owns the profile or this daemon is exiting.
func (d *Daemon) CancelDrain(id string) DrainResult {
	d.drainMu.Lock()
	defer d.drainMu.Unlock()
	if id == "" || id != d.drainID {
		return d.drainResult("refused", "drain ID does not match")
	}
	return d.cancelDrainLocked()
}

func (d *Daemon) cancelDrainLocked() DrainResult {
	if !d.draining.Load() {
		return d.drainResult("refused", "not draining")
	}
	if d.drainExiting || d.drainOpts.Reacquire == nil {
		return d.drainResult("refused", "drain already settled")
	}
	if err := d.drainOpts.Reacquire(); err != nil {
		return d.drainResult("refused", "profile lock is held by a successor: "+err.Error())
	}
	close(d.drainStop)
	d.endDrainLocked()
	d.logger.Info("drain cancelled: claiming resumed")
	return d.drainResult("resumed", "")
}

func (d *Daemon) endDrainLocked() {
	d.drainID = ""
	d.drainStop = nil
	d.claimMu.Lock()
	d.pauseClaims = false
	d.claimMu.Unlock()
	d.draining.Store(false)
	if p := d.drainLedgerPath(); p != "" {
		_ = os.Remove(p)
	}
	signalPollerWakeup(d.pollerWakeup)
}

// drainUntilSettled keeps the ledger current and exits once nothing is left.
func (d *Daemon) drainUntilSettled(stop <-chan struct{}, timeout time.Duration) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	t := time.NewTicker(drainPollInterval)
	defer t.Stop()
	var last []string
	for {
		select {
		case <-stop:
			return
		case <-deadline.C:
			d.drainMu.Lock()
			// A cancelled drain may already have been replaced by a new one.
			if d.drainStop != stop {
				d.drainMu.Unlock()
				return
			}
			res := d.cancelDrainLocked()
			d.drainMu.Unlock()
			if res.Status == "resumed" {
				d.logger.Warn("drain handover timed out: claiming resumed", "timeout", timeout)
				return
			}
			// A successor holds the lock, or ownership cannot be proven. Keep
			// reporting our tasks; never kill them or create two claim owners.
			d.logger.Warn("drain handover timeout: continuing as predecessor", "reason", res.Reason)
			continue
		case <-t.C:
		}
		d.drainMu.Lock()
		if d.drainStop != stop {
			d.drainMu.Unlock()
			return
		}
		held := d.heldTaskIDs()
		if !slices.Equal(held, last) {
			last = held
			if err := d.writeDrainLedger(); err != nil {
				d.logger.Warn("drain ledger update failed", "error", err)
			}
		}
		if len(held) > 0 || d.activeTasks.Load() > 0 {
			d.drainMu.Unlock()
			continue
		}
		if stats, err := d.terminalReports.stats(); err != nil || stats.PendingCount > 0 {
			d.drainMu.Unlock()
			continue
		}
		d.drainExiting = true
		d.drainMu.Unlock()
		_ = os.Remove(d.drainLedgerPath())
		d.logger.Info("drain settled: exiting, runtimes stay registered for the successor")
		if d.cancelFunc != nil {
			d.cancelFunc()
		}
		return
	}
}

func (d *Daemon) heldTaskIDs() []string {
	d.claimRecoveryMu.Lock()
	defer d.claimRecoveryMu.Unlock()
	ids := make([]string, 0, len(d.heldTasks))
	for id := range d.heldTasks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (d *Daemon) writeDrainLedger() error {
	path := d.drainLedgerPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if d.drainLock.Load() == nil {
		f, err := holdDrainLock(path + ".lock")
		if err != nil {
			return err
		}
		d.drainLock.Store(f)
	}
	body, err := json.Marshal(drainLedger{PID: d.selfPID(), Tasks: d.heldTaskIDs(), Lock: true})
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// drainPeer reads the ledger left by another process, alive or not.
func (d *Daemon) drainPeer() (drainLedger, bool) {
	var l drainLedger
	path := d.drainLedgerPath()
	if path == "" {
		return l, false
	}
	body, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(body, &l) != nil {
		return l, false
	}
	if l.Lock {
		return l, d.drainLock.Load() == nil // holding it makes the ledger ours
	}
	return l, l.PID != d.selfPID()
}

func (d *Daemon) drainPeerAlive(l drainLedger) bool {
	if l.Lock {
		return drainLockHeld(d.drainLedgerPath() + ".lock")
	}
	return pidAlive(l.PID)
}

// drainPeerTasks returns the task IDs a live drain-only predecessor still holds.
func (d *Daemon) drainPeerTasks() []string {
	if l, ok := d.drainPeer(); ok && d.drainPeerAlive(l) {
		return l.Tasks
	}
	return nil
}

// recoverOrphans has the server fail what a previous process left on a runtime.
// That includes whatever a live predecessor is still running on it, so the call
// is skipped then. Any ledger is watched, also a dead one: its task IDs must
// outlive an outage that makes the call below fail.
func (d *Daemon) recoverOrphans(ctx context.Context, runtimeID string) error {
	if l, ok := d.drainPeer(); ok {
		if d.drainWatching.CompareAndSwap(false, true) {
			go d.watchDrainPeer(d.recoveryContext())
		}
		if d.drainPeerAlive(l) {
			return nil
		}
	}
	return d.client.RecoverOrphans(ctx, runtimeID)
}

// watchDrainPeer fails exactly the predecessor's tasks, for the server to retry,
// if it dies before settling them. The reports go to the durable terminal queue,
// and the ledger stays until all are stored. A settled drain has no ledger.
func (d *Daemon) watchDrainPeer(ctx context.Context) {
	defer d.drainWatching.Store(false)
	t := time.NewTicker(drainPollInterval)
	defer t.Stop()
	warned := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		l, ok := d.drainPeer()
		if !ok {
			return
		}
		if d.drainPeerAlive(l) {
			continue
		}
		if err := d.queuePeerRecovery(l.Tasks); err != nil {
			if !warned {
				d.logger.Warn("store predecessor recovery failed; keeping the drain ledger", "error", err)
				warned = true
			}
			continue
		}
		_ = os.Remove(d.drainLedgerPath())
		d.signalTerminalReportReplay()
		return
	}
}

// queuePeerRecovery stores a fail report per task. A report already queued is
// the predecessor's own result and wins over it.
func (d *Daemon) queuePeerRecovery(taskIDs []string) error {
	var errs []error
	for _, id := range taskIDs {
		err := d.terminalReports.enqueue(terminalTaskReport{
			kind: terminalTaskReportFail, taskID: id,
			errorMessage: "daemon exited while draining", failureReason: "runtime_recovery",
		})
		if err == nil {
			continue
		}
		if _, statErr := os.Stat(filepath.Join(d.terminalReports.dir, terminalReportFileName(id))); statErr != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func pidAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil || pid <= 1 {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

func (d *Daemon) drainHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var res DrainResult
		switch r.Method {
		case http.MethodPost:
			res = d.BeginDrain()
		case http.MethodDelete:
			res = d.CancelDrain(r.Header.Get("X-Multica-Drain-ID"))
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if res.Status == "deferred" || res.Status == "refused" {
			w.WriteHeader(http.StatusConflict)
		}
		json.NewEncoder(w).Encode(res)
	}
}
