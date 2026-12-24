//go:build linux || darwin

package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

func TestDaemonStartSweepsRunTemp(t *testing.T) {
	var calls []agent.RunTempSweep
	stubRunTempSweep(t, &calls)
	f := newCrashFixture(t, "sleep 600")
	f.start(t, "crash")
	if len(calls) != 1 || calls[0] != (agent.RunTempSweep{Startup: true}) {
		t.Fatalf("sweep calls at daemon start = %+v, want one startup sweep", calls)
	}
}

// The folders hold credentials, and a draining predecessor can still need its
// own when the next daemon starts.
func TestDaemonStartKeepsCredentialFoldersInUse(t *testing.T) {
	previous := sweepRunTemp
	t.Cleanup(func() { sweepRunTemp = previous })
	sweepRunTemp = agent.SweepRunTemp
	base := t.TempDir()
	t.Setenv("TMPDIR", base) // the real sweep must see only this folder
	exited := exec.Command(os.Args[0], "-test.run=^$")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	live, dead := os.Getppid(), exited.Process.Pid

	wantKept := map[string]bool{}
	folder := func(name string, age time.Duration, kept bool) {
		path := filepath.Join(base, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
		wantKept[path] = kept
	}
	for _, prefix := range []string{"multica-zcode-providers-", "multica-agy-mcp-"} {
		folder(fmt.Sprintf("%sp%d-1", prefix, live), 48*time.Hour, true)
		folder(fmt.Sprintf("%sp%d-2", prefix, dead), 25*time.Hour, false)
		folder(fmt.Sprintf("%sp%d-3", prefix, dead), 23*time.Hour, true)
		folder(prefix+"123456", 48*time.Hour, true) // from before names had a PID
	}

	newCrashFixture(t, "sleep 600").start(t, "crash")

	for path, kept := range wantKept {
		if _, err := os.Stat(path); (err == nil) != kept {
			t.Errorf("%s: kept = %v, want %v (%v)", filepath.Base(path), err == nil, kept, err)
		}
	}
}
