package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/daemon"
	"github.com/multica-ai/multica/server/internal/daemon/controlauth"
)

func TestSystemdUnitKillModeProcessOnlyWhenOptedIn(t *testing.T) {
	spec := autostartSpec{Exe: "/usr/local/bin/multica", Args: autostartArgs("")}
	if strings.Contains(systemdUnitContent(spec), "KillMode") {
		t.Fatal("default unit must keep the stock KillMode")
	}
	spec.KillModeProcess = true
	got := systemdUnitContent(spec)
	if !strings.Contains(got, "KillMode=process\n") {
		t.Fatalf("opted-in unit lacks KillMode=process:\n%s", got)
	}
	if strings.Index(got, "KillMode=process") > strings.Index(got, "Restart=on-failure") {
		t.Fatalf("KillMode must sit in [Service] before Restart:\n%s", got)
	}
}

func TestAutostartSpecReadsRollingDrainOptIn(t *testing.T) {
	t.Setenv(rollingDrainEnv, "")
	if spec, err := autostartSpecFor(""); err != nil || spec.KillModeProcess {
		t.Fatal("opt-in must be off by default")
	}
	t.Setenv(rollingDrainEnv, "1")
	if spec, err := autostartSpecFor(""); err != nil || !spec.KillModeProcess {
		t.Fatal("MULTICA_DAEMON_ROLLING_DRAIN=1 must enable KillMode=process")
	}
}

func TestDrainOptionsReleaseAndReacquireProfileLock(t *testing.T) {
	const profile = "drain-lock-test"
	mkProfiles(t, profile)
	lock, err := acquireDaemonProfileLock(profile, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if lock != nil {
			lock.Close()
		}
	}()
	opts := daemonDrainOptions(profile, &lock)

	if err := opts.Release(); err != nil || lock != nil {
		t.Fatalf("Release = %v, lock = %v; want the lock handed over", err, lock)
	}
	successor, ok, err := tryLockDaemonProfile(daemonLockPath(profile))
	if err != nil || !ok {
		t.Fatalf("successor could not take the released lock: ok=%v err=%v", ok, err)
	}
	if err := opts.Reacquire(); err == nil {
		t.Fatal("Reacquire must fail while the successor holds the lock")
	}
	successor.Close()
	if err := opts.Reacquire(); err != nil || lock == nil {
		t.Fatalf("Reacquire after a failed handoff = %v, lock = %v", err, lock)
	}
}

func TestDrainOptionsRefuseUnsafeSupervisorWithoutReleasing(t *testing.T) {
	const profile = "drain-supervisor-test"
	mkProfiles(t, profile)
	lock, err := acquireDaemonProfileLock(profile, false)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	orig := daemonUnderOwnSupervisor
	daemonUnderOwnSupervisor = func(string) bool { return true }
	t.Cleanup(func() { daemonUnderOwnSupervisor = orig })

	// No unit file with KillMode=process exists for this profile (and the
	// non-Linux supervisors cannot isolate the successor at all).
	if err := daemonDrainOptions(profile, &lock).Release(); err == nil || lock == nil {
		t.Fatalf("Release under an unsafe supervisor = %v, lock = %v; want a refusal that keeps the lock", err, lock)
	}
}

func TestRequestDaemonDrainSpeaksTheHealthProtocol(t *testing.T) {
	const profile = "drain-protocol"
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	dir, err := cli.ProfileDir(profile)
	if err != nil {
		t.Fatal(err)
	}
	var token string
	var calls atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/drain" || r.Header.Get("Authorization") != "Bearer "+token {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"status":"deferred","reason":"a claim is in flight"}`))
			return
		}
		w.Write([]byte(`{"status":"draining","active_tasks":2}`))
	}))
	defer srv.Close()
	var port int
	if _, err := fmt.Sscanf(srv.Listener.Addr().String(), "127.0.0.1:%d", &port); err != nil {
		t.Fatal(err)
	}
	token, err = controlauth.Write(dir, strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	srv.Start()
	res, code, err := requestDaemonDrain(profile, http.MethodPost, port, "")
	if err != nil || code != http.StatusConflict || res.Status != "deferred" {
		t.Fatalf("first = %+v %d %v", res, code, err)
	}
	res, code, err = requestDaemonDrain(profile, http.MethodPost, port, "")
	if err != nil || code != http.StatusOK || res != (daemon.DrainResult{Status: "draining", ActiveTasks: 2}) {
		t.Fatalf("second = %+v %d %v", res, code, err)
	}
}

// A staging run found this: `daemon start` refused to launch the replacement
// because the draining predecessor still answered health on the profile port.
func TestDaemonStartLaunchesBesideDrainingPredecessorOnly(t *testing.T) {
	falseBin, err := exec.LookPath("false")
	if err != nil {
		t.Skipf("false binary unavailable: %v", err)
	}
	originalExecutable, originalSync := daemonExecutable, syncDaemonAutostart
	daemonExecutable = func() (string, error) { return falseBin, nil }
	syncDaemonAutostart = func(string, bool) {}
	t.Cleanup(func() { daemonExecutable, syncDaemonAutostart = originalExecutable, originalSync })

	for name, tc := range map[string]struct {
		draining bool
		want     string
	}{
		"draining": {true, "daemon exited during startup"}, // the replacement was spawned
		"claiming": {false, "already running"},
	} {
		t.Run(name, func(t *testing.T) {
			clearDaemonTaskEnv(t)
			profile := "drain-start-" + name
			mkProfiles(t, profile)
			if err := cli.SaveCLIConfigForProfile(cli.CLIConfig{Token: "mul_fake"}, profile); err != nil {
				t.Fatal(err)
			}
			serveHealthAs(t, profile, map[string]any{"profile": profile, "draining": tc.draining})

			cmd := &cobra.Command{Use: "start"}
			cmd.Flags().String("profile", profile, "")
			cmd.Flags().String("server-url", "", "")
			err := runDaemonBackground(cmd)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("daemon start = %v, want %q", err, tc.want)
			}
		})
	}
}
