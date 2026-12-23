//go:build linux

package main

import (
	"fmt"
	"strings"
)

// drainSupervisorSafe refuses a drain under our own systemd unit unless
// systemd runs it with KillMode=process: otherwise it kills the successor and
// agent processes left in the cgroup as soon as this process exits. The unit
// file is not evidence, since a drop-in or a missing daemon-reload overrides it.
func drainSupervisorSafe(profile string) error {
	if !daemonUnderOwnSupervisor(profile) {
		return nil
	}
	unit := systemdUnitName(profile)
	out, err := systemctlUser("show", "--property=KillMode", "--value", unit)
	mode := strings.TrimSpace(string(out))
	if err != nil {
		return fmt.Errorf("cannot verify KillMode of %s: %w: %s", unit, err, mode)
	}
	if mode != "process" {
		return fmt.Errorf("%s runs with KillMode=%q, not process; set %s=1, restart the daemon once to rewrite the unit, remove any drop-in that overrides it, run 'systemctl --user daemon-reload', then drain", unit, mode, rollingDrainEnv)
	}
	return nil
}
