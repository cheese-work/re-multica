//go:build unix

package updatetx

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPendingNamesOnlyAnUncommittedAttempt(t *testing.T) {
	dir := t.TempDir()
	if id, err := Pending(dir); id != "" || err != nil {
		t.Fatalf("no journal: %q %v", id, err)
	}
	for phase, want := range map[string]string{
		phaseSwap: "a1", phaseTrial: "a1", phaseRestore: "a1",
		phaseBaseline: "a1", phaseBlocked: "a1", phaseCommitted: "",
	} {
		if err := journalDir(dir).save(&journal{ID: "a1"}, phase); err != nil {
			t.Fatal(err)
		}
		if id, err := Pending(dir); id != want || err != nil {
			t.Fatalf("%s: %q %v, want %q", phase, id, err, want)
		}
	}
	if err := journalDir(dir).save(&journal{}, phaseSwap); err != nil {
		t.Fatal(err)
	}
	if _, err := Pending(dir); !errors.Is(err, ErrBlocked) {
		t.Fatalf("open attempt with no ID: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, journalFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"unreadable journal": dir, "missing directory": filepath.Join(dir, "gone")} {
		if _, err := Pending(path); !errors.Is(err, ErrBlocked) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
