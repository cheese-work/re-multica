package daemon

// A managed install updates through the helper in updatetx. Until that helper
// commits an attempt, the daemon claims nothing, and the daemon it started for
// the attempt proves on /health which image the server is talking to (RC-190).

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"
	"time"
)

// UpdateAck is what the helper compares with the attempt it is verifying.
type UpdateAck struct {
	AttemptID string `json:"attempt_id"`
	SHA256    string `json:"sha256"`
}

// updateGate is nil on an unmanaged install; every method then does nothing.
type updateGate struct {
	dir  string
	boot UpdateAck // set only when this process started under an open attempt

	mu    sync.Mutex
	acked map[string]time.Time // last server answer per runtime since this start
}

func newUpdateGate(dir string) *updateGate {
	if dir == "" {
		return nil
	}
	g := &updateGate{dir: dir, acked: map[string]time.Time{}}
	// An unreadable journal or image leaves boot empty: no acknowledgement, so
	// the helper restores the previous release.
	if id, err := pendingUpdate(dir); err == nil && id != "" {
		if sum, err := hashRunningImage(); err == nil {
			g.boot = UpdateAck{AttemptID: id, SHA256: sum}
		}
	}
	return g
}

// holdReason says why claiming is held for an update, or "".
func (g *updateGate) holdReason() string {
	if g == nil {
		return ""
	}
	switch id, err := pendingUpdate(g.dir); {
	case err != nil:
		return "the update journal cannot be read"
	case id != "":
		return "update attempt " + id + " is not committed"
	}
	return ""
}

func (g *updateGate) serverAnswered(runtimeID string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.acked[runtimeID] = time.Now()
}

// ack is nil until the server has answered for every registered runtime.
func (g *updateGate) ack(runtimeIDs []string) *UpdateAck {
	if g == nil || g.boot.AttemptID == "" || len(runtimeIDs) == 0 {
		return nil
	}
	if id, err := pendingUpdate(g.dir); err != nil || id != g.boot.AttemptID {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, id := range runtimeIDs {
		if g.acked[id].IsZero() {
			return nil
		}
	}
	ack := g.boot
	return &ack
}

func hashRunningImage() (string, error) {
	path := "/proc/self/exe" // the running image, even if the file was replaced
	if runtime.GOOS != "linux" {
		var err error
		if path, err = os.Executable(); err != nil {
			return "", err
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

// ready names the journal this daemon obeys while the server has recently
// answered for every runtime. Without that, a new release could not
// acknowledge either, so the helper must not install one.
func (g *updateGate) ready(runtimeIDs []string, fresh time.Duration) string {
	if g == nil || len(runtimeIDs) == 0 {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, id := range runtimeIDs {
		if time.Since(g.acked[id]) > fresh {
			return ""
		}
	}
	return g.dir
}

// claimsPausedReason is why nothing is being claimed, for /health.
func (d *Daemon) claimsPausedReason() string {
	if reason := d.updateGate.holdReason(); reason != "" {
		return reason
	}
	if reason := cmp.Or(d.claimsPausedForDisk(), d.memoryPauseReason()); reason != "" {
		return reason
	}
	if d.runDiskClaimPaused() {
		return "insufficient disk space for another run after accounting for outstanding reservations"
	}
	return ""
}
