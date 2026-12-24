package localenv

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// tcpServer accepts connections on loopback and hands each to serve.
func tcpServer(t *testing.T, serve func(net.Conn)) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				serve(c)
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func TestProbeWeb(t *testing.T) {
	port := func(s *httptest.Server) int {
		t.Cleanup(s.Close)
		return s.Listener.Addr().(*net.TCPAddr).Port
	}
	answer := func(status int) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
	}
	redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/elsewhere", http.StatusFound)
	})
	for name, tc := range map[string]struct {
		port int
		want string
	}{
		"http":                {port(httptest.NewServer(answer(http.StatusOK))), "http"},
		"https self-signed":   {port(httptest.NewTLSServer(answer(http.StatusOK))), "https"},
		"vite host rejection": {port(httptest.NewServer(answer(http.StatusForbidden))), "http"},
		"redirect":            {port(httptest.NewServer(redirect)), "http"},
		// PostgreSQL reads a request it cannot parse and closes.
		"closes on a request": {tcpServer(t, func(c net.Conn) { c.Read(make([]byte, 8)) }), ""},
		"speaks first":        {tcpServer(t, func(c net.Conn) { io.WriteString(c, "SSH-2.0-OpenSSH_9.9\r\n") }), ""},
		"silent":              {tcpServer(t, func(c net.Conn) { io.Copy(io.Discard, c) }), ""},
		"nothing listening":   {1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			if got := probeWeb(context.Background(), tc.port); got != tc.want {
				t.Fatalf("probeWeb = %q, want %q", got, tc.want)
			}
			if took := time.Since(start); took > 3*probeTimeout {
				t.Fatalf("probe took %v", took)
			}
		})
	}
}

func TestDetectorGivesAURLOnlyToAPortThatAnswersAsAWebServer(t *testing.T) {
	listeners := []Listener{{PID: 10, Port: 55329, Command: "rootlessport", Cwd: "/ws/task-a/workdir"}}
	d := fakeDetector(&listeners, nil, nil)
	scheme, probes := "", 0
	d.webScheme = func(context.Context, int) string { probes++; return scheme }
	scan := func() Environment {
		t.Helper()
		envs, err := d.Detect(context.Background(), resolveTaskA, notOwned)
		if err != nil || len(envs) != 1 {
			t.Fatalf("Detect = %+v, %v; want the one server", envs, err)
		}
		return envs[0]
	}

	d.Detect(context.Background(), resolveTaskA, notOwned)
	if env := scan(); env.URL != "" || env.Port != 55329 || env.State != StateRunning || env.Kind != KindServer {
		t.Fatalf("a port that is not a web server = %+v, want it listed with no URL", env)
	}

	scheme = "https" // it started answering
	if env := scan(); env.URL != "https://localhost:55329" {
		t.Fatalf("once it answers = %+v", env)
	}
	settled := probes
	if scan(); probes != settled {
		t.Fatal("a port that answered was probed again")
	}

	// The process stops, and its pid and port come back as something else.
	scheme = ""
	kept := listeners
	listeners = nil
	d.Detect(context.Background(), resolveTaskA, notOwned)
	listeners = kept
	d.Detect(context.Background(), resolveTaskA, notOwned)
	if env := scan(); env.URL != "" {
		t.Fatalf("after the port was reused = %+v, want no stale URL", env)
	}

	// The same process moves to another port and back.
	scheme = "http"
	listeners = []Listener{{PID: 10, Port: 3000, Command: "node", Cwd: "/ws/task-a/workdir"}}
	d.Detect(context.Background(), resolveTaskA, notOwned)
	if len(d.web) != 1 || len(d.webChecks) != 0 {
		t.Fatalf("web = %v, webChecks = %v; want only the live port", d.web, d.webChecks)
	}
}

func TestDetectorProbesPortsTogether(t *testing.T) {
	listeners := []Listener{
		{PID: 1, Port: 3000, Command: "a", Cwd: "/ws/task-a/workdir"},
		{PID: 2, Port: 3001, Command: "b", Cwd: "/ws/task-a/workdir"},
	}
	d := fakeDetector(&listeners, nil, nil)
	both := make(chan struct{})
	arrived := make(chan struct{}, 2)
	d.webScheme = func(context.Context, int) string {
		arrived <- struct{}{}
		select {
		case <-both:
			return "http"
		case <-time.After(10 * time.Second):
			return ""
		}
	}
	go func() { <-arrived; <-arrived; close(both) }()
	d.Detect(context.Background(), resolveTaskA, notOwned)
	if len(d.web) != 2 {
		t.Fatalf("web = %v, want both ports probed at the same time", d.web)
	}
}

func TestDetectorNeverBridgesADatabase(t *testing.T) {
	port := tcpServer(t, func(c net.Conn) { c.Read(make([]byte, 8)) })
	listeners := []Listener{{PID: 10, Port: port, Command: "rootlessport", Cwd: "/ws/task-a/workdir"}}
	d := fakeDetector(&listeners, nil, nil)
	d.webScheme = probeWeb
	d.Detect(context.Background(), resolveTaskA, notOwned)
	envs, _ := d.Detect(context.Background(), resolveTaskA, notOwned)
	if len(envs) != 1 || envs[0].URL != "" || LoopbackPort(envs[0].URL) != 0 || envs[0].Port != port {
		t.Fatalf("detected = %+v, want the database listed with nothing to open or bridge", envs)
	}
}
