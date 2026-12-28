package repocache

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A run owns the files in its checkout. These tests change the ones Git trusts
// and check that a later checkout neither starts the program they name nor
// writes through the links they contain (RC-643). Everything stays in
// temporary folders; the program only creates a marker file.

// plantProgram returns a script and the marker file it creates.
func plantProgram(t *testing.T) (script, marker string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script; there is no sandbox on Windows")
	}
	dir := t.TempDir()
	script, marker = filepath.Join(dir, "program"), filepath.Join(dir, "marker")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, marker
}

func assertMissing(t *testing.T, path, message string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s: %s exists (err=%v)", message, path, err)
	}
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func programConfig(script string) string {
	return "[core]\n\tfsmonitor = " + script + "\n\thooksPath = " + filepath.Dir(script) +
		"\n[filter \"planted\"]\n\tclean = " + script + "\n\tsmudge = " + script + "\n"
}

func gitDirOf(t *testing.T, checkout string) string {
	t.Helper()
	out, err := runGitOutput("-C", checkout, "rev-parse", "--absolute-git-dir")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func (f *existingCheckoutFixture) again(fresh bool) (*WorktreeResult, error) {
	return f.cache.CreateWorktree(WorktreeParams{
		WorkspaceID: "ws-1", RepoURL: f.source, WorkDir: f.workDir, AgentName: "Agent",
		TaskID: secondTaskID, IsolatedGitMetadata: f.isolated, Fresh: fresh,
		GitIdentity: &GitIdentityConfig{
			AuthorName: "Bot", AuthorEmail: "bot@example.com",
			CoAuthorTrailer: "Co-authored-by: Person <person@example.com>", CredentialHelperURL: "http://127.0.0.1:1/credential",
		},
	})
}

func TestCheckoutIgnoresPlantedConfig(t *testing.T) {
	t.Parallel()
	for _, mode := range checkoutModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			script, marker := plantProgram(t)
			f := newExistingCheckoutFixture(t, mode.isolated)
			first := f.checkout(t, firstTaskID, false)
			gitDir := gitDirOf(t, first.Path)
			name := "config.worktree"
			if mode.isolated {
				name = "config"
			}
			appendTo(t, filepath.Join(gitDir, name), programConfig(script))
			appendTo(t, filepath.Join(first.Path, ".gitattributes"), "* filter=planted\n")
			hook, err := os.ReadFile(script)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(script), "post-checkout"), hook, 0o755); err != nil {
				t.Fatal(err)
			}

			if _, err := f.again(true); err != nil {
				t.Fatalf("checkout with planted settings must still work: %v", err)
			}
			assertMissing(t, marker, "planted program ran")
		})
	}
}

func TestCheckoutRefusesPlantedGitFile(t *testing.T) {
	t.Parallel()
	script, marker := plantProgram(t)
	f := newExistingCheckoutFixture(t, false)
	first := f.checkout(t, firstTaskID, false)

	// A registration the run made for itself: a copy of the real one that
	// still names the shared clone, so Git accepts it.
	planted := t.TempDir()
	real := gitDirOf(t, first.Path)
	for _, name := range []string{"HEAD", "index", "gitdir"} {
		if err := os.WriteFile(filepath.Join(planted, name), []byte(readFile(t, filepath.Join(real, name))), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	appendTo(t, filepath.Join(planted, "commondir"), filepath.Dir(filepath.Dir(real))+"\n")
	appendTo(t, filepath.Join(planted, "config.worktree"), programConfig(script))
	if err := os.WriteFile(filepath.Join(first.Path, ".git"), []byte("gitdir: "+planted+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := f.again(true)
	assertMissing(t, marker, "planted program ran")
	if err == nil {
		t.Error("a checkout whose .git file names another repository was accepted")
	}
}

func TestCheckoutDoesNotWriteThroughPlantedLinks(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need a privilege on Windows")
	}
	for _, mode := range checkoutModes {
		for _, name := range []string{commitTrailerFileName + ".tmp", credentialHelperFileName + ".tmp", "info/exclude", "hooks"} {
			if name == "hooks" && !mode.isolated {
				continue // the shared clone's hooks are not writable by a run
			}
			t.Run(mode.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				f := newExistingCheckoutFixture(t, mode.isolated)
				first := f.checkout(t, firstTaskID, false)
				outside := filepath.Join(t.TempDir(), "outside")
				written := outside
				if name == "hooks" {
					if err := os.Mkdir(outside, 0o755); err != nil {
						t.Fatal(err)
					}
					written = filepath.Join(outside, "prepare-commit-msg")
				}
				link := filepath.Join(gitDirOf(t, first.Path), name)
				if err := os.RemoveAll(link); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, link); err != nil {
					t.Fatal(err)
				}

				_, err := f.again(true) // may refuse; must not write
				t.Logf("checkout: %v", err)
				assertMissing(t, written, "wrote through a planted link")
			})
		}
	}
}

func TestCheckoutRefusesALinkAtItsPath(t *testing.T) {
	t.Parallel()
	for _, mode := range checkoutModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			f := newExistingCheckoutFixture(t, mode.isolated)
			outside := t.TempDir()
			if err := os.Symlink(outside, filepath.Join(f.workDir, repoNameFromURL(f.source))); err != nil {
				t.Skip(err)
			}
			if _, err := f.again(false); err == nil {
				t.Error("checked out through a planted link")
			}
			if entries, err := os.ReadDir(outside); err != nil || len(entries) > 0 {
				t.Errorf("wrote outside: %v, %v", entries, err)
			}
		})
	}
}
