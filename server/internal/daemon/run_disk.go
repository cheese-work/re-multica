package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const (
	runDiskDefault = 3 << 30
	runDiskLimit   = 5 << 30
	runDiskSamples = 64
)

type diskMode string

const (
	diskModeOff diskMode = "off"
	diskModeLog diskMode = "log"
	diskModeOn  diskMode = "on"
)

func runDiskMode(key string) diskMode {
	switch mode := diskMode(os.Getenv(key)); mode {
	case diskModeOff, diskModeOn:
		return mode
	default:
		return diskModeLog
	}
}

type runDiskReservation struct {
	expected   int64
	written    int64
	unreadable bool
}

type runDiskSample struct {
	peakGrowth int64
	lowerBound bool
}

type runDiskAdmission struct {
	mu                sync.Mutex
	active            map[*runDiskReservation]struct{}
	history           []runDiskSample
	refused           bool
	unavailableLogged bool
}

func (d *Daemon) reserveRunDisk(mode diskMode, wanted int) []*runDiskReservation {
	if mode == diskModeOff {
		return make([]*runDiskReservation, wanted)
	}
	a := &d.runDisk
	a.mu.Lock()
	defer a.mu.Unlock()

	expected := int64(runDiskDefault)
	expectedLowerBound := false
	if len(a.history) >= 8 {
		history := slices.Clone(a.history)
		slices.SortStableFunc(history, func(a, b runDiskSample) int { return cmp.Compare(a.peakGrowth, b.peakGrowth) })
		sample := history[(9*len(history)+9)/10-1]
		expected = max(1<<20, sample.peakGrowth)
		expectedLowerBound = sample.lowerBound
	}
	count := wanted
	free, total, ok := d.diskSpace()
	var outstanding int64
	for lease := range a.active {
		outstanding += max(0, lease.expected-lease.written)
		ok = ok && !lease.unreadable
	}
	critical := effectiveDiskCriticalWatermark(d.cfg.GCDiskCriticalWatermark, d.cfg.GCDiskCriticalWatermarkSet, total)
	if ok {
		a.unavailableLogged = false
		fits := int(min(int64(count), max(0, free-critical-outstanding)/expected))
		if fits != count && (!a.refused || fits > 0) {
			d.logger.Warn("run disk budget limits new claims", "mode", mode, "requested", count, "fits", fits,
				"free_bytes", free, "remaining_reserved_bytes", outstanding, "expected_bytes_per_run", expected,
				"estimate_lower_bound", expectedLowerBound, "stop_watermark_bytes", critical)
		}
		if mode == diskModeOn {
			count = fits
		}
		a.refused = fits == 0
	} else {
		if !a.unavailableLogged {
			d.logger.Warn("run disk budget unavailable; using existing claim policy")
			a.unavailableLogged = true
		}
		a.refused = false
	}
	if a.active == nil {
		a.active = make(map[*runDiskReservation]struct{})
	}
	leases := make([]*runDiskReservation, count)
	for i := range leases {
		lease := &runDiskReservation{expected: expected}
		a.active[lease] = struct{}{}
		leases[i] = lease
	}
	return leases
}

func (d *Daemon) releaseRunDisk(lease *runDiskReservation) {
	if lease == nil {
		return
	}
	d.runDisk.mu.Lock()
	delete(d.runDisk.active, lease)
	d.runDisk.mu.Unlock()
}

func (d *Daemon) runDiskClaimPaused() bool {
	if runDiskMode("MULTICA_DAEMON_DISK_RESERVATION") != diskModeOn {
		return false
	}
	d.runDisk.mu.Lock()
	defer d.runDisk.mu.Unlock()
	return d.runDisk.refused
}

type runDiskContextKey struct{}

type runDiskWatch struct {
	lease   *runDiskReservation
	cancel  context.CancelCauseFunc
	newRoot string
}

type runDiskLimitError struct {
	bytes int64
	limit int64
	root  string
}

func (e *runDiskLimitError) Error() string {
	return fmt.Sprintf("run folder reached %s (limit %s); workspace kept at %q", formatGiB(e.bytes), formatGiB(e.limit), e.root)
}

func runDiskLimitCause(ctx context.Context) *runDiskLimitError {
	var limit *runDiskLimitError
	errors.As(context.Cause(ctx), &limit)
	return limit
}

