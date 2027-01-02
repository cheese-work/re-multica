package daemon

import (
	"context"
	"fmt"
	"math"
	"time"
)

const (
	// diskPressureCheckInterval is how often free space is read. One statfs
	// call, so it can be far more frequent than a GC cycle.
	diskPressureCheckInterval = time.Minute
	// diskPressureGCMinInterval spaces out the cycles a low disk triggers: a
	// cycle walks every task directory, and the space it frees can lag while
	// removed directories are still being deleted.
	diskPressureGCMinInterval = 10 * time.Minute
	diskPressureStallInterval = 10 * time.Minute
	// diskLowWatermarkMaxPercent bounds the low watermark by the volume's
	// size, so a small disk is not treated as permanently low.
	diskLowWatermarkMaxPercent = 15
	// diskCriticalWatermarkMaxPercent does the same for the default critical
	// watermark. Without it a volume no larger than the default never claims
	// anything.
	diskCriticalWatermarkMaxPercent = 10
)

// effectiveDiskCriticalWatermark returns the free-space level below which
// claiming stops on a volume of totalBytes. Only the default is bounded by the
// volume's size: a level the user set is how much room they want kept free.
func effectiveDiskCriticalWatermark(configured int64, explicit bool, totalBytes int64) int64 {
	if explicit || configured <= 0 || totalBytes <= 0 {
		return configured
	}
	return min(configured, totalBytes/100*diskCriticalWatermarkMaxPercent)
}

// diskClaimResumeWatermark leaves headroom after a pause. Bound the extra
// space on small volumes and keep half the capacity above the stop watermark
// available when an explicit stop watermark is close to the volume size.
func diskClaimResumeWatermark(critical, totalBytes int64) int64 {
	const margin = 10 << 30
	if totalBytes <= 0 {
		return critical + min(margin, math.MaxInt64-critical)
	}
	return critical + min(margin, totalBytes/10, max(0, (totalBytes-critical)/2))
}

// effectiveDiskLowWatermark returns the free-space level that counts as low
// on a volume of totalBytes. It is never below the critical watermark: a daemon
// that stopped claiming for lack of space must also be trying to free some, or
// it could stay stopped while holding plenty it is allowed to remove.
func effectiveDiskLowWatermark(configured, critical, totalBytes int64) int64 {
	if configured <= 0 {
		return 0
	}
	low := configured
	if totalBytes > 0 {
		low = min(low, totalBytes/100*diskLowWatermarkMaxPercent)
	}
	return max(low, critical)
}

// diskPressureLoop watches free space on the volume holding WorkspacesRoot.
// The periodic GC only measures what the daemon stores under that root and
// only every GCInterval, so on its own it cannot see a disk filling up from
// anywhere else, or between two cycles (MUL-12136).
func (d *Daemon) diskPressureLoop(ctx context.Context) {
	if !d.cfg.GCEnabled || (d.cfg.GCDiskLowWatermark <= 0 && d.cfg.GCDiskCriticalWatermark <= 0) {
		return
	}
	ticker := time.NewTicker(diskPressureCheckInterval)
	defer ticker.Stop()
	d.monitorDiskPressure(ctx, ticker.C)
}

