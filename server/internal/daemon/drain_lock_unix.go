//go:build unix

package daemon

import (
	"errors"
	"os"
	"syscall"
)

// holdDrainLock marks a draining predecessor as alive for as long as the
// returned file stays open. The kernel drops it when the process exits, and Go
// opens files close-on-exec, so agent processes never inherit it.
func holdDrainLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// drainLockHeld reports whether the predecessor lives. A lock that cannot be
// probed counts as held, so its tasks are never failed by mistake.
func drainLockHeld(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil
}
