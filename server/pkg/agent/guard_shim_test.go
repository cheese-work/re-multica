package agent

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The gh relay must not take a guard shim for the real gh when the variable
// naming the guard directory is gone: the shim would call the relay back.
func TestLookPathSkippingPassesOverGuardShims(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shims only")
	}
	root := t.TempDir()
	guard, real := filepath.Join(root, "guard", "gh"), filepath.Join(root, "real", "gh")
	for path, body := range map[string]string{
		guard: "#!/bin/sh\nexec '/opt/multica' gh-guard -- \"$@\"\n",
		real:  "#!/bin/sh\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	list := filepath.Dir(guard) + string(os.PathListSeparator) + filepath.Dir(real)
	if got := lookPathSkipping(list, "gh", ""); got != real {
		t.Errorf("lookPathSkipping = %q, want %q", got, real)
	}
	t.Setenv("PATH", list)
	if got := lookPathSkipping("", "gh", ""); got != "" {
		t.Errorf("lookPathSkipping without a PATH list = %q, want nothing rather than the shim", got)
	}
}
