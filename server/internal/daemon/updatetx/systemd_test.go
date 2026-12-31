//go:build unix

package updatetx

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/controlauth"
)

type unit struct {
	Systemd
	props  map[string]string
	health map[string]any
	calls  []string
	mu     sync.Mutex // guards health once requests are flowing
}

func (u *unit) answer(key string, value any) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.health[key] = value
}

// newUnit is a correctly set up unit with a ready, idle daemon.
func newUnit(t *testing.T) *unit {
	t.Helper()
	root := t.TempDir()
	live, pinned := filepath.Join(root, "multica"), filepath.Join(root, "guard")
	for _, name := range []string{live, pinned, filepath.Join(root, "cgroup.controllers")} {
		if err := os.WriteFile(name, []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var token string
	u := &unit{}
	u.props = map[string]string{
		"LoadState": "loaded", "KillMode": "control-group", "MainPID": "42", "ControlGroup": "/app.slice/multica.service",
		"ExecStart":    "{ path=" + live + " ; argv[]=" + live + " daemon start --foreground ; ignore_errors=no ; pid=42 }",
		"ExecStartPre": "{ path=" + pinned + " ; argv[]=" + pinned + " daemon update-guard --journal " + root + " --live " + live + " ; ignore_errors=no ; pid=41 }",
	}
	u.health = map[string]any{"status": "running", "pid": 42, "active_task_count": 0, "update_ready": root, "update_drain": true, "update_work_settled": true}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		defer u.mu.Unlock()
		if r.URL.Path == "/update-drain" {
			id, err := Pending(root)
			switch {
			case err != nil || id == "" || r.Method != http.MethodPost ||
				r.Header.Get("Authorization") != "Bearer "+token ||
				r.Header.Get("X-Multica-Update-Attempt") != id ||
				r.Header.Get("X-Multica-Daemon-Pid") != "42":
				w.WriteHeader(http.StatusBadRequest)
			case u.health["update_work_settled"] == true:
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusConflict)
			}
			return
		}
		json.NewEncoder(w).Encode(u.health)
	}))
	var err error
	token, err = controlauth.Write(root, strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port))
	if err != nil {
		t.Fatal(err)
	}
	server.Start()
	u.Systemd = Systemd{Unit: "multica.service", Health: server.URL, Journal: root, ControlDir: root, Live: live}
	oldCtl, oldRoot, oldPoll, oldOS := systemctl, cgroupRoot, pollEvery, hostOS
	t.Cleanup(func() { server.Close(); systemctl, cgroupRoot, pollEvery, hostOS = oldCtl, oldRoot, oldPoll, oldOS })
	cgroupRoot, pollEvery, hostOS = root, time.Millisecond, "linux"
	systemctl = func(_ context.Context, args ...string) ([]byte, error) {
		u.calls = append(u.calls, args[0])
		var out strings.Builder
		for k, v := range u.props {
			out.WriteString(k + "=" + v + "\n")
		}
		return []byte(out.String()), nil
	}
	return u
}

