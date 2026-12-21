package localenv

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// tailnetRange is where Tailscale assigns node addresses; a bridge listens only there.
var tailnetRange = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

var hostName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ParsePublicHost validates the host other machines reach this daemon at, such as a
// MagicDNS name: no scheme, port or path, never loopback or unspecified. Empty is off.
func ParsePublicHost(raw string) (string, error) {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if host == "" {
		return "", nil
	}
	ip := net.ParseIP(host)
	if (ip == nil && (len(host) > 253 || !hostName.MatchString(host))) || isLoopbackHost(host) ||
		strings.HasSuffix(host, ".localhost") || (ip != nil && ip.IsUnspecified()) {
		return "", fmt.Errorf("%q must be a host name or IP address other machines can reach, without scheme or port", raw)
	}
	return host, nil
}

// isLoopbackHost reports whether a URL host names this machine only.
func isLoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
}

// LoopbackPort returns the explicit port of a loopback URL, or 0.
func LoopbackPort(raw string) int {
	u, err := url.Parse(raw)
	if err != nil || !isLoopbackHost(u.Hostname()) {
		return 0
	}
	port, _ := strconv.Atoi(u.Port())
	return port
}

// RewriteURL points a loopback URL at host, keeping scheme, port, path, query and
// fragment. Other URLs, and every URL when host is empty, are returned unchanged.
func RewriteURL(raw, host string) string {
	u, err := url.Parse(raw)
	if host == "" || err != nil || u.Host == "" || !isLoopbackHost(u.Hostname()) {
		return raw
	}
	switch {
	case u.Port() != "":
		u.Host = net.JoinHostPort(host, u.Port())
	case strings.Contains(host, ":"):
		u.Host = "[" + host + "]"
	default:
		u.Host = host
	}
	return u.String()
}

// ParseTailscaleStatus reads `tailscale status --json` into this node's
// MagicDNS name and its IPv4 tailnet address.
func ParseTailscaleStatus(data []byte) (string, net.IP, error) {
	var st struct {
		BackendState string
		Self         struct {
			DNSName      string
			TailscaleIPs []string
		}
	}
	if err := json.Unmarshal(data, &st); err != nil || st.BackendState != "Running" {
		return "", nil, fmt.Errorf("tailscale is not running (state %q, %v)", st.BackendState, err)
	}
	host, err := ParsePublicHost(st.Self.DNSName)
	for _, s := range st.Self.TailscaleIPs {
		if ip := net.ParseIP(s); ip != nil && tailnetRange.Contains(ip) && err == nil && host != "" {
			return host, ip, nil
		}
	}
	return "", nil, errors.New("tailscale reports no MagicDNS name or IPv4 tailnet address for this machine")
}

// Bridge makes servers that listen on loopback only reachable over the
// tailnet: for each port it listens on the tailnet address alone, never on
// every address, and forwards to the same port on localhost.
type Bridge struct {
	ip     net.IP
	mu     sync.Mutex
	closed bool
	fwds   map[int]*forwarder
}

type forwarder struct {
	ln    net.Listener
	mu    sync.Mutex
	conns map[net.Conn]struct{} // nil once closed
}

// NewBridge returns a bridge listening on ip, which must be a tailnet
// (100.64.0.0/10) address.
func NewBridge(ip net.IP) (*Bridge, error) {
	if ip == nil || ip.To4() == nil || !tailnetRange.Contains(ip) {
		return nil, fmt.Errorf("bridge address %v is not a tailnet address", ip)
	}
	return newBridge(ip), nil
}

func newBridge(ip net.IP) *Bridge { return &Bridge{ip: ip, fwds: make(map[int]*forwarder)} }

// Sync forwards exactly the given ports. A port is claimed only once a server
// answers on it at localhost, so one still starting can bind every address
// itself; one that already does leaves the tailnet address taken. Both retry.
func (b *Bridge) Sync(ports []int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	want := make(map[int]bool, len(ports))
	for _, p := range ports {
		want[p] = !b.closed
	}
	for port, f := range b.fwds {
		if !want[port] || b.closed {
			f.close()
			delete(b.fwds, port)
		}
	}
	for port, ok := range want {
		if _, open := b.fwds[port]; !ok || open || b.closed {
			continue
		}
		target := net.JoinHostPort("localhost", strconv.Itoa(port))
		probe, err := net.DialTimeout("tcp", target, 200*time.Millisecond)
		if err != nil {
			continue
		}
		probe.Close()
		ln, err := net.Listen("tcp", net.JoinHostPort(b.ip.String(), strconv.Itoa(port)))
		if err != nil {
			continue
		}
		f := &forwarder{ln: ln, conns: make(map[net.Conn]struct{})}
		b.fwds[port] = f
		go f.serve(target)
	}
}

// Ports lists the ports currently forwarded.
func (b *Bridge) Ports() []int {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]int, 0, len(b.fwds))
	for p := range b.fwds {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

// Close stops every forwarder and cuts their connections.
func (b *Bridge) Close() {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.Sync(nil)
}

func (f *forwarder) serve(target string) {
	for {
		in, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.pipe(in, target)
	}
}

func (f *forwarder) pipe(in net.Conn, target string) {
	defer in.Close()
	out, err := net.DialTimeout("tcp", target, 5*time.Second)
	if err != nil {
		return
	}
	defer out.Close()
	f.mu.Lock()
	open := f.conns != nil
	if open {
		f.conns[in], f.conns[out] = struct{}{}, struct{}{}
	}
	f.mu.Unlock()
	if !open {
		return
	}
	done := make(chan struct{}, 2)
	go func() { io.Copy(out, in); done <- struct{}{} }()
	go func() { io.Copy(in, out); done <- struct{}{} }()
	<-done
	f.mu.Lock()
	delete(f.conns, in)
	delete(f.conns, out)
	f.mu.Unlock()
}

func (f *forwarder) close() {
	f.ln.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	for c := range f.conns {
		c.Close()
	}
	f.conns = nil
}
