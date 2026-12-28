//go:build linux || darwin

package agent

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A run that starts processes without end, such as a script that calls itself,
// takes the host's or the service's whole task limit, and every other run then
// fails to create a thread. So one run scope may hold only so many processes.
//
// ponytail: a periodic count, which stops a run that grows over minutes but not
// an instant fork bomb; a cgroup per run is the step up if that is ever needed.

// runScopeLimitEnv sets the most processes one run may have; 0 turns it off.
const runScopeLimitEnv = "MULTICA_AGENT_MAX_PROCESSES"

const defaultRunScopeLimit = 1000

var runScopeLimitInterval = 5 * time.Second

func runScopeLimit() int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(runScopeLimitEnv))); err == nil && n >= 0 {
		return n
	}
	return defaultRunScopeLimit
}

// watchLimit ends the run once it holds more than limit processes. It returns
// when the leader exits or the scope is dropped.
func (s *runScope) watchLimit(limit int, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for range ticker.C {
		if s.exited.Load() || lookupRunScope(s.cmd) != s {
			return
		}
		procs, err := s.scan(false)
		if err != nil || len(procs) <= limit {
			continue
		}
		reason := fmt.Sprintf("Multica stopped this run: it had %d processes, over the limit of %d (%s)", len(procs), limit, runScopeLimitEnv)
		s.overLimit.Store(&reason)
		s.logger.Error(reason, "runtime_pid", s.leader.PID)
		s.cancelled.Store(true)
		// The leader goes first so it starts nothing more. The rest is stopped
		// here too: a detached child holding the leader's stdout keeps the
		// backend reading, so it would never reach the reap that stops it.
		s.signalLeaderGroup(syscall.SIGKILL)
		s.stop(false, false)
		return
	}
}

// limitError names the limit in the exit error of a run it ended.
func (s *runScope) limitError(err error) error {
	reason := s.overLimit.Load()
	if reason == nil {
		return err
	}
	if err == nil {
		return fmt.Errorf("%s", *reason)
	}
	return fmt.Errorf("%s: %w", *reason, err)
}
