//go:build !linux

package main

import "fmt"

// drainSupervisorSafe: only a daemon without our own supervisor may drain off
// Linux, since launchd and the Windows entries kill the successor with it.
func drainSupervisorSafe(profile string) error {
	if daemonUnderOwnSupervisor(profile) {
		return fmt.Errorf("rolling drain under this supervisor is not supported")
	}
	return nil
}
