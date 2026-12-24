package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// There is no owner check on Windows, and accounts can share a temp dir.
func TestSweepRunTempKeepsEverythingOnWindows(t *testing.T) {
	base := t.TempDir()
	setTestTempDir(t, base)
	path := filepath.Join(base, "multica-mcp-123456")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if got, _ := SweepRunTemp(RunTempSweep{LegacyTTL: 48 * time.Hour}); len(got) != 0 {
		t.Fatalf("swept %v, want nothing", got)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}
