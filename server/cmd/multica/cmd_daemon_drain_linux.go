//go:build linux

package main

import (
	"fmt"
	"os"
	"strings"
)

// drainSupervisorSafe refuses a drain under our own systemd unit unless it
// uses KillMode=process: otherwise systemd kills the successor, which shares
// the cgroup, as soon as this process exits.
func drainSupervisorSafe(profile string) error {
	if !daemonUnderOwnSupervisor(profile) {
		return nil
	}
	path, err := systemdUnitPath(profile)
	if err == nil {
		var body []byte
		if body, err = os.ReadFile(path); err == nil && strings.Contains(string(body), "KillMode=process") {
			return nil
		}
	}
	return fmt.Errorf("the systemd unit lacks KillMode=process; set %s=1, restart the daemon once to rewrite the unit, then drain", rollingDrainEnv)
}
