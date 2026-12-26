//go:build unix

package updatetx

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestGuardGrantsOneStartOfOneImage(t *testing.T) {
	dir, live := t.TempDir(), filepath.Join(t.TempDir(), "multica")
	d := journalDir(dir)
	if err := os.WriteFile(live, []byte("image"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Guard(dir, live); err != nil {
		t.Fatalf("no open attempt: %v", err)
	}
	if err := Guard(filepath.Join(dir, "gone"), live); !errors.Is(err, ErrBlocked) {
		t.Fatalf("missing state directory: %v", err)
	}
	sha, _ := hashFile(live)
	for name, tc := range map[string]struct {
		grant  string
		starts int
	}{"granted": {sha, 1}, "other image": {"deadbeef", 0}, "not granted": {"", 0}} {
		if err := d.save(&journal{ID: "a1"}, phaseTrial); err != nil {
			t.Fatal(err)
		}
		if tc.grant != "" {
			if err := writeDurable(d.path(grantFile), []byte(tc.grant), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		starts := 0
		for range 3 { // a supervisor retrying
			if err := Guard(dir, live); err == nil {
				starts++
			} else if !errors.Is(err, ErrBlocked) {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if starts != tc.starts {
			t.Errorf("%s: %d starts, want %d", name, starts, tc.starts)
		}
	}
	for _, phase := range []string{phaseSwap, phaseRestore, phaseBlocked} {
		if err := errors.Join(writeDurable(d.path(grantFile), []byte(sha), 0o600), d.save(&journal{ID: "a1"}, phase)); err != nil {
			t.Fatal(err)
		}
		if err := Guard(dir, live); !errors.Is(err, ErrBlocked) {
			t.Errorf("phase %s: %v", phase, err)
		}
	}
	for _, bad := range []string{"", "{", `{"Phase":"unknown"}`} {
		if err := os.WriteFile(d.path(journalFile), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Guard(dir, live); !errors.Is(err, ErrBlocked) {
			t.Errorf("journal %q: %v", bad, err)
		}
	}
}
