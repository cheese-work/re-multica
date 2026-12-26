package daemon

import (
	"os"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	// DefaultMinFreeMemory is the available memory below which the daemon stops
	// claiming tasks. MULTICA_DAEMON_MIN_FREE_MEMORY overrides it; 0 disables.
	DefaultMinFreeMemory = 4 << 30
	// memoryFloorMaxPercent bounds the floor by the host's size, so a small
	// machine is not treated as permanently low.
	memoryFloorMaxPercent = 10
)

const (
	memoryGateOpen int32 = iota
	memoryGatePaused
	memoryGateUnreadable
)

// hostMemory returns available and total memory in bytes. Only Linux has
// /proc/meminfo, so ok is false everywhere else.
func hostMemory() (available, total int64, ok bool) {
	raw, _ := os.ReadFile("/proc/meminfo")
	return memoryFromMeminfo(string(raw))
}

func memoryFromMeminfo(text string) (available, total int64, ok bool) {
	s := protocol.Resources{}
	parseProc(s, func(name string) string {
		if name != "meminfo" {
			return ""
		}
		return text
	})
	// Presence decides: 0 available is a real reading of an exhausted host.
	free, ok := s["host_memory_available_bytes"]
	return int64(free), int64(s["host_memory_total_bytes"]), ok
}

// memoryPauseReason explains a memory pause for the health endpoint. It reads
// the poller's last decision and probes nothing.
func (d *Daemon) memoryPauseReason() string {
	if d.memoryGate.Load() != memoryGatePaused {
		return ""
	}
	return "available memory on this machine is low"
}

// claimsPausedForMemory reports whether the host is too low on memory to start
// another task. Every task shares the daemon's service cgroup, so an OOM
// killer that acts on it takes all of them down together. Claiming resumes a
// quarter above the floor, so the gate does not flap around it. A reading that
// fails leaves claiming on. It only limits intake: running tasks can still grow.
func (d *Daemon) claimsPausedForMemory() bool {
	if d.cfg.MinFreeMemory <= 0 {
		return false
	}
	probe := d.memoryProbe
	if probe == nil {
		probe = hostMemory
	}
	available, total, ok := probe()
	if !ok {
		if d.memoryGate.Swap(memoryGateUnreadable) != memoryGateUnreadable {
			d.logger.Info("available memory cannot be read, claiming without a memory limit")
		}
		return false
	}
	floor := min(d.cfg.MinFreeMemory, total/100*memoryFloorMaxPercent)
	wasPaused := d.memoryGate.Load() == memoryGatePaused
	paused := available < floor || (wasPaused && available < floor+floor/4)
	state := memoryGateOpen
	if paused {
		state = memoryGatePaused
	}
	d.memoryGate.Store(state)
	switch {
	case paused && !wasPaused:
		d.logger.Warn("available memory low, not claiming new tasks",
			"available_bytes", available, "floor_bytes", floor)
	case !paused && wasPaused:
		d.logger.Info("available memory recovered, claiming tasks again", "available_bytes", available)
	}
	return paused
}
