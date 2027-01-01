package localenv

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// tailnetRange is where Tailscale assigns node addresses; a bridge listens only there.
var tailnetRange = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// numericTail matches a last label browsers parse as an IPv4 part (127.1, 0x7f).
var hostName, numericTail = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`),
	regexp.MustCompile(`(^|\.)(0x[0-9a-f]*|[0-9]+)$`)

// ParsePublicHost validates the host other machines reach this daemon at, such as a
// MagicDNS name: no scheme, port or path, never loopback or unspecified. Empty is off.
func ParsePublicHost(raw string) (string, error) {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if host == "" {
		return "", nil
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		if ip := net.ParseIP(host[1 : len(host)-1]); ip != nil && strings.Contains(host, ":") {
			host = host[1 : len(host)-1]
		}
	}
	ip := net.ParseIP(host)
	if (ip == nil && (len(host) > 253 || !hostName.MatchString(host) || numericTail.MatchString(host))) || isLoopbackHost(host) ||
		strings.HasSuffix(host, ".localhost") || (ip != nil && ip.IsUnspecified()) {
		return "", fmt.Errorf("%q must be a host name or IP address other machines can reach, without scheme or port", raw)
	}
	return host, nil
}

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
	u.Host = strings.TrimSuffix(net.JoinHostPort(host, u.Port()), ":")
	return u.String()
}

// ParseTailscaleStatus reads `tailscale status --json` into this node's MagicDNS name and IPv4.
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

// Bridge makes loopback-only servers reachable over the tailnet: per port it listens on
// the tailnet address alone, never every address, and forwards to localhost.
type Bridge struct {
	certificate atomic.Pointer[tls.Certificate]
	ip          net.IP
	mu          sync.Mutex
	closed      bool
	fwds        map[int]*forwarder
}

type forwarder struct {
	tlsEnabled bool
	route      bridgeRoute
	ln         net.Listener
	mu         sync.Mutex
	conns      map[net.Conn]struct{} // nil once closed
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

// SetCertificate selects TLS for HTTP previews on the next Sync. Renewals keep
// existing forwarders and connections. A nil certificate selects plain HTTP.
func (b *Bridge) SetCertificate(cert *tls.Certificate) {
	b.certificate.Store(cert)
}

// PublicURL reports HTTPS only for an HTTP route with an active TLS listener
// and a certificate that covers the advertised host.
func (b *Bridge) PublicURL(raw, host string) string {
	u, err := url.Parse(raw)
	cert := b.certificate.Load()
	if err == nil && cert != nil && cert.Leaf.VerifyHostname(host) == nil && u.Scheme == "http" {
		b.mu.Lock()
		f := b.fwds[LoopbackPort(raw)]
		if f != nil && f.tlsEnabled && f.route.host == u.Host {
			u.Scheme = "https"
			raw = u.String()
		}
		b.mu.Unlock()
	}
	return RewriteURL(raw, host)
}

// BridgeTarget pins a reported preview URL to the listeners found for its environment.
type BridgeTarget struct {
	URL       string
	Listeners []Listener
}

type bridgeOwner struct {
	pid     int
	started int64
}

type bridgeRoute struct {
	address netip.AddrPort
	socket  string
	owners  []bridgeOwner
	host    string
	scheme  string
}

func (r bridgeRoute) equal(other bridgeRoute) bool {
	return r.address == other.address && r.socket == other.socket &&
		r.host == other.host && r.scheme == other.scheme && slices.Equal(r.owners, other.owners)
}

func routeFor(target BridgeTarget) bridgeRoute {
	u, err := url.Parse(target.URL)
	port := LoopbackPort(target.URL)
	if err != nil || port <= 0 || (u.Scheme != "http" && u.Scheme != "https") {
		return bridgeRoute{}
	}
	host := u.Hostname()
	explicit, _ := netip.ParseAddr(host)
	route := bridgeRoute{host: u.Host, scheme: u.Scheme}
	ambiguous := false
	for _, l := range target.Listeners {
		addr := l.address.Addr()
		if l.Port != port || l.socket == "" || !addr.IsLoopback() {
			continue
		}
		local := strings.EqualFold(host, "localhost") && (addr == netip.IPv6Loopback() || addr.String() == "127.0.0.1")
		if addr != explicit.Unmap() && !local {
			continue
		}
		if route.socket == "" || (addr.Is4() && route.address.Addr().Is6()) {
			route.address, route.socket, route.owners = l.address, l.socket, nil
			ambiguous = false
		}
		if l.address != route.address {
			continue
		}
		if l.socket != route.socket {
			ambiguous = true
			continue
		}
		route.owners = append(route.owners, bridgeOwner{l.PID, l.started})
	}
	if ambiguous {
		return bridgeRoute{}
	}
	slices.SortFunc(route.owners, func(a, b bridgeOwner) int {
		return cmp.Or(cmp.Compare(a.pid, b.pid), cmp.Compare(a.started, b.started))
	})
	route.owners = slices.Compact(route.owners)
	return route
}

// Sync makes only verified loopback web previews reachable on the tailnet.
func (b *Bridge) Sync(targets []BridgeTarget) {
	b.mu.Lock()
	defer b.mu.Unlock()
	want := make(map[int]bridgeRoute, len(targets))
	for _, target := range targets {
		r := routeFor(target)
		port := int(r.address.Port())
		if port == 0 || b.closed {
			continue
		}
		if other, ok := want[port]; ok && !other.equal(r) {
			r = bridgeRoute{} // one tailnet port cannot select between environments
		}
		want[port] = r
	}
	certAvailable := b.certificate.Load() != nil
	for port, f := range b.fwds {
		if !f.route.equal(want[port]) || f.tlsEnabled != (certAvailable && f.route.scheme == "http") {
			f.close()
			delete(b.fwds, port)
		}
	}
	for port, r := range want {
		if b.fwds[port] != nil || !r.address.IsValid() || !r.servesWeb() {
			continue
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(b.ip.String(), strconv.Itoa(port)))
		if err != nil {
			continue
		}
		tlsEnabled := certAvailable && r.scheme == "http"
		if tlsEnabled {
			ln = tls.NewListener(ln, &tls.Config{
				// Keep HTTP/1.1 on this byte stream, including WebSocket upgrades.
				GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
					if cert := b.certificate.Load(); cert != nil {
						return cert, nil
					}
					return nil, errors.New("no preview TLS certificate")
				},
			})
		}
		f := &forwarder{route: r, ln: ln, tlsEnabled: tlsEnabled, conns: make(map[net.Conn]struct{})}
		b.fwds[port] = f
		go f.serve()
	}
}

func (r bridgeRoute) servesWeb() bool {
	transport := webProbeClient.Transport.(*http.Transport).Clone()
	transport.DialContext = r.dialContext
	client := *webProbeClient
	client.Transport = transport
	base := r.scheme + "://" + r.host
	ctx := context.Background()
	if !answersWith(ctx, &client, base+"/") {
		return false
	}
	devTools, answered := askDevToolsAt(ctx, &client, base)
	return answered && !devTools
}

// Dial first, then confirm the exact connected peer before sending any bytes.
// Looking up the port alone, even just before dialing, leaves a handover race.
func (r bridgeRoute) dialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	return r.dial(ctx)
}

func (r bridgeRoute) dial(ctx context.Context) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", r.address.String())
	if err != nil {
		return nil, err
	}
	peer := conn.RemoteAddr().(*net.TCPAddr).AddrPort()
	client := conn.LocalAddr().(*net.TCPAddr).AddrPort()
	// The established socket may have no owner until the server accepts it.
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		listening, accepted := r.inspectPeer(ctx, peer, client)
		if !listening {
			break
		}
		if accepted && ctx.Err() == nil {
			return conn, nil
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	conn.Close()
	return nil, errors.New("cannot verify preview socket ownership")
}

// Close stops every forwarder and cuts their connections.
func (b *Bridge) Close() {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.Sync(nil)
}

func (f *forwarder) serve() {
	for {
		in, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.pipe(in)
	}
}

func (f *forwarder) pipe(in net.Conn) {
	defer in.Close()
	out, err := f.route.dial(context.Background())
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
	defer func() {
		f.mu.Lock()
		delete(f.conns, in)
		delete(f.conns, out)
		f.mu.Unlock()
	}()
	if secure, ok := in.(*tls.Conn); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := secure.HandshakeContext(ctx)
		cancel()
		if err != nil {
			return
		}
	}
	done := make(chan struct{}, 2)
	go func() { io.Copy(out, in); done <- struct{}{} }()
	go func() { io.Copy(in, out); done <- struct{}{} }()
	<-done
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
