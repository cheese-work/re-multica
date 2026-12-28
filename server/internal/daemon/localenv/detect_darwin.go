//go:build darwin

package localenv

import (
	"context"
	"errors"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func listListeners(ctx context.Context) ([]Listener, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// +c 0 keeps full command names; lsof truncates them to nine characters
	// otherwise.
	out, err := lsof(ctx, "-nP", "+c", "0", "-iTCP", "-sTCP:LISTEN", "-FpcDn")
	if err != nil {
		return nil, err
	}
	listeners := parseLsofListeners(out)
	if len(listeners) == 0 {
		return nil, nil
	}
	pids := make([]string, 0, len(listeners))
	seen := make(map[int]bool)
	for _, l := range listeners {
		if !seen[l.PID] {
			seen[l.PID] = true
			pids = append(pids, strconv.Itoa(l.PID))
		}
	}
	out, err = lsof(ctx, "-a", "-d", "cwd", "-Fpn", "-p", strings.Join(pids, ","))
	if err != nil {
		return nil, err
	}
	cwds := parseLsofCwd(out)
	starts := make(map[int]int64)
	for i := range listeners {
		l := &listeners[i]
		l.Cwd = cwds[l.PID]
		if l.socket != "" && l.address.Addr().IsLoopback() {
			if _, ok := starts[l.PID]; !ok {
				starts[l.PID] = bridgeProcessStart(l.PID)
			}
			l.started = starts[l.PID]
			if l.started == 0 {
				l.socket = ""
			}
		}
	}
	return listeners, nil
}

func lsof(ctx context.Context, args ...string) (string, error) {
	return matchOutput(exec.CommandContext(ctx, "lsof", args...))
}

// matchOutput runs cmd for its output. lsof and ps exit 1 when they match
// nothing, which is not an error here.
func matchOutput(cmd *exec.Cmd) (string, error) {
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return string(out), nil
	}
	return string(out), err
}

func bridgeProcessStart(pid int) int64 {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(proc.Proc.P_pid) != pid {
		return 0
	}
	return proc.Proc.P_starttime.Nano()
}

func inspectBridgePeer(ctx context.Context, l Listener, local, remote netip.AddrPort) (listening, accepted bool) {
	out, err := lsof(ctx, "-nP", "-a", "-p", strconv.Itoa(l.PID), "-iTCP:"+strconv.Itoa(l.Port), "-FDn")
	if err != nil || l.started == 0 || bridgeProcessStart(l.PID) != l.started {
		return false, false
	}
	scanLsofSockets(out, func(pid int, _, socket, endpoint string) {
		if pid != l.PID {
			return
		}
		from, to, connected := strings.Cut(endpoint, "->")
		source, _ := netip.ParseAddrPort(from)
		if connected {
			dest, _ := netip.ParseAddrPort(to)
			accepted = accepted || (source == local && dest == remote)
		} else {
			listening = listening || (socket == l.socket && source == l.address)
		}
	})
	return listening, accepted
}
