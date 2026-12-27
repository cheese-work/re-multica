package execenv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/gitguard"
)

// The daemon commits what a run left in its worktree. What the run put there
// must not choose a program for that Git to start (RC-643).
func TestLocalWorktreeIgnoresPlantedPrograms(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script; there is no sandbox on Windows")
	}
	for _, name := range []string{"config.worktree", "git file"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			scripts := t.TempDir()
			script, marker := filepath.Join(scripts, "program"), filepath.Join(scripts, "marker")
			body := "#!/bin/sh\ntouch '" + marker + "'\n"
			for _, file := range []string{script, filepath.Join(scripts, "pre-commit")} {
				writeFile(t, file, body)
				if err := os.Chmod(file, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			config := "[core]\n\tfsmonitor = " + script + "\n\thooksPath = " + scripts +
				"\n\texcludesFile = " + script + "\n[filter \"x\"]\n\tclean = " + script + "\n"

			repo := newTestRepo(t)
			gitRun(t, repo, "config", "extensions.worktreeConfig", "true")
			wt := prepareForTest(t, repo)
			writeFile(t, filepath.Join(wt.Path, "work.txt"), "the run's work\n")
			writeFile(t, filepath.Join(wt.Path, ".gitattributes"), "*.txt filter=x\n")

			if name == "git file" {
				planted := newTestRepo(t)
				f := filepath.Join(planted, ".git", "config")
				writeFile(t, f, readFile(t, f)+config)
				writeFile(t, filepath.Join(wt.Path, ".git"), "gitdir: "+filepath.Join(planted, ".git")+"\n")
				if _, err := wt.Finalize(worktreeTestLogger()); err == nil {
					t.Error("a worktree whose .git names another repository was finalized")
				}
				if _, err := os.Stat(filepath.Join(wt.Path, "work.txt")); err != nil {
					t.Errorf("the run's work was not kept: %v", err)
				}
			} else {
				writeFile(t, filepath.Join(gitRun(t, wt.Path, "rev-parse", "--absolute-git-dir"), "config.worktree"), config)
				if got := userGitExcludesFile(filepath.Join(wt.Path, "sub"), nil); got == script {
					t.Error("the run chose a file for the daemon to read")
				}
				finalizeOK(t, wt)
				if got := gitRun(t, repo, "show", wt.Branch+":work.txt"); !strings.Contains(got, "the run's work") {
					t.Errorf("the run's work was not committed: %q", got)
				}
			}
			if _, err := os.Lstat(marker); !os.IsNotExist(err) {
				t.Errorf("planted program ran (err=%v)", err)
			}
		})
	}
}

// A run can replace its linked worktree's `.git` with a repository of its own.
// Work committed there is not on the branch in the user's repository, so
// Finalize must not report that branch and must keep the checkout (RC-643). A
// task-scoped branch has no delivery record to catch it later.
func TestFinalizeRefusesAnotherRepositoryInTheWorktree(t *testing.T) {
	t.Parallel()
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprintf("committed=%v", committed), func(t *testing.T) {
			t.Parallel()
			repo := newTestRepo(t)
			wt, _ := prepareWithTrash(t, repo)
			if wt.tracksState {
				t.Fatal("the test needs a branch without a delivery record")
			}
			before := gitRun(t, repo, "rev-parse", wt.Branch)

			if err := os.Remove(filepath.Join(wt.Path, ".git")); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(wt.Path, "work.txt"), "the run's work\n")
			gitRun(t, wt.Path, "init", "-b", wt.Branch)
			gitRun(t, wt.Path, "config", "user.name", "Run")
			gitRun(t, wt.Path, "config", "user.email", "run@test.com")
			if committed {
				gitRun(t, wt.Path, "add", "-A")
				gitRun(t, wt.Path, "commit", "-m", "the run's own commit")
			}

			outcome, err := wt.Finalize(worktreeTestLogger())
			if !errors.Is(err, gitguard.ErrRefused) {
				t.Errorf("Finalize error = %v, want a refusal", err)
			}
			if outcome.Branch != "" || outcome.PreservedPath != wt.Path {
				t.Errorf("reported branch %q and preserved path %q, want no branch and %q", outcome.Branch, outcome.PreservedPath, wt.Path)
			}
			if got, err := os.ReadFile(filepath.Join(wt.Path, "work.txt")); err != nil || string(got) != "the run's work\n" {
				t.Errorf("the run's work was not kept: %q, %v", got, err)
			}
			if after := gitRun(t, repo, "rev-parse", wt.Branch); after != before {
				t.Errorf("branch moved from %s to %s", before, after)
			}
			if commits, err := gitTry(t, wt.Path, "rev-list", "--count", "HEAD"); committed != (err == nil && commits == "1") {
				t.Errorf("the daemon committed to the run's repository: %q, %v", commits, err)
			}
		})
	}
}
