//go:build darwin || linux

package localenv

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestBridgeRefusesReplacementBeforeRescan(t *testing.T) {
	for _, source := range []string{SourceConfig, SourceDetected} {
		t.Run(source, func(t *testing.T) {
			ctx := t.Context()
			m, task := newTestManager(t)
			root, err := filepath.EvalSymlinks(task.RootDir)
			if err != nil {
				t.Fatal(err)
			}
			task.RootDir = root
			writeConfig(t, task.RootDir, fmt.Sprintf("[environments.web]\nstart = \"LOCALENV_BRIDGE_FIXTURE=1 exec '%s' -test.run='^TestBridgeHTTPFixture$'\"\n", os.Args[0]))
			d := NewDetector(nil)
			resolve := func(cwd string) (Task, bool) { return task, within(cwd, task.RootDir) }
			var env Environment
			var stop func()
			if source == SourceConfig {
				started, err := m.Start(task, task.RootDir, "web", os.Getenv("PATH"))
				if err != nil {
					t.Fatal(err)
				}
				env = waitReady(t, m, started.Key)
				stop = func() {
					if _, err := m.Stop(task, "web"); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				idle, err := net.Listen("tcp4", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				port := idle.Addr().(*net.TCPAddr).Port
				idle.Close()
				preview := startBridgeFixture(t, task.RootDir, port)
				stop = preview
				for range 2 {
					found, err := d.Detect(ctx, resolve, m.Owner)
					if err != nil {
						t.Fatal(err)
					}
					for _, candidate := range found {
						if candidate.Port == port {
							env = candidate
						}
					}
				}
			}
			if _, err := d.Detect(ctx, resolve, m.Owner); err != nil {
				t.Fatal(err)
			}
			port := LoopbackPort(env.URL)
			listeners := d.OwnedPorts()[Owned{env.Key, port}]
			if port == 0 || len(listeners) == 0 {
				t.Fatalf("preview has no owned URL: %+v", env)
			}
			b := testBridge(t)
			targets := []BridgeTarget{{URL: env.URL, Listeners: listeners}}
			b.Sync(targets)
			client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 3 * time.Second}
			host := net.JoinHostPort(b.ip.String(), strconv.Itoa(port))
			asset := "http://" + host + "/asset.js"
			resp, err := client.Get(asset)
			if err != nil {
				t.Fatalf("owned asset: %v", err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || string(body) != "ok" {
				t.Fatalf("owned asset = %q, %v", body, err)
			}
			dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
			ws, _, err := dialer.Dial("ws://"+host+"/ws", nil)
			if err != nil {
				t.Fatalf("upgrade through bridge: %v", err)
			}
			err = ws.WriteMessage(websocket.TextMessage, []byte("preview"))
			if err == nil {
				ws.SetReadDeadline(time.Now().Add(2 * time.Second))
				_, body, err = ws.ReadMessage()
			}
			ws.Close()
			if err != nil || string(body) != "preview" {
				t.Fatalf("WebSocket echo = %q, %v", body, err)
			}

			stop()
			startBridgeFixture(t, t.TempDir(), port)
			b.Sync(targets) // the next report still carries the old detection
			if resp, err := client.Get(asset); err == nil {
				resp.Body.Close()
				t.Fatalf("bridge served the replacement before rescan: %s", resp.Status)
			} else if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				t.Fatalf("bridge timed out instead of rejecting promptly: %v", err)
			}
		})
	}
}

func TestBridgeForwardsInheritedListener(t *testing.T) {
	b := testBridge(t)
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	file, err := ln.File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	cmd := exec.Command(os.Args[0], "-test.run=^TestBridgeHTTPFixture$")
	cmd.Env = append(os.Environ(), "LOCALENV_BRIDGE_FIXTURE=inherited")
	cmd.ExtraFiles = []*os.File{file}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	file.Close()

	port := ln.Addr().(*net.TCPAddr).Port
	target := bridgeTestTarget(t, port)
	if len(target.Listeners) != 1 {
		t.Fatalf("want one parent listener, got %+v", target.Listeners)
	}
	// The parent holds the listening socket, while only the child accepts.
	b.Sync([]BridgeTarget{target})
	if got := b.ports(); len(got) != 0 {
		t.Fatalf("bridged unrecorded worker via parent: %v", got)
	}

	listeners, err := listListeners(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range listeners {
		if l.PID == cmd.Process.Pid && l.Port == port {
			target.Listeners = append(target.Listeners, l)
		}
	}
	if len(target.Listeners) < 2 {
		t.Fatalf("child did not inherit listener: %+v", target.Listeners)
	}
	b.Sync([]BridgeTarget{target})
	if err := roundTrip(net.JoinHostPort(b.ip.String(), strconv.Itoa(port))); err != nil {
		t.Fatalf("through bridge with a shared listener: %v", err)
	}

	conflict := target.Listeners[0]
	conflict.socket += "-different"
	target.Listeners = append(target.Listeners, conflict)
	b.Sync([]BridgeTarget{target})
	if got := b.ports(); len(got) != 0 {
		t.Fatalf("bridged distinct sockets at the same address: %v", got)
	}
}

func startBridgeFixture(t *testing.T, dir string, port int) func() {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestBridgeHTTPFixture$")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LOCALENV_BRIDGE_FIXTURE=1", fmt.Sprintf("MULTICA_PORT=%d", port))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() { cmd.Process.Kill(); cmd.Wait() })
	t.Cleanup(stop)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if answers(t.Context(), fmt.Sprintf("http://127.0.0.1:%d/", port)) {
			return stop
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("fixture never started")
	return nil
}

func TestBridgeHTTPFixture(t *testing.T) {
	var ln net.Listener
	var err error
	switch os.Getenv("LOCALENV_BRIDGE_FIXTURE") {
	case "1":
		ln, err = net.Listen("tcp4", "127.0.0.1:"+os.Getenv("MULTICA_PORT"))
	case "inherited":
		file := os.NewFile(3, "listener")
		ln, err = net.FileListener(file)
		file.Close()
	default:
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, req *http.Request) {
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, req, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		kind, body, err := conn.ReadMessage()
		if err == nil {
			conn.WriteMessage(kind, body)
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") })
	if err := http.Serve(ln, mux); err != nil {
		t.Fatal(err)
	}
}