func (d *Daemon) monitorDiskPressure(ctx context.Context, ticks <-chan time.Time) {
	// Read once before the first tick, so a daemon started on a full disk does
	// not spend its first minute claiming tasks. Reclaiming waits for the tick:
	// the startup GC cycle is about to run anyway.
	if free, total, ok := d.diskSpace(); ok {
		d.updateDiskClaimPause(free, total)
	}
	var nextPressureGC, gcStartedAt, noProgressSince time.Time
	lastReclaimed := d.diskGCReclaimed.Load()
	type gcResult struct {
		reclaimed int64
		ran       bool
	}
	var gcDone <-chan gcResult
	for {
		select {
		case <-ctx.Done():
			return
		case result := <-gcDone:
			gcDone = nil
			if result.reclaimed > 0 {
				noProgressSince = time.Time{}
			}
			if result.ran {
				nextPressureGC = d.finishDiskPressureGC(gcStartedAt, result.reclaimed)
			}
		case now := <-ticks:
			free, low := d.checkDiskPressure(&nextPressureGC)
			currentReclaimed := d.diskGCReclaimed.Load()
			if low == 0 || lastReclaimed != currentReclaimed {
				noProgressSince = time.Time{}
			}
			lastReclaimed = currentReclaimed
			if low == 0 {
				continue
			}
			if noProgressSince.IsZero() {
				noProgressSince = now
			} else if now.Sub(noProgressSince) >= diskPressureStallInterval {
				d.logger.Warn("gc: disk space remains low without reclaim progress",
					"free_bytes", free, "low_watermark_bytes", low, "duration", now.Sub(noProgressSince))
				noProgressSince = now
			}
			if gcDone != nil {
				d.logger.Info("gc: disk pressure round skipped", "reason", "pressure round already running")
				continue
			}
			if now.Before(nextPressureGC) {
				d.logger.Info("gc: disk pressure round skipped", "reason", "cooldown", "retry_at", nextPressureGC)
				continue
			}
			gcStartedAt = now
			done := make(chan gcResult, 1)
			gcDone = done
			go func() {
				reclaimed, ran := d.runDiskPressureGC(ctx, free, low)
				done <- gcResult{reclaimed: reclaimed, ran: ran}
			}()
		}
	}
}

// checkDiskPressure updates claim admission and returns the sampled free
// space and active cleanup target. A zero target means no pressure was observed.
func (d *Daemon) checkDiskPressure(notBefore *time.Time) (free, low int64) {
	free, total, ok := d.diskSpace()
	if !ok {
		// Unreadable is not the same as full: leave everything as it is.
		return 0, 0
	}
	wasPaused := d.claimsPausedForDisk() != ""
	d.updateDiskClaimPause(free, total)
	paused := d.claimsPausedForDisk() != ""
	if !wasPaused && paused {
		// Claiming just stopped, so a wait set while the disk was merely low no
		// longer applies.
		*notBefore = time.Time{}
	}

	low = d.diskPressureTarget(total)
	if low <= 0 || free >= low {
		return 0, 0
	}
	return free, low
}

func (d *Daemon) diskPressureTarget(total int64) int64 {
	critical := effectiveDiskCriticalWatermark(d.cfg.GCDiskCriticalWatermark, d.cfg.GCDiskCriticalWatermarkSet, total)
	low := effectiveDiskLowWatermark(d.cfg.GCDiskLowWatermark, critical, total)
	if low > 0 && d.claimsPausedForDisk() != "" {
		// Keep reclaiming up to the level that lets claims resume.
		low = max(low, diskClaimResumeWatermark(critical, total))
	}
	return low
}

func (d *Daemon) runDiskPressureGC(ctx context.Context, free, low int64) (reclaimed int64, ran bool) {
	d.logger.Warn("gc: disk space low, reclaiming now",
		"free_bytes", free,
		"low_watermark_bytes", low,
	)
	cache := &gcStats{}
	d.pruneTaskGoCacheWithTarget(ctx, cache, func() int64 {
		currentFree, _, ok := d.diskSpace()
		if !ok {
			return 0
		}
		return max(0, low-currentFree)
	})
	if currentFree, _, ok := d.diskSpace(); ok && currentFree >= low {
		d.logger.Info("gc: disk pressure workspace round skipped", "reason", "disk recovered after cache trim")
		return cache.bytesReclaimed, false
	}
	if !d.acquireDiskPressureGC(ctx) {
		return cache.bytesReclaimed, false
	}
	defer d.gcMu.Unlock()

	// The disk may recover while the periodic round finishes its current
	// work. A fresh sample also accounts for the cache trim and concurrent
	// allocations without relying on logical file sizes.
	currentFree, _, ok := d.diskSpace()
	if !ok || currentFree >= low || ctx.Err() != nil {
		reason := "disk recovered"
		if !ok {
			reason = "disk sample unavailable"
		} else if ctx.Err() != nil {
			reason = "canceled"
		}
		d.logger.Info("gc: disk pressure workspace round skipped", "reason", reason)
		return cache.bytesReclaimed, false
	}
	rc := newGCRunContext(false, d.cfg.GCMaxBytes, nil)
	rc.diskShortfall = low - currentFree
	return cache.bytesReclaimed + d.runGCWithContext(ctx, rc), true
}

