//go:build unix

package updatetx

import (
	"os"
	"path/filepath"
	"testing"
)

// Some launch environments do not report the executable path.
func TestExclusiveSelfUsesTheResolvedExecutable(t *testing.T) {
	live := filepath.Join(t.TempDir(), "multica")
	if err := os.WriteFile(live+".update-journal", []byte(t.TempDir()), 0o600); err != nil {
		t.Fatal(err)
	}
	old := resolveSelf
	t.Cleanup(func() { resolveSelf = old })
	resolveSelf = func() (string, error) { return live, nil }
	if managed, _ := ExclusiveSelf(func() error { return nil }); !managed {
		t.Fatal("ignored the resolved executable")
	}
}
