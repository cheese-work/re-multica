package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The managed gh proxy sits behind the guard shim on PATH. Picking the shim as
// the real gh would send every call round the two of them.
func TestResolveRealGHExecutablePassesOverGuardShims(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shims only")
	}
	root := t.TempDir()
	guardDir, realDir := filepath.Join(root, "guard"), filepath.Join(root, "real")
	for _, dir := range []string{guardDir, realDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeGHFixture(t, filepath.Join(guardDir, "gh"), "#!/bin/sh\nexec '/opt/multica' gh-guard -- \"$@\"\n")
	writeGHFixture(t, filepath.Join(realDir, "gh"), "#!/bin/sh\n")
	t.Setenv("PATH", guardDir+string(os.PathListSeparator)+realDir)
	t.Setenv("MULTICA_GH_REAL_BIN", "")
	for _, explicit := range []string{"", filepath.Join(guardDir, "gh")} {
		t.Setenv("MULTICA_REAL_GH_PATH", explicit)
		if got, want := resolveRealGHExecutable(), filepath.Join(realDir, "gh"); got != want {
			t.Errorf("MULTICA_REAL_GH_PATH=%q: resolveRealGHExecutable = %q, want %q", explicit, got, want)
		}
	}
}
