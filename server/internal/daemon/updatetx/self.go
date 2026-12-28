package updatetx

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/multica-ai/multica/server/internal/selfexec"
)

var resolveSelf = selfexec.Resolve // a variable for tests

func self() (string, error) {
	live, err := resolveSelf()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(live); err == nil {
		live = resolved
	}
	return live, nil
}

// SelfJournal is the journal directory of the update helper that owns the
// running executable, or "" when none does.
func SelfJournal() (string, error) {
	live, err := self()
	if err != nil {
		return "", err
	}
	dir, err := os.ReadFile(live + ".update-journal")
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(dir)), err
}

// ExclusiveSelf is Exclusive on the running executable. It also reports whether
// an update helper owns that executable.
func ExclusiveSelf(write func() error) (managed bool, err error) {
	live, err := self()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(live + ".update-journal")
	return err == nil, Exclusive(live, write)
}
