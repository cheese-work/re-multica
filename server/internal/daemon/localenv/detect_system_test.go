//go:build darwin || linux

package localenv

import (
	"context"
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

func TestListListenersFindsAServerAndItsDirectory(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LOCALENV_HELPER=serve", fmt.Sprintf("MULTICA_PORT=%d", port))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		listeners, err := listListeners(context.Background())
		if err != nil {
			t.Fatalf("listListeners: %v", err)
		}
		for _, l := range listeners {
			if l.PID == cmd.Process.Pid && l.Port == port {
				if l.Cwd != dir || l.Command == "" {
					t.Fatalf("listener = %+v, want cwd %s and a command name", l, dir)
				}
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("server pid %d on port %d was never listed", cmd.Process.Pid, port)
}

func TestInspectProcessesReadsArgumentsOfAProcessWithoutWindows(t *testing.T) {
	// The trailing `:` keeps the shell from exec'ing sleep in its place.
	cmd := exec.Command("/bin/sh", "-c", "sleep 30; :", "sh", "--remote-debugging-port=9333")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })

	// Start can return while the kernel is still finishing the exec, before
	// /proc/<pid>/cmdline holds the new arguments.
	var procs map[int]Process
	var p Process
	var ok bool
	for deadline := time.Now().Add(5 * time.Second); ; {
		procs = inspectProcesses(context.Background(), []int{cmd.Process.Pid})
		p, ok = procs[cmd.Process.Pid]
		if (ok && p.debugs(9333)) || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !ok || !p.debugs(9333) {
		t.Fatalf("inspected = %+v, want the arguments the process was started with", procs)
	}
	if p.App != "" || p.Bundle != "" {
		t.Fatalf("a test binary was reported as the app %q at %q", p.App, p.Bundle)
	}
}

func TestBridgeRefusesReplacementBeforeRescan(t *testing.T) {
	for _, source := range []string{SourceConfig, SourceDetected} {
		t.Run(source, func(t *testing.T) {
			ctx := t.Context()
			m, task := newTestManager(t)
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
			host := net.JoinHostPort("127.0.0.2", strconv.Itoa(port))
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
			ws, _, err := websocket.DefaultDialer.Dial("ws://"+host+"/ws", nil)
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

func startBridgeFixture(t *testing.T, dir string, port int) func() {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LOCALENV_HELPER=serve", fmt.Sprintf("MULTICA_PORT=%d", port))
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