func (d *Daemon) watchRunDisk(ctx context.Context, root string, limit int64, log *slog.Logger) func() {
	scan := runDiskScan{maxEntries: maxDiskUsageEntriesPerTask}
	stop := d.watchRunDiskWithMeasure(ctx, root, limit, log, func(ctx context.Context, path string, deadline time.Time) (dirFootprint, error) {
		return scan.next(ctx, path, deadline)
	})
	return sync.OnceFunc(func() {
		stop()
		scan.close()
	})
}

func (d *Daemon) watchRunDiskWithMeasure(ctx context.Context, root string, limit int64, log *slog.Logger, measure func(context.Context, string, time.Time) (dirFootprint, error)) func() {
	watch, _ := ctx.Value(runDiskContextKey{}).(runDiskWatch)
	mode := runDiskMode("MULTICA_DAEMON_RUN_FOLDER_LIMIT")
	rel, err := filepath.Rel(d.cfg.WorkspacesRoot, root)
	if watch.cancel == nil || root == "" || err != nil || rel == "." || !filepath.IsLocal(rel) ||
		(watch.lease == nil && mode == diskModeOff) {
		return func() {}
	}
	sampleCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		var baseline, peak, peakAllocated int64
		haveBaseline := root == watch.newRoot
		reportedLimit := false
		haveMeasurement := false
		lowerBound := false
		var reusedCeiling int64
		truncationLogged := false
		measurementFailed := false
		sample := func(measureCtx context.Context, canStop bool) {
			size, err := measure(measureCtx, root, time.Now().Add(2*time.Second))
			complete := err == nil && !size.truncated
			lowerBound = lowerBound || !complete
			if err == nil {
				haveMeasurement = true
				peakAllocated = max(peakAllocated, size.physicalBytes)
				if complete && !haveBaseline {
					// A reused folder can start for cleanup, even when finding its
					// initial footprint takes more than one bounded pass.
					baseline, haveBaseline = size.physicalBytes, true
					if baseline >= limit {
						reusedCeiling = baseline
					}
				}
				if haveBaseline {
					peak = max(peak, size.physicalBytes-baseline)
				}
			}
			if watch.lease != nil {
				d.runDisk.mu.Lock()
				watch.lease.unreadable = err != nil
				// A bounded partial scan cannot establish net growth. Keep the full
				// reservation until a complete sample can account for written bytes.
				watch.lease.written = 0
				if complete {
					watch.lease.written = max(0, size.physicalBytes-baseline)
				}
				d.runDisk.mu.Unlock()
			}
			if err != nil {
				if measureCtx.Err() == nil && !measurementFailed {
					log.Warn("run folder size unavailable", "error", err)
					measurementFailed = true
				}
				return
			}
			measurementFailed = false
			if size.truncated && !truncationLogged {
				log.Warn("run folder scan budget exhausted", "sampled_bytes", size.physicalBytes)
			}
			truncationLogged = size.truncated
			if complete && size.physicalBytes < limit {
				reusedCeiling = 0
			}
			atLimit := size.physicalBytes >= limit && size.physicalBytes > reusedCeiling
			if mode != diskModeOff && haveBaseline && atLimit && !reportedLimit {
				reportedLimit = true
				log.Warn("run folder limit reached", "mode", mode, "allocated_bytes", size.physicalBytes, "limit_bytes", limit)
				if mode == diskModeOn && canStop {
					watch.cancel(&runDiskLimitError{bytes: size.physicalBytes, limit: limit, root: root})
				}
			}
		}
		sample(sampleCtx, true)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for sampleCtx.Err() == nil {
			select {
			case <-sampleCtx.Done():
			case <-ticker.C:
				sample(sampleCtx, true)
			}
		}
		if watch.lease != nil {
			final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			sample(final, false)
			d.runDisk.mu.Lock()
			defer d.runDisk.mu.Unlock()
			sample := runDiskSample{peakGrowth: peak, lowerBound: lowerBound || reportedLimit || !haveBaseline}
			if haveMeasurement && haveBaseline {
				if len(d.runDisk.history) == runDiskSamples {
					d.runDisk.history = d.runDisk.history[1:]
				}
				d.runDisk.history = append(d.runDisk.history, sample)
			}
			log.Info("run disk sample", "reserved_bytes", watch.lease.expected, "peak_growth_bytes", peak,
				"peak_allocated_bytes", peakAllocated, "lower_bound", sample.lowerBound,
				"baseline_known", haveBaseline, "limit_reached", reportedLimit)
		}
	}()
	return func() {
		stop()
		<-done
	}
}
