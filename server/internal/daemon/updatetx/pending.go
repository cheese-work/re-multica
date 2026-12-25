//go:build unix

package updatetx

import (
	"fmt"
	"os"
)

// Pending returns the ID of the attempt that is not committed yet, or "" when
// none is open. The daemon claims nothing while one is, and an error means the
// journal cannot be trusted, which holds claims too.
func Pending(dir string) (string, error) {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: no journal directory: %v", ErrBlocked, err)
	}
	j, err := journalDir(dir).load()
	if err != nil || j == nil || j.Phase == phaseCommitted {
		return "", err
	}
	return j.ID, nil
}