// acquireDiskPressureGC asks the periodic round to stop at its cancellation
// checks. It keeps the existing workspace lock until it has left every task
// directory. Explicit manual cleanup keeps ownership and is retried on a tick.
func (d *Daemon) acquireDiskPressureGC(ctx context.Context) bool {
	if d.gcMu.TryLock() {
		return true
	}
	d.periodicGCMu.Lock()
	done := d.periodicGCDone
	if d.periodicGCCancel != nil {
		d.periodicGCCancel()
	}
	d.periodicGCMu.Unlock()
	if done == nil && d.gcMu.TryLock() {
		return true
	}
	if done != nil {
		select {
		case <-ctx.Done():
			d.logger.Info("gc: disk pressure workspace round skipped", "reason", "canceled during handoff")
			return false
		case <-done:
			if d.gcMu.TryLock() {
				return true
			}
		}
	}
	d.logger.Info("gc: disk pressure workspace round skipped", "reason", "workspace GC lock busy")
	return false
}

func (d *Daemon) finishDiskPressureGC(startedAt time.Time, reclaimed int64) time.Time {
	if free, total, ok := d.diskSpace(); ok {
		d.updateDiskClaimPause(free, total)
	}
	if reclaimed == 0 && d.claimsPausedForDisk() == "" {
		// Nothing the daemon owns can be given back yet, so repeating the walk
		// every few minutes would only cost I/O. While claiming is paused it is
		// worth repeating: tasks finish and cache entries become idle.
		return startedAt.Add(max(d.cfg.GCInterval, diskPressureGCMinInterval))
	}
	return startedAt.Add(diskPressureGCMinInterval)
}

func (d *Daemon) diskSpace() (free, total int64, ok bool) {
	probe := d.diskSpaceProbe
	if probe == nil {
		probe = volumeSpace
	}
	free, total, err := probe(d.cfg.WorkspacesRoot)
	if err != nil {
		return 0, 0, false
	}
	return free, total, true
}

// updateDiskClaimPause pauses or resumes claiming for the given free space on a
// volume of total bytes.
func (d *Daemon) updateDiskClaimPause(free, total int64) {
	critical := effectiveDiskCriticalWatermark(d.cfg.GCDiskCriticalWatermark, d.cfg.GCDiskCriticalWatermarkSet, total)
	paused := d.diskClaimPause.Load() != nil
	resume := critical
	if critical > 0 {
		resume = diskClaimResumeWatermark(critical, total)
	}
	if critical <= 0 || (!paused && free >= critical) || free >= resume {
		if paused {
			d.diskClaimPause.Store(nil)
			d.logger.Info("disk space recovered, claiming tasks again", "free_bytes", free)
		}
		return
	}
	reason := fmt.Sprintf("%s free on the workspaces volume, below the %s minimum to resume claiming",
		formatGiB(free), formatGiB(resume))
	d.diskClaimPause.Store(&reason)
	if !paused {
		d.logger.Warn("disk space critically low, not claiming new tasks",
			"free_bytes", free,
			"critical_watermark_bytes", critical,
			"resume_watermark_bytes", resume,
		)
	}
}

// claimsPausedForDisk returns why the daemon is not claiming tasks for lack of
// disk space, or "" while claiming is not paused.
func (d *Daemon) claimsPausedForDisk() string {
	if reason := d.diskClaimPause.Load(); reason != nil {
		return *reason
	}
	return ""
}

func formatGiB(n int64) string {
	return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
}
