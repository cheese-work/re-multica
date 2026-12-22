package daemon

// Rolling drain (RC-188). `multica daemon drain` turns the running daemon into
// a drain-only predecessor: it stops claiming, keeps heartbeating and reporting
// for the tasks it already owns, hands the profile lock to a successor and
// exits once those tasks and their terminal reports are settled. Nothing is
// killed and nothing is migrated. The successor claims immediately, so a long
// task never delays new work.
//
// The pair shares one host capacity through a small ledger of the
// predecessor's held task IDs: the successor leaves that many slots free and
// never asks the server to redeliver a task the predecessor still holds.

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"time"
)

// DrainOptions connects the drain to the CLI layer that owns the profile lock.
type DrainOptions struct {
	// Release gives up the profile lock so a successor can start. It also
	// refuses a supervisor that would kill the successor with this process.
	Release func() error
	// Reacquire takes the lock back; it fails once a successor holds it.
	Reacquire func() error
}

// DrainResult is the answer of /drain.
type DrainResult struct {
	Status      string `json:"status"` // draining, deferred, resumed or refused
	ActiveTasks int64  `json:"active_tasks"`
	Reason      string `json:"reason,omitempty"`
}

type drainLedger struct {
	PID   int      `json:"pid"`
	Tasks []string `json:"tasks"`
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
		return d.drainResult("draining", "")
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
	case d.pauseClaims || d.updating.Load():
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

	// Ledger first, lock second: the successor can only start after both.
	if err := d.writeDrainLedger(); err != nil {
		d.endDrainLocked()
		return d.drainResult("refused", "write drain ledger: "+err.Error())
	}
	if err := d.drainOpts.Release(); err != nil {
		d.endDrainLocked()
		return d.drainResult("refused", err.Error())
	}
	d.drainStop = make(chan struct{})
	go d.drainUntilSettled(d.drainStop)
	d.logger.Info("draining: claims stopped, waiting for tasks to finish", "active_tasks", d.activeTasks.Load())
	return d.drainResult("draining", "")
}

// CancelDrain restores claiming after a failed handoff. It fails once the
// successor owns the profile or this daemon has started to exit.
func (d *Daemon) CancelDrain() DrainResult {
	d.drainMu.Lock()
	defer d.drainMu.Unlock()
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

// endDrainLocked clears the drain state and reopens claiming.
func (d *Daemon) endDrainLocked() {
	d.claimMu.Lock()
	d.pauseClaims = false
	d.claimMu.Unlock()
	d.draining.Store(false)
	if p := d.drainLedgerPath(); p != "" {
		_ = os.Remove(p)
	}
	signalPollerWakeup(d.pollerWakeup)
}

// drainUntilSettled keeps the ledger current and exits the daemon, without
// cancelling anything, once no task, held ID or terminal report is left.
func (d *Daemon) drainUntilSettled(stop <-chan struct{}) {
	t := time.NewTicker(drainPollInterval)
	defer t.Stop()
	var last []string
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		held := d.heldTaskIDs()
		if !slices.Equal(held, last) {
			last = held
			if err := d.writeDrainLedger(); err != nil {
				d.logger.Warn("drain ledger update failed", "error", err)
			}
		}
		if len(held) > 0 || d.activeTasks.Load() > 0 {
			continue
		}
		if stats, err := d.terminalReports.stats(); err != nil || stats.PendingCount > 0 {
			continue
		}
		d.drainMu.Lock()
		select {
		case <-stop:
			d.drainMu.Unlock()
			return
		default:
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
	body, err := json.Marshal(drainLedger{PID: d.selfPID(), Tasks: d.heldTaskIDs()})
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// drainPeerTasks returns the task IDs a live drain-only predecessor still
// holds. A ledger of this process or of a dead one counts for nothing.
func (d *Daemon) drainPeerTasks() []string {
	path := d.drainLedgerPath()
	if path == "" {
		return nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var l drainLedger
	if json.Unmarshal(body, &l) != nil || l.PID == d.selfPID() || !pidAlive(l.PID) {
		return nil
	}
	return l.Tasks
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
			res = d.CancelDrain()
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
