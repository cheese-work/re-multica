package daemon

import (
	"fmt"
	"os"
	"path/filepath"
)

const (
	taskScratchEnv     = "MULTICA_SCRATCH_DIR"
	taskScratchRelPath = ".cache/scratch"
)

// prepareTaskScratch creates the default path without following cache links
// left by an earlier run. The ignore file also covers workdirs that become
// repositories after startup.
func prepareTaskScratch(workdir string) (string, error) {
	root, err := os.OpenRoot(workdir)
	if err != nil {
		return "", err
	}
	defer root.Close()

	scratch := filepath.FromSlash(taskScratchRelPath)
	for _, path := range []string{".cache", scratch} {
		if err := root.Mkdir(path, 0o700); err != nil && !os.IsExist(err) {
			return "", err
		}
		info, err := root.Lstat(path)
		if err != nil {
			return "", err
		}
		if !info.IsDir() || info.Mode()&linkedDirModes != 0 {
			return "", fmt.Errorf("%s is not a plain directory", path)
		}
	}
	ignore := filepath.Join(scratch, ".gitignore")
	f, err := root.OpenFile(ignore, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if os.IsExist(err) {
		return filepath.Join(workdir, scratch), nil
	}
	if err != nil {
		return "", err
	}
	_, writeErr := f.WriteString("*\n")
	closeErr := f.Close()
	if writeErr != nil {
		_ = root.Remove(ignore)
		return "", writeErr
	}
	if closeErr != nil {
		_ = root.Remove(ignore)
		return "", closeErr
	}
	return filepath.Join(workdir, scratch), nil
}
