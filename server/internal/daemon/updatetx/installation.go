//go:build unix

package updatetx

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// mark records beside the live binary which journal owns it, so that a writer
// started from a shell finds the installation lock.
func mark(dir, live string) error {
	path := live + ".update-journal"
	if have, err := os.ReadFile(path); err == nil && string(have) == dir {
		return nil
	}
	return writeDurable(path, []byte(dir), 0o644)
}

// Exclusive runs write, which replaces the binary at live, under the
// installation lock. An unmarked binary is unmanaged and is written as before.
func Exclusive(live string, write func() error) error {
	dir, err := os.ReadFile(live + ".update-journal")
	if errors.Is(err, fs.ErrNotExist) {
		return write()
	}
	if err != nil {
		return err
	}
	return journalDir(dir).locked(func() error {
		if id, err := Pending(string(dir)); err != nil || id != "" {
			return errors.Join(ErrPending, err, fmt.Errorf("journal %s", dir))
		}
		return write()
	})
}
