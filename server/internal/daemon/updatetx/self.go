package updatetx

import (
	"os"
	"path/filepath"
)

// ExclusiveSelf is Exclusive on the running executable. It also reports whether
// an update helper owns that executable.
func ExclusiveSelf(write func() error) (managed bool, err error) {
	live, err := os.Executable()
	if err != nil {
		return false, err
	}
	if resolved, err := filepath.EvalSymlinks(live); err == nil {
		live = resolved
	}
	_, err = os.Stat(live + ".update-journal")
	return err == nil, Exclusive(live, write)
}
