package daemon

import (
	"fmt"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// sweepRunTemp is replaced in tests, which must not touch the real temp dir.
var sweepRunTemp = agent.SweepRunTemp

// sweepRunTempAtStart must run before this daemon starts any run.
func (d *Daemon) sweepRunTempAtStart() {
	removed, legacyKept := sweepRunTemp(agent.RunTempSweep{Startup: true, LegacyTTL: d.cfg.GCTaskTempLegacyTTL})
	if len(removed) > 0 {
		d.logger.Info("removed temp folders of stopped daemons", "count", len(removed))
	}
	if legacyKept > 0 {
		d.logger.Info("temp folders of older daemons left in place", "count", legacyKept,
			"hint", "set MULTICA_GC_TASK_TEMP_LEGACY_TTL to reclaim them on age")
	}
}

// sweepRunTempForReport is the same sweep for `multica daemon gc`.
func (d *Daemon) sweepRunTempForReport(report *ManualGCReport) {
	leftovers, _ := sweepRunTemp(agent.RunTempSweep{DryRun: report.DryRun, LegacyTTL: d.cfg.GCTaskTempLegacyTTL})
	for _, leftover := range leftovers {
		report.record(ManualGCItem{
			Path:       leftover.Path,
			Action:     "remove_run_temp",
			Reason:     fmt.Sprintf("left by a daemon, unchanged for %dh", int(leftover.Age/time.Hour)),
			Bytes:      leftover.Bytes,
			AgeSeconds: int64(leftover.Age / time.Second),
		})
	}
}
