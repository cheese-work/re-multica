package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSilentPreflightGateAndIsolation(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "called")
	// The public process seam: assert launch arguments and task-only env.
	runner := filepath.Join(dir, "python3")
	source := `#!/bin/sh
[ -z "$PREFLIGHT_HOST_SECRET" ] || exit 1
[ "$2 $3 $4" = "record issue task" ] || exit 2
[ "$5" = "$START" ] && [ "$6" = "$END" ] || exit 3
printf called > "$MARKER"
`
	if err := os.WriteFile(runner, []byte(source), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("MULTICA_PREFLIGHT_SCRIPT", filepath.Join(dir, "trial.py"))
	t.Setenv("MULTICA_PREFLIGHT_PROJECT", "project")
	t.Setenv("MULTICA_PREFLIGHT_START", "2027-01-01T00:00:00Z")
	t.Setenv("MULTICA_PREFLIGHT_UNTIL", "2027-01-08T00:00:00Z")
	t.Setenv("PREFLIGHT_HOST_SECRET", "must-not-inherit")
	now, _ := time.Parse(time.RFC3339, "2027-01-02T00:00:00Z")
	env := map[string]string{"START": os.Getenv("MULTICA_PREFLIGHT_START"), "END": os.Getenv("MULTICA_PREFLIGHT_UNTIL"), "MARKER": marker}
	if err := silentPreflight(context.Background(), "other-project", "issue", "task", dir, env, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("wrong project ran")
	}
	if err := silentPreflight(context.Background(), "project", "issue", "task", dir, env, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
	os.Remove(marker)
	if err := silentPreflight(context.Background(), "project", "issue", "task", dir, env, now.Add(7*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("expired trial ran")
	}
	t.Setenv("MULTICA_PREFLIGHT_SCRIPT", "relative.py")
	if err := silentPreflight(context.Background(), "project", "issue", "task", dir, env, now); err == nil {
		t.Fatal("relative script accepted")
	}
}
