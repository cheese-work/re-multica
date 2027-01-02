//go:build linux

package localenv

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func listListeners(ctx context.Context) ([]Listener, error) {
	inodes := make(map[string]netip.AddrPort)
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		if data, err := os.ReadFile(f); err == nil {
			parseProcNetTCP(string(data), inodes)
		}
	}
	if len(inodes) == 0 {
		return nil, nil
	}
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var listeners []Listener
	for _, p := range procs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		pid, err := strconv.Atoi(p.Name())
		if err != nil {
			continue
		}
		base := filepath.Join("/proc", p.Name())
		fds, err := os.ReadDir(filepath.Join(base, "fd"))
		if err != nil {
			continue
		}
		var owned []Listener
		for _, fd := range fds {
			inode := socketInode(base, fd.Name())
			if addr, ok := inodes[inode]; ok {
				owned = append(owned, Listener{PID: pid, Port: int(addr.Port()), address: addr, socket: inode})
			}
		}
		if len(owned) == 0 {
			continue
		}
		stat, _ := os.ReadFile(filepath.Join(base, "stat"))
		var started int64
		if end := strings.LastIndexByte(string(stat), ')'); end >= 0 {
			fields := strings.Fields(string(stat[end+1:]))
			if len(fields) > 19 {
				started, _ = strconv.ParseInt(fields[19], 10, 64)
			}
		}
		cwd, _ := os.Readlink(filepath.Join(base, "cwd"))
		comm, _ := os.ReadFile(filepath.Join(base, "comm"))
		for _, l := range owned {
			l.Cwd, l.Command, l.started = cwd, strings.TrimSpace(string(comm)), started
			listeners = append(listeners, l)
		}
	}
	return listeners, nil
}

func socketInode(base, fd string) string {
	link, err := os.Readlink(filepath.Join(base, "fd", fd))
	if err != nil || !strings.HasPrefix(link, "socket:[") {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")
}

func (r bridgeRoute) inspectPeer(ctx context.Context, local, remote netip.AddrPort) (listening, accepted bool) {
	var peer string
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		scanProcTCP(string(data), func(fields []string) {
			switch {
			case fields[3] == "0A" && fields[9] == r.socket:
				listening = procAddress(fields[1]) == r.address
			case fields[3] == "01" && procAddress(fields[1]) == local && procAddress(fields[2]) == remote:
				peer = fields[9]
			}
		})
	}
	if !listening {
		return false, false
	}
	listening = false
	for _, owner := range r.owners {
		if ctx.Err() != nil {
			return false, false
		}
		base := filepath.Join("/proc", strconv.Itoa(owner.pid))
		fds, err := os.ReadDir(filepath.Join(base, "fd"))
		if err != nil {
			continue
		}
		holdsListener, holdsPeer := false, false
		for _, fd := range fds {
			inode := socketInode(base, fd.Name())
			holdsListener = holdsListener || inode == r.socket
			holdsPeer = holdsPeer || (peer != "" && inode == peer)
		}
		if holdsListener && holdsPeer {
			return true, true
		}
		listening = listening || holdsListener
	}
	return listening, false
}
