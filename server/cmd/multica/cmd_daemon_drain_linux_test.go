//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The unit file is not what systemd runs: a drop-in or a missing daemon-reload
// can leave KillMode at control-group while the file says process.
func TestDrainReleaseTrustsOnlyEffectiveKillMode(t *testing.T) {
	const profile = "drain-killmode-test"
	mkProfiles(t, profile)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path, err := systemdUnitPath(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[Service]\nKillMode=process\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	origSupervisor, origSystemctl := daemonUnderOwnSupervisor, systemctlUser
	daemonUnderOwnSupervisor = func(string) bool { return true }
	t.Cleanup(func() { daemonUnderOwnSupervisor, systemctlUser = origSupervisor, origSystemctl })

	for name, tc := range map[string]struct {
		out  string
		err  error
		safe bool
	}{
		"effective process":          {out: "process\n", safe: true},
		"drop-in wins over the file": {out: "control-group\n"},
		"mixed":                      {out: "mixed\n"},
		"user manager unreachable":   {out: "process\n", err: errors.New("exit status 1")},
		"empty answer":               {out: ""},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			systemctlUser = func(args ...string) ([]byte, error) {
				asked = args
				return []byte(tc.out), tc.err
			}
			lock, err := acquireDaemonProfileLock(profile, false)
			if err != nil {
				t.Fatal(err)
			}
			err = daemonDrainOptions(profile, &lock).Release()
			released := lock == nil
			if lock != nil {
				lock.Close()
			}
			if (err == nil) != tc.safe || released != tc.safe {
				t.Fatalf("Release = %v, released = %v; want safe = %v", err, released, tc.safe)
			}
			if want := []string{"show", "--property=KillMode", "--value", systemdUnitName(profile)}; !slices.Equal(asked, want) {
				t.Fatalf("systemctl args = %q, want %q", asked, want)
			}
		})
	}
}
