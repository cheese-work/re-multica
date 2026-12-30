package daemon

import (
	"context"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"time"
)

func (d *Daemon) confirmTerminalReport(id string) {
	if d.updateGate == nil {
		return
	}
	d.claimRecoveryMu.Lock()
	delete(d.unconfirmedReports, id)
	d.claimRecoveryMu.Unlock()
}

// The transaction journal already holds new claims, including across a
// daemon restart. A successful drain authorizes only its own attempt on this
// process. The daemon keeps its profile lock and never cancels task contexts.
func (d *Daemon) managedDrainHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id := r.Header.Get("X-Multica-Update-Attempt")
	if d.updateGate == nil || id == "" || r.Header.Get("X-Multica-Daemon-Pid") != strconv.Itoa(os.Getpid()) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	d.claimMu.Lock()
	pending, err := pendingUpdate(d.updateGate.dir)
	_, hasPeer := d.drainPeer()
	if err != nil || pending != id || d.managedDrainID == id || d.pauseClaims ||
		d.updating.Load() || hasPeer {
		d.claimMu.Unlock()
		w.WriteHeader(http.StatusConflict)
		return
	}
	d.managedDrainID = id
	d.claimMu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	d.signalTerminalReportReplay()
	tick := time.NewTicker(drainPollInterval)
	defer tick.Stop()
	for ctx.Err() == nil {
		d.claimMu.Lock()
		settled := d.localWorkSettledLocked(false) && len(d.heldTaskIDs()) == 0
		d.claimMu.Unlock()
		if settled && d.confirmManagedSettlement(ctx) && ctx.Err() == nil {
			// The helper still owns the journal until it installs or aborts.
			if pending, err := pendingUpdate(d.updateGate.dir); err == nil && pending == id {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			break
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	w.WriteHeader(http.StatusConflict)
}

func (d *Daemon) confirmManagedSettlement(ctx context.Context) bool {
	d.claimRecoveryMu.Lock()
	ids := slices.Collect(maps.Keys(d.unconfirmedReports))
	d.claimRecoveryMu.Unlock()
	settled := true
	for _, id := range ids {
		status, err := d.client.GetTaskStatus(ctx, id)
		if shouldInterruptAgent(status, err) {
			d.confirmTerminalReport(id)
		} else {
			settled = false
		}
		if ctx.Err() != nil {
			return false
		}
	}
	return settled
}
