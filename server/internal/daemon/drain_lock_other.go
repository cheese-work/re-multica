//go:build !unix

package daemon

import (
	"errors"
	"os"
)

// Draining is refused off unix, so no ledger ever names a lock here.
func holdDrainLock(string) (*os.File, error) { return nil, errors.New("drain is not supported") }

func drainLockHeld(string) bool { return false }
