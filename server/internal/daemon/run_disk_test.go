package daemon

import (
	"io"
	"log/slog"
	"sync"
	"testing"
)

func TestDiskAdmissionConcurrentClaims(t *testing.T) {
	const critical = 20 << 30
	d := &Daemon{
		cfg:    Config{GCDiskCriticalWatermark: critical, GCDiskCriticalWatermarkSet: true},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		diskSpaceProbe: func(string) (int64, int64, error) {
			return critical + (3 << 30), 512 << 30, nil
		},
	}
	start := make(chan struct{})
	claims := make(chan []*runDiskReservation, 2)
	var callers sync.WaitGroup
	for range 2 {
		callers.Go(func() {
			<-start
			claims <- d.reserveRunDisk(diskModeOn, 1)
		})
	}
	close(start)
	callers.Wait()
	close(claims)
	var held []*runDiskReservation
	for leases := range claims {
		held = append(held, leases...)
	}
	if len(held) != 1 {
		t.Fatalf("admitted %d concurrent claims, want 1", len(held))
	}
	d.releaseRunDisk(held[0])
	if next := d.reserveRunDisk(diskModeOn, 1); len(next) != 1 {
		t.Fatalf("admitted %d claims after release, want 1", len(next))
	}
}
