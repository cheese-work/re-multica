//go:build !windows

package execenv

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The folders a delivery check makes must carry this process's PID, so that a
// sweep can tell a killed daemon's from one in use. A git wrapper records them.
func TestDeliveryCheckTempFoldersNameTheirOwner(t *testing.T) {
	repo := newTestRepo(t)
	writeFile(t, filepath.Join(repo, "tracked.txt"), "user=old\nctx1\nctx2\nctx3\nagent=old\n")
	gitRun(t, repo, "add", "-A")
	gitRun(t, repo, "commit", "-m", "two independent settings")
	writeFile(t, filepath.Join(repo, "tracked.txt"), "user=NEW\nctx1\nctx2\nctx3\nagent=old\n")
	wt := prepareTurn(t, repo, "MUL-9404", turnOneTask)
	writeFile(t, filepath.Join(wt.Path, "tracked.txt"), "user=NEW\nctx1\nctx2\nctx3\nagent=NEW\n")
	gitRun(t, wt.Path, "add", "-A")
	gitRun(t, wt.Path, "commit", "-m", "work")
	gitRun(t, wt.Path, "reset", "--soft", wt.BaseCommit+"^")
	gitRun(t, wt.Path, "commit", "-m", "squashed")

	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, record := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	writeFile(t, filepath.Join(bin, "git"), fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$* $GIT_INDEX_FILE\" >> '%s'\nexec '%s' \"$@\"\n", record, git))
	if err := os.Chmod(filepath.Join(bin, "git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	if wt.CheckDelivery() == nil {
		t.Fatal("CheckDelivery found nothing to repair")
	}
	if _, err := stagedWorktreeTree(wt.Path); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"multica-repair-check-", "multica-repair-index-"} {
		if !strings.Contains(string(calls), prefix) {
			t.Errorf("no git call used a %s folder", prefix)
		} else if !strings.Contains(string(calls), fmt.Sprintf("%sp%d-", prefix, os.Getpid())) {
			t.Errorf("the %s folder does not name its owner", prefix)
		}
	}
}
