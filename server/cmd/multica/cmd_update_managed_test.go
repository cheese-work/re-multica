//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/updatetx"
)

// `multica update` on a managed install must not write over an open attempt.
func TestUpdateRefusesAnOpenManagedAttempt(t *testing.T) {
	live, err := os.Executable()
	if err == nil {
		live, err = filepath.EvalSymlinks(live)
	}
	if err != nil {
		t.Fatal(err)
	}
	dir, marker := t.TempDir(), live+".update-journal"
	t.Cleanup(func() { os.Remove(marker) })
	if err := errors.Join(
		os.Chmod(dir, 0o700),
		os.WriteFile(filepath.Join(dir, "journal.json"), []byte(`{"ID":"a1","Phase":"trial"}`), 0o600),
		os.WriteFile(marker, []byte(dir), 0o600),
	); err != nil {
		t.Fatal(err)
	}
	if err := runUpdate(updateCmd, nil); !errors.Is(err, updatetx.ErrPending) {
		t.Fatalf("runUpdate = %v", err)
	}
}
