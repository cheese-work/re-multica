package localenv

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// A debugger endpoint answers HTTP like a web server does, but whoever reaches
// it drives the process, so it must never get a URL.
func TestDetectorLeavesOutDevToolsEndpointsFoundByTheirAnswer(t *testing.T) {
	versions := map[string]string{
		"a browser on a port it picked itself": `{"Browser":"HeadlessChrome/140.0","Protocol-Version":"1.3","webSocketDebuggerUrl":"ws://127.0.0.1/devtools/browser/x"}`,
		"a runtime inspector":                  `{"Browser":"node.js/v22.0.0","Protocol-Version":"1.1"}`,
	}
	for name, version := range versions {
		t.Run(name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/json/version" {
					io.WriteString(w, version)
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer s.Close()
			port := s.Listener.Addr().(*net.TCPAddr).Port
			listeners := []Listener{{PID: 10, Port: port, Command: "chrome", Cwd: "/ws/task-a/workdir"}}
			procs := map[int]Process{10: {Args: "chrome --headless=new --remote-debugging-port=0"}}
			d := fakeDetector(&listeners, procs, nil)
			d.webScheme = probeWeb

			d.Detect(context.Background(), resolveTaskA, notOwned)
			envs, err := d.Detect(context.Background(), resolveTaskA, notOwned)
			if err != nil || len(envs) != 0 || len(d.OwnedPorts()) != 0 {
				t.Fatalf("detected = %+v, owned = %v, %v; want the debugger left out", envs, d.OwnedPorts(), err)
			}
		})
	}
}

// A port whose answer about being a debugger is lost is not linked on a guess.
func TestProbeWebLinksNothingUntilDevToolsIsRuledOut(t *testing.T) {
	var ruledOut atomic.Bool
	port := tcpServer(t, func(c net.Conn) {
		req, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil || (!ruledOut.Load() && req.URL.Path == "/json/version") {
			return
		}
		io.WriteString(c, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	})
	if got := probeWeb(context.Background(), port); got != "" {
		t.Fatalf("probeWeb = %q while the version request got no answer", got)
	}
	ruledOut.Store(true)
	if got := probeWeb(context.Background(), port); got != "http" {
		t.Fatalf("probeWeb = %q, want http once the port says it is no debugger", got)
	}
}

// Metro, which serves Expo's web build, answers the version request on the same
// port as the site, and must stay a link.
func TestDetectorLinksMetroDevServer(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/json/version" {
			io.WriteString(w, `{"Browser":"Mobile JavaScript","Protocol-Version":"1.1"}`)
		}
	}))
	defer s.Close()
	port := s.Listener.Addr().(*net.TCPAddr).Port
	listeners := []Listener{{PID: 10, Port: port, Command: "node", Cwd: "/ws/task-a/workdir"}}
	d := fakeDetector(&listeners, nil, nil)
	d.webScheme = probeWeb

	d.Detect(context.Background(), resolveTaskA, notOwned)
	envs, err := d.Detect(context.Background(), resolveTaskA, notOwned)
	if err != nil || len(envs) != 1 || envs[0].URL != fmt.Sprintf("http://localhost:%d", port) || len(d.OwnedPorts()[Owned{envs[0].Key, port}]) == 0 {
		t.Fatalf("detected = %+v, %v; want Metro linked", envs, err)
	}
}
