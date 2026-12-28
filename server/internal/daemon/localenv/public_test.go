package localenv

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strconv"
	"testing"
	"time"
)

func TestParsePublicHost(t *testing.T) {
	for _, ok := range []struct{ in, want string }{
		{"", ""},
		{"  ", ""},
		{"devbox.example.ts.net", "devbox.example.ts.net"},
		{"devbox.example.ts.net.", "devbox.example.ts.net"},
		{"DevBox.Example.ts.net", "devbox.example.ts.net"},
		{"100.101.102.103", "100.101.102.103"},
		{"fd7a:115c:a1e0::1", "fd7a:115c:a1e0::1"},
	} {
		got, err := ParsePublicHost(ok.in)
		if err != nil || got != ok.want {
			t.Errorf("ParsePublicHost(%q) = %q, %v; want %q", ok.in, got, err, ok.want)
		}
	}
	for _, bad := range []string{
		"http://devbox.example.ts.net", "devbox.example.ts.net:8080", "devbox/path", "dev box",
		"localhost", "app.localhost", "127.0.0.1", "::1", "0.0.0.0", "::", "-bad.example", "a..b",
		// Browsers read a host whose last label is numeric as an IPv4 address.
		"127.1", "0", "2130706433", "0x7f.1", "devbox.0x10", "devbox.123",
	} {
		if got, err := ParsePublicHost(bad); err == nil {
			t.Errorf("ParsePublicHost(%q) = %q, want an error", bad, got)
		}
	}
}

func TestRewriteURL(t *testing.T) {
	const host = "devbox.example.ts.net"
	for _, c := range []struct{ host, in, want string }{
		// Off: no public host leaves every URL as the daemon saw it.
		{"", "http://localhost:5173", "http://localhost:5173"},
		{"", "http://127.0.0.1:41000/app", "http://127.0.0.1:41000/app"},
		// On: loopback hosts become the public host, keeping port, path and query.
		{host, "http://localhost:5173", "http://devbox.example.ts.net:5173"},
		{host, "http://127.0.0.1:41000/assets/x.js?v=1#top", "http://devbox.example.ts.net:41000/assets/x.js?v=1#top"},
		{host, "https://[::1]:8443/", "https://devbox.example.ts.net:8443/"},
		{host, "http://LOCALHOST", "http://devbox.example.ts.net"},
		{"fd7a::1", "http://localhost:3000", "http://[fd7a::1]:3000"},
		// Never touched: URLs that already name another host, and non-URLs.
		{host, "http://staging.example.com:8080", "http://staging.example.com:8080"},
		{host, "", ""},
		{host, "::not a url", "::not a url"},
	} {
		if got := RewriteURL(c.in, c.host); got != c.want {
			t.Errorf("RewriteURL(%q, %q) = %q, want %q", c.in, c.host, got, c.want)
		}
	}
}

func TestParseTailscaleStatus(t *testing.T) {
	host, ip, err := ParseTailscaleStatus([]byte(`{"BackendState":"Running","Self":{"DNSName":"devbox.example.ts.net.","TailscaleIPs":["fd7a:115c:a1e0::1","100.101.102.103"]}}`))
	if err != nil || host != "devbox.example.ts.net" || ip.String() != "100.101.102.103" {
		t.Fatalf("ParseTailscaleStatus = %q, %v, %v", host, ip, err)
	}
	for _, bad := range []string{
		`{"BackendState":"Stopped","Self":{"DNSName":"devbox.example.ts.net.","TailscaleIPs":["100.101.102.103"]}}`,
		`{"BackendState":"Running","Self":{"DNSName":"","TailscaleIPs":["100.101.102.103"]}}`,
		`{"BackendState":"Running","Self":{"DNSName":"devbox.example.ts.net.","TailscaleIPs":["8.8.8.8"]}}`,
		`not json`,
	} {
		if _, _, err := ParseTailscaleStatus([]byte(bad)); err == nil {
			t.Errorf("ParseTailscaleStatus(%s) succeeded, want an error", bad)
		}
	}
}

func TestNewBridgeBindsOnlyATailnetAddress(t *testing.T) {
	for _, ip := range []string{"0.0.0.0", "::", "127.0.0.1", "192.168.1.10", "8.8.8.8", "100.128.0.1"} {
		if b, err := NewBridge(net.ParseIP(ip)); err == nil {
			b.Close()
			t.Errorf("NewBridge(%s) succeeded, want a refusal outside 100.64.0.0/10", ip)
		}
	}
	if _, err := NewBridge(nil); err == nil {
		t.Error("NewBridge(nil) succeeded")
	}
	b, err := NewBridge(net.ParseIP("100.101.102.103"))
	if err != nil {
		t.Fatalf("NewBridge(100.101.102.103): %v", err)
	}
	b.Close()
}

func bridgeTestServer(t *testing.T, addr string) (net.Listener, int) {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen %s: %v", addr, err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "ok")
	})}
	t.Cleanup(func() { ln.Close() })
	t.Cleanup(func() { server.Close() })
	go server.Serve(ln)
	return ln, ln.Addr().(*net.TCPAddr).Port
}

