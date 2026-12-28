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
	out, err := lsof(ctx, "-nP", "+c", "0", "-iTCP", "-sTCP:LISTEN", "-Fpcfdn")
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

func (r bridgeRoute) inspectPeer(ctx context.Context, local, remote netip.AddrPort) (listening, accepted bool) {
	pids := make([]string, 0, len(r.owners))
	for _, owner := range r.owners {
		pids = append(pids, strconv.Itoa(owner.pid))
	}
	out, err := lsof(ctx, "-nP", "-a", "-p", strings.Join(pids, ","), "-iTCP:"+strconv.Itoa(int(r.address.Port())), "-Ffdn")
	if err != nil {
		return false, false
	}
	listeners, peers := make(map[int]bool), make(map[int]bool)
	scanLsofSockets(out, func(pid int, _, socket, endpoint string) {
		from, to, connected := strings.Cut(endpoint, "->")
		source, _ := netip.ParseAddrPort(from)
		if connected {
			dest, _ := netip.ParseAddrPort(to)
			if source == local && dest == remote {
				peers[pid] = true
			}
		} else if socket == r.socket && source == r.address {
			listeners[pid] = true
		}
	})
	for _, owner := range r.owners {
		if listeners[owner.pid] && owner.started != 0 && bridgeProcessStart(owner.pid) == owner.started {
			listening = true
			accepted = accepted || peers[owner.pid]
		}
	}
	return listening, accepted
}
