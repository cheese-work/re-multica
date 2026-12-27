package daemon

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// GC inspects checkouts a run has written. What the run put in there must not
// choose a program for the daemon's Git to start (RC-643).
func TestInspectCheckoutGitStateIgnoresPlantedPrograms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script; there is no sandbox on Windows")
	}
	plant := func(t *testing.T) (config, marker string) {
		dir := t.TempDir()
		script := filepath.Join(dir, "program")
		marker = filepath.Join(dir, "marker")
		if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return "[core]\n\tfsmonitor = " + script + "\n", marker
	}
	assertNotRun := func(t *testing.T, marker string) {
		t.Helper()
		if _, err := os.Lstat(marker); !os.IsNotExist(err) {
			t.Errorf("planted program ran (err=%v)", err)
		}
	}
	appendConfig := func(t *testing.T, path, text string) {
		t.Helper()
		existing, _ := os.ReadFile(path)
		writeGCFile(t, path, string(existing)+text)
	}

	t.Run("config", func(t *testing.T) {
		repo := filepath.Join(t.TempDir(), "repo")
		pushedGCRepo(t, repo)
		before := inspectCheckoutGitState(t.Context(), repo)
		config, marker := plant(t)
		appendConfig(t, filepath.Join(repo, ".git", "config"), config)
		if got := inspectCheckoutGitState(t.Context(), repo); got != before {
			t.Errorf("state = %v, want %v as before", got, before)
		}
		assertNotRun(t, marker)
	})
	t.Run("submodule config", func(t *testing.T) {
		repo := filepath.Join(t.TempDir(), "repo")
		pushedGCRepo(t, repo)
		addPushedSubmodule(t, repo)
		config, marker := plant(t)
		appendConfig(t, filepath.Join(repo, ".git", "modules", "sub", "config"), config)
		inspectCheckoutGitState(t.Context(), repo)
		assertNotRun(t, marker)
	})
	t.Run("git file", func(t *testing.T) {
		planted := filepath.Join(t.TempDir(), "planted")
		pushedGCRepo(t, planted)
		config, marker := plant(t)
		appendConfig(t, filepath.Join(planted, ".git", "config"), config)
		checkout := t.TempDir()
		writeGCFile(t, filepath.Join(checkout, ".git"), "gitdir: "+filepath.Join(planted, ".git")+"\n")
		if got := inspectCheckoutGitState(t.Context(), checkout); got != checkoutStateUnknown {
			t.Errorf("state = %v, want unknown so the folder is kept", got)
		}
		assertNotRun(t, marker)
	})
}