func bridgeTestTarget(t *testing.T, port int) BridgeTarget {
	t.Helper()
	listeners, err := listListeners(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	target := BridgeTarget{URL: fmt.Sprintf("http://localhost:%d", port)}
	for _, l := range listeners {
		if l.PID == os.Getpid() && l.Port == port {
			target.Listeners = append(target.Listeners, l)
		}
	}
	return target
}

// testBridge uses a second loopback address in place of a tailnet address.
func testBridge(t *testing.T) *Bridge {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("no listener ownership inspection on this platform")
	}
	ip := net.ParseIP("127.0.0.2")
	if runtime.GOOS == "darwin" {
		ip = net.IPv6loopback // Darwin does not route the entire IPv4 loopback block to lo0.
	}
	probe, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
	if err != nil {
		t.Fatalf("bind bridge fixture on %s: %v", ip, err)
	}
	probe.Close()
	b := newBridge(ip)
	t.Cleanup(b.Close)
	return b
}

func roundTrip(addr string) error {
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/asset.js")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	return err
}

func TestBridgeForwardsALoopbackServerAndClosesWhenItLeaves(t *testing.T) {
	b := testBridge(t)
	_, port := bridgeTestServer(t, "127.0.0.1:0")
	bridged := net.JoinHostPort(b.ip.String(), strconv.Itoa(port))

	if err := roundTrip(bridged); err == nil {
		t.Fatal("the tailnet address answered before any bridge")
	}
	b.Sync([]BridgeTarget{bridgeTestTarget(t, port)})
	if got := b.ports(); len(got) != 1 || got[0] != port {
		t.Fatalf("Ports = %v, want [%d]", got, port)
	}
	if err := roundTrip(bridged); err != nil {
		t.Fatalf("through the bridge: %v", err)
	}

	// A connection still open when the environment ends is cut, not left behind.
	open, err := net.DialTimeout("tcp", bridged, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	b.Sync([]BridgeTarget{bridgeTestTarget(t, port)}) // unchanged set keeps the same forwarder
	if err := roundTrip(bridged); err != nil {
		t.Fatalf("after an unchanged sync: %v", err)
	}
	b.Sync(nil)
	if got := b.ports(); len(got) != 0 {
		t.Fatalf("Ports after the environment ended = %v", got)
	}
	if err := roundTrip(bridged); err == nil {
		t.Fatal("the tailnet address still answers after the environment ended")
	}
	open.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := open.Read(make([]byte, 1)); err == nil {
		t.Fatal("an open bridged connection survived the environment ending")
	}
}

func TestBridgeCloseStopsEveryForwarder(t *testing.T) {
	b := testBridge(t)
	_, p1 := bridgeTestServer(t, "127.0.0.1:0")
	_, p2 := bridgeTestServer(t, "127.0.0.1:0")
	b.Sync([]BridgeTarget{bridgeTestTarget(t, p1), bridgeTestTarget(t, p2)})
	if len(b.ports()) != 2 {
		t.Fatalf("Ports = %v, want two", b.ports())
	}
	b.Close()
	for _, p := range []int{p1, p2} {
		if err := roundTrip(net.JoinHostPort(b.ip.String(), strconv.Itoa(p))); err == nil {
			t.Errorf("port %d still bridged after Close", p)
		}
	}
	b.Sync([]BridgeTarget{bridgeTestTarget(t, p1)}) // a closed bridge opens nothing
	if len(b.ports()) != 0 {
		t.Fatalf("closed bridge reopened %v", b.ports())
	}
}

// A port nothing listens on yet is not claimed, so a server that later binds
// every address can still start; a server already reachable on every address
// needs no bridge.
func TestBridgeSkipsPortsItShouldNotClaim(t *testing.T) {
	b := testBridge(t)
	idle, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	idlePort := idle.Addr().(*net.TCPAddr).Port
	idle.Close()
	_, wildPort := bridgeTestServer(t, ":0")

	b.Sync([]BridgeTarget{bridgeTestTarget(t, idlePort), bridgeTestTarget(t, wildPort)})
	if got := b.ports(); len(got) != 0 {
		t.Fatalf("Ports = %v, want none", got)
	}
	if err := roundTrip(net.JoinHostPort(b.ip.String(), strconv.Itoa(wildPort))); err != nil {
		t.Fatalf("the wildcard server itself stopped answering: %v", err)
	}
}

// ports lists the ports b currently forwards.
func (b *Bridge) ports() []int {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]int, 0, len(b.fwds))
	for p := range b.fwds {
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

func TestBridgeSkipsDebuggerAndNonHTTPListeners(t *testing.T) {
	b := testBridge(t)
	debug, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { debug.Close() })
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/json/version" {
			io.WriteString(w, `{"Browser":"Chrome/1","Protocol-Version":"1.3"}`)
		}
	})}
	go server.Serve(debug)
	t.Cleanup(func() { server.Close() })

	raw, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	go func() {
		if conn, err := raw.Accept(); err == nil {
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(2 * time.Second))
			_, _ = conn.Read(make([]byte, 1024))
			io.WriteString(conn, "non-HTTP fixture\n")
		}
	}()

	b.Sync([]BridgeTarget{
		bridgeTestTarget(t, debug.Addr().(*net.TCPAddr).Port),
		bridgeTestTarget(t, raw.Addr().(*net.TCPAddr).Port),
	})
	if got := b.ports(); len(got) != 0 {
		t.Fatalf("non-preview ports were bridged: %v", got)
	}
}