func TestSystemdPreflightRefusesAnUnsafeInstallation(t *testing.T) {
	if err := newUnit(t).Preflight(context.Background()); err != nil {
		t.Fatalf("correct installation: %v", err)
	}
	replace := func(key, old, new string) func(*unit) {
		return func(u *unit) { u.props[key] = strings.Replace(u.props[key], old, new, 1) }
	}
	for name, breakIt := range map[string]func(*unit){
		"no such unit":               func(u *unit) { u.props["LoadState"] = "not-found" },
		"unit stop leaves processes": func(u *unit) { u.props["KillMode"] = "process" },
		"no launch guard":            func(u *unit) { delete(u.props, "ExecStartPre") },
		"guard failure ignored":      replace("ExecStartPre", "ignore_errors=no", "ignore_errors=yes"),
		"guard for another journal":  replace("ExecStartPre", "--journal ", "--journal /elsewhere"),
		"guard run by the candidate": func(u *unit) {
			u.props["ExecStartPre"] = "{ path=" + u.Live + " ; argv[]=" + u.Live + " daemon update-guard --journal " + u.Journal + " --live " + u.Live + " ; ignore_errors=no }"
		},
		"unit runs another binary":      replace("ExecStart", "path=", "path=/usr/bin/other-"),
		"no runtime or server refusal":  func(u *unit) { delete(u.health, "update_ready") },
		"daemon on another journal":     func(u *unit) { u.health["update_ready"] = "/elsewhere" },
		"another daemon on health port": func(u *unit) { u.health["pid"] = 7 },
		"no unified cgroups":            func(u *unit) { os.Remove(filepath.Join(u.Journal, "cgroup.controllers")) },
	} {
		u := newUnit(t)
		breakIt(u)
		if err := u.Preflight(context.Background()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Only a Linux systemd user unit is supported: launchd is refused outright.
func TestSystemdPreflightRefusesAnotherHost(t *testing.T) {
	u := newUnit(t)
	hostOS = "darwin"
	err := u.Preflight(context.Background())
	if err == nil || !strings.Contains(err.Error(), "launchd") || len(u.calls) != 0 {
		t.Fatalf("darwin: %v, calls %v", err, u.calls)
	}
}

func TestSystemdStopConfirmsNoProcessIsLeft(t *testing.T) {
	u := newUnit(t)
	group := filepath.Join(u.Journal, u.props["ControlGroup"])
	if err := os.MkdirAll(group, 0o700); err != nil {
		t.Fatal(err)
	}
	events := filepath.Join(group, "cgroup.events")
	os.WriteFile(events, []byte("populated 1\nfrozen 0\n"), 0o600)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := u.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("processes left behind: %v", err)
	}
	os.WriteFile(events, []byte("populated 0\nfrozen 0\n"), 0o600)
	if err := u.Stop(context.Background()); err != nil {
		t.Fatalf("empty group: %v", err)
	}
	os.RemoveAll(group)
	if err := u.Stop(context.Background()); err != nil {
		t.Fatalf("removed group: %v", err)
	}
}

func TestSystemdStartsPastTheLimitAndWaitsForThisAttempt(t *testing.T) {
	u := newUnit(t)
	if err := u.Start(context.Background()); err != nil || !slices.Equal(u.calls, []string{"reset-failed", "start"}) {
		t.Fatalf("start: %v %v", u.calls, err)
	}
	u.answer("update_ack", Ack{"earlier", "abc"})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if ack, err := u.Healthy(ctx, "a1"); err == nil {
		t.Fatalf("accepted another attempt: %+v", ack)
	}
	u.answer("update_ack", map[string]string{"attempt_id": "a1", "sha256": "abc"})
	if ack, err := u.Healthy(context.Background(), "a1"); err != nil || ack != (Ack{"a1", "abc"}) {
		t.Fatalf("ack: %+v %v", ack, err)
	}
}

func TestSystemdPreflightRequiresTheHelpersOwnGuard(t *testing.T) {
	u := newUnit(t)
	u.Guard = u.Journal + "/guard"
	if err := u.Preflight(context.Background()); err != nil {
		t.Fatalf("guard is the helper: %v", err)
	}
	other := u.Journal + "/newer"
	if err := os.WriteFile(other, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	u.Guard = other
	if err := u.Preflight(context.Background()); err == nil || !strings.Contains(err.Error(), "launch guard") {
		t.Fatalf("guard is another copy: %v", err)
	}
}

func TestSystemdPreflightRefusesLegacyDaemon(t *testing.T) {
	u := newUnit(t)
	delete(u.health, "update_drain")
	err := u.Preflight(t.Context())
	if err == nil || errors.Is(err, ErrNotIdle) || !strings.Contains(err.Error(), "managed drains") {
		t.Fatalf("legacy daemon: %v", err)
	}
}

func TestSystemdRunRechecksUnsettledWorkBeforeStop(t *testing.T) {
	u := newUnit(t)
	if err := os.Chmod(u.Journal, 0o700); err != nil {
		t.Fatal(err)
	}
	staged, config := filepath.Join(u.Journal, "staged"), filepath.Join(u.Journal, "config")
	for _, path := range []string{staged, config} {
		if err := os.WriteFile(path, []byte("new"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := hashFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	a := Attempt{ID: "a1", Staged: staged, SHA256: sum}
	cfg := Config{
		Dir: u.Journal, Live: u.Live, ConfigFile: config, Supervisor: u.Systemd,
		Approve:    func() error { return nil },
		Alert:      func(context.Context, Incident) error { return nil },
		Quarantine: func(string) error { return nil },
	}
	oldCrashPoint := crashPoint
	t.Cleanup(func() { crashPoint = oldCrashPoint })
	// A claim or a report can become unsettled after the first preflight,
	// before the journal puts the claim gate in effect.
	crashPoint = func(point string) {
		if point == "swap saved" {
			u.answer("update_work_settled", false)
		}
	}
	u.answer("update_ack", Ack{AttemptID: a.ID, SHA256: sum})
	if err := Run(t.Context(), cfg, a); !errors.Is(err, ErrNotIdle) || slices.Contains(u.calls, "stop") {
		t.Fatalf("unsettled update: err=%v, systemctl calls=%v", err, u.calls)
	}
	if _, err := os.Stat(filepath.Join(u.Journal, journalFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deferral left claims gated: %v", err)
	}

	crashPoint = oldCrashPoint
	u.answer("update_work_settled", true)
	if err := Run(t.Context(), cfg, a); err != nil || !slices.Contains(u.calls, "stop") {
		t.Fatalf("settled retry: err=%v, systemctl calls=%v", err, u.calls)
	}
	if got, err := hashFile(u.Live); err != nil || got != sum {
		t.Fatalf("live image after retry: sum=%q, err=%v", got, err)
	}
}

func TestSystemdPreflightAllowsActiveWorkForManagedDrain(t *testing.T) {
	u := newUnit(t)
	u.answer("update_drain", true)
	u.answer("active_task_count", 1)
	u.answer("update_work_settled", false)
	if err := u.Preflight(t.Context()); err != nil {
		t.Fatalf("active work prevents the helper from staging: %v", err)
	}
}
