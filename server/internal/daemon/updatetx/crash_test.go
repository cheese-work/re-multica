//go:build unix

package updatetx

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	oldImage  = "#!/bin/sh\n# old\necho ok > \"$ACK\"\nexec sleep 60\n"
	newImage  = "#!/bin/sh\n# new\necho ok > \"$ACK\"\nexec sleep 60\n"
	deadImage = "#!/bin/sh\nexit 1\n"
	hungImage = "#!/bin/sh\nexec sleep 60\n"
	// killsGroup takes its whole service process group down with it.
	killsGroup = "#!/bin/sh\nsleep 60 &\nkill -9 0\n"
	badExec    = "not an executable"
)

// service is a real process in its own group, like a unit beside the helper. Its
// state is on disk so that it outlives a killed helper.
type service struct {
	root     string
	stale    bool       // the candidate answers with an earlier attempt's ID
	failedAt *time.Time // when the first failed health check was seen
	notReady bool       // no runtime the server answers for
}

func (s service) file(name string) string { return filepath.Join(s.root, name) }

func (s service) pgid() int {
	data, _ := os.ReadFile(s.file("pgid"))
	n, _ := strconv.Atoi(string(data))
	return n
}

func (s service) Preflight(context.Context) error {
	if s.notReady {
		return errors.New("no runtime the server answers for")
	}
	return nil
}

func (service) Drain(context.Context, string) error { return nil }

func (s service) Stop(ctx context.Context) error {
	pgid := s.pgid()
	if pgid == 0 {
		return nil
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	for syscall.Kill(-pgid, 0) == nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		time.Sleep(5 * time.Millisecond)
	}
	return os.Remove(s.file("pgid"))
}

func (s service) Start(context.Context) (err error) {
	defer func() { s.detected(err != nil) }()
	if s.pgid() != 0 && syscall.Kill(s.pgid(), 0) == nil {
		return nil // as systemctl start on an active unit
	}
	if err := Guard(s.file("state"), s.file("bin/multica")); err != nil {
		return err
	}
	_ = os.Remove(s.file("ack"))
	sha, err := hashFile(s.file("bin/multica"))
	if err != nil {
		return err
	}
	cmd := exec.Command(s.file("bin/multica"))
	cmd.Env = []string{"ACK=" + s.file("ack"), "PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return errors.Join(os.WriteFile(s.file("image"), []byte(sha), 0o600),
		os.WriteFile(s.file("pgid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600))
}

func (s service) Healthy(ctx context.Context, id string) (ack Ack, err error) {
	asked := id
	defer func() { s.detected(err != nil || ack.AttemptID != asked) }()
	for {
		if s.pgid() == 0 || syscall.Kill(s.pgid(), 0) != nil {
			return Ack{}, errors.New("service is not running")
		}
		if _, err := os.Stat(s.file("ack")); err == nil {
			sha, err := os.ReadFile(s.file("image"))
			if s.stale && strings.HasPrefix(s.read("bin/multica"), "#!/bin/sh\n# new") {
				id = "earlier"
			}
			return Ack{id, string(sha)}, err
		}
		select {
		case <-ctx.Done():
			return Ack{}, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (s service) detected(failed bool) {
	if failed && s.failedAt != nil && s.failedAt.IsZero() {
		*s.failedAt = time.Now()
	}
}

func (s service) read(name string) string {
	data, _ := os.ReadFile(s.file(name))
	return string(data)
}

func (s service) write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(s.file(name), []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
}

// config records alerts and quarantines on disk, so both helper processes share them.
func (s service) config() Config {
	appendTo := func(name, line string) error {
		return os.WriteFile(s.file(name), []byte(s.read(name)+line+"\n"), 0o600)
	}
	return Config{
		Dir: s.file("state"), Live: s.file("bin/multica"), ConfigFile: s.file("config.json"), Host: "host-a",
		Supervisor: s, HealthTimeout: 15 * time.Second,
		Approve: func() error { return nil },
		Alert: func(_ context.Context, in Incident) error {
			if _, err := os.Stat(s.file("collector-down")); err == nil {
				return errors.New("collector unreachable")
			}
			return appendTo("alerts", in.ID+" "+in.Result+" "+in.Reason)
		},
		Quarantine: func(sha string) error { return appendTo("quarantine", sha) },
	}
}

// newInstall is a disposable installation running oldImage, with candidate staged.
func newInstall(t *testing.T, candidate string) (service, Attempt) {
	t.Helper()
	s := service{root: t.TempDir()}
	for _, dir := range []string{"bin", "state"} {
		if err := os.Mkdir(s.file(dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s.write(t, "bin/multica", oldImage)
	s.write(t, "bin/staged", candidate)
	s.write(t, "config.json", `{"server_url":"old","token":"t1"}`)
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	sha, _ := hashFile(s.file("bin/staged"))
	return s, Attempt{ID: "a1", Staged: s.file("bin/staged"), SHA256: sha, From: "1.0.0", To: "1.1.0"}
}

func (s service) assertRuns(t *testing.T, image string) {
	t.Helper()
	if got := s.read("bin/multica"); got != image {
		t.Fatalf("live executable = %q, want %q", got, image)
	}
	sha, _ := hashFile(s.file("bin/multica"))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if ack, err := s.Healthy(ctx, "x"); err != nil || ack.SHA256 != sha {
		t.Fatalf("running image = %+v, %v; want %s", ack, err, sha)
	}
	if _, err := os.Stat(s.file("state/journal.json")); !os.IsNotExist(err) {
		t.Fatalf("journal still open: %v", err)
	}
	// With no open attempt the supervisor may restart the service at will.
	if err := Guard(s.file("state"), s.file("bin/multica")); err != nil {
		t.Fatalf("guard: %v", err)
	}
}

// TestHelperProcess is the helper that a crash test kills at one named point.
func TestHelperProcess(t *testing.T) {
	root := os.Getenv("UPDATETX_ROOT")
	if root == "" {
		t.Skip("subprocess helper")
	}
	crashPoint = func(at string) {
		if at == os.Getenv("UPDATETX_CRASH") {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
	}
	s := service{root: root}
	if _, err := os.Stat(s.file("state/journal.json")); err == nil {
		_ = Recover(context.Background(), s.config()) // the helper died and came back
		return
	}
	sha, _ := hashFile(s.file("bin/staged"))
	_ = Run(context.Background(), s.config(), Attempt{ID: "a1", Staged: s.file("bin/staged"), SHA256: sha, From: "1.0.0", To: "1.1.0"})
}

func crashAt(t *testing.T, s service, point string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), "UPDATETX_ROOT="+s.root, "UPDATETX_CRASH="+point)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("helper did not die at %q: %v\n%s", point, err, out)
	}
}

func TestEveryCrashPointLeavesThePriorOrVerifiedBinary(t *testing.T) {
	for _, tc := range []struct {
		point, candidate, want string
		recoverErr             error
		quarantined            bool
	}{
		{point: "swap saved", candidate: newImage, want: oldImage, recoverErr: ErrRolledBack},
		{point: "stopped", candidate: newImage, want: oldImage, recoverErr: ErrRolledBack},
		{point: "swapped", candidate: newImage, want: oldImage, recoverErr: ErrRolledBack},
		{point: "trial saved", candidate: newImage, want: oldImage, recoverErr: ErrRolledBack, quarantined: true},
		{point: "trial started", candidate: newImage, want: oldImage, recoverErr: ErrRolledBack, quarantined: true},
		{point: "committed saved", candidate: newImage, want: newImage},
		{point: "restore saved", candidate: deadImage, want: oldImage, recoverErr: ErrRolledBack, quarantined: true},
		{point: "binary restored", candidate: deadImage, want: oldImage, recoverErr: ErrRolledBack, quarantined: true},
		{point: "trial granted", candidate: newImage, want: oldImage, recoverErr: ErrRolledBack},
		{point: "baseline granted", candidate: deadImage, want: oldImage, recoverErr: ErrRolledBack, quarantined: true},
		{point: "baseline saved", candidate: deadImage, want: oldImage, recoverErr: ErrRolledBack, quarantined: true},
		{point: "baseline started", candidate: deadImage, want: oldImage, recoverErr: ErrRolledBack, quarantined: true},
	} {
		t.Run(tc.point, func(t *testing.T) {
			s, a := newInstall(t, tc.candidate)
			crashAt(t, s, tc.point)
			s.write(t, "config.json", `{"server_url":"old","token":"t2"}`)

			err := Recover(context.Background(), s.config())
			if !errors.Is(err, tc.recoverErr) {
				t.Fatalf("Recover = %v, want %v", err, tc.recoverErr)
			}
			if got := s.read("bin/multica"); got != tc.want {
				t.Fatalf("live executable = %q, want %q", got, tc.want)
			}
			if got := s.read("bin/multica.prev"); got != oldImage {
				t.Fatalf(".prev = %q", got)
			}
			if got := strings.Contains(s.read("quarantine"), a.SHA256); got != tc.quarantined {
				t.Fatalf("quarantined = %v, want %v", got, tc.quarantined)
			}
			if !strings.Contains(s.read("config.json"), `"t2"`) {
				t.Fatalf("refreshed token lost: %s", s.read("config.json"))
			}
			s.assertRuns(t, tc.want)
			if tc.want == oldImage && strings.Count(s.read("alerts"), "\n") != 1 {
				t.Fatalf("alerts = %q, want one", s.read("alerts"))
			}
		})
	}
}

func TestConsumedBaselineStartIsNeverReplayed(t *testing.T) {
	s, _ := newInstall(t, deadImage)
	crashAt(t, s, "baseline started")
	if err := s.Stop(context.Background()); err != nil { // the restored daemon died
		t.Fatal(err)
	}
	for range 2 {
		if err := Recover(context.Background(), s.config()); !errors.Is(err, ErrBlocked) {
			t.Fatalf("Recover = %v", err)
		}
	}
	if err := s.Start(context.Background()); !errors.Is(err, ErrBlocked) || s.pgid() != 0 {
		t.Fatalf("blocked install allowed a start: %v", err)
	}
	if got := strings.Count(s.read("alerts"), "a1 blocked"); got != 1 {
		t.Fatalf("alerts = %q, want one", s.read("alerts"))
	}
}

func TestCrashAfterBlockedStillAlerts(t *testing.T) {
	s, _ := newInstall(t, deadImage)
	crashAt(t, s, "baseline started")
	if err := s.Stop(context.Background()); err != nil { // the restored daemon died
		t.Fatal(err)
	}
	crashAt(t, s, "blocked saved")
	for range 3 {
		if err := Recover(context.Background(), s.config()); !errors.Is(err, ErrBlocked) {
			t.Fatalf("Recover = %v", err)
		}
	}
	if got := strings.Count(s.read("alerts"), "a1 blocked"); got != 1 {
		t.Fatalf("alerts = %q, want one", s.read("alerts"))
	}
}

func TestFailedQuarantineStillRestores(t *testing.T) {
	s, a := newInstall(t, hungImage)
	cfg := s.config()
	cfg.HealthTimeout = time.Second
	cfg.Quarantine = func(string) error { return errors.New("open /private/channel.json: denied") }
	journal, send := "", cfg.Alert
	cfg.Alert = func(ctx context.Context, in Incident) error {
		journal = s.read("state/journal.json") // still open while the alert is sent
		return send(ctx, in)
	}
	if err := Run(context.Background(), cfg, a); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("Run = %v", err)
	}
	s.assertRuns(t, oldImage)
	// Alerts leave the host, so the raw error and its paths stay in the journal.
	if got := s.read("alerts"); got != "a1 rolled_back new daemon failed its health check; quarantine failed\n" {
		t.Fatalf("alerts = %q", got)
	}
	if !strings.Contains(journal, "open /private/channel.json: denied") {
		t.Fatalf("journal = %s", journal)
	}
}

func TestAlertIsSentWhenTheIncidentCannotBeSaved(t *testing.T) {
	s, a := newInstall(t, deadImage)
	// A directory where the incident file goes makes the write fail.
	if err := os.Mkdir(s.file("state/incident-a1-rolled_back.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), s.config(), a); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("Run = %v", err)
	}
	if got := s.read("alerts"); !strings.HasPrefix(got, "a1 rolled_back") {
		t.Fatalf("alerts = %q", got)
	}
}

func TestRunCommitsAHealthyCandidate(t *testing.T) {
	s, a := newInstall(t, newImage)
	if err := Run(context.Background(), s.config(), a); err != nil {
		t.Fatal(err)
	}
	s.assertRuns(t, newImage)
	if s.read("bin/multica.prev") != oldImage || s.read("alerts") != "" || s.read("quarantine") != "" {
		t.Fatal("commit must keep .prev and raise nothing")
	}
}

func TestRunRestoresAfterAFailedCandidate(t *testing.T) {
	for name, tc := range map[string]struct {
		candidate string
		stale     bool
	}{
		"failed exec":        {candidate: badExec},
		"dead":               {candidate: deadImage},
		"hung":               {candidate: hungImage},
		"service group exit": {candidate: killsGroup},
		"stale ack":          {candidate: newImage, stale: true},
	} {
		t.Run(name, func(t *testing.T) {
			s, a := newInstall(t, tc.candidate)
			s.stale, s.failedAt = tc.stale, new(time.Time)
			cfg := s.config()
			// The candidate rewrites the config, then a restore must undo that.
			cfg.Approve = func() error {
				return os.WriteFile(cfg.ConfigFile, []byte(`{"server_url":"new","token":"t2"}`), 0o600)
			}
			if err := Run(context.Background(), cfg, a); !errors.Is(err, ErrRolledBack) {
				t.Fatalf("Run = %v", err)
			}
			took := time.Since(*s.failedAt)
			if s.failedAt.IsZero() || took > 30*time.Second {
				t.Fatalf("recovery after detection took %s", took)
			}
			t.Logf("recovered %s after detection", took)
			s.assertRuns(t, oldImage)
			if c := s.read("config.json"); !strings.Contains(c, `"old"`) || !strings.Contains(c, `"t2"`) {
				t.Fatalf("config = %s", c)
			}
			if s.read("quarantine") != a.SHA256+"\n" || s.read("alerts") != "a1 rolled_back new daemon failed its health check\n" {
				t.Fatalf("quarantine = %q, alerts = %q", s.read("quarantine"), s.read("alerts"))
			}
		})
	}
}

func TestCancelledRunStillRestores(t *testing.T) {
	s, a := newInstall(t, hungImage)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := Run(ctx, s.config(), a); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("Run = %v", err)
	}
	s.assertRuns(t, oldImage)
}

func TestWithdrawnApprovalKeepsTheCandidateUnquarantined(t *testing.T) {
	s, a := newInstall(t, newImage)
	cfg := s.config()
	cfg.Approve = func() error { return errors.New("frozen") }
	if err := Run(context.Background(), cfg, a); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("Run = %v", err)
	}
	s.assertRuns(t, oldImage)
	if s.read("quarantine") != "" {
		t.Fatal("a candidate that never ran was quarantined")
	}
}

func TestUnusableBackupBlocksStartsAndAlerts(t *testing.T) {
	s, a := newInstall(t, deadImage)
	cfg := s.config()
	cfg.Quarantine = func(string) error { return os.WriteFile(cfg.Live+".prev", []byte("damaged"), 0o700) }
	if err := Run(context.Background(), cfg, a); !errors.Is(err, ErrBlocked) {
		t.Fatalf("Run = %v", err)
	}
	if err := Guard(cfg.Dir, cfg.Live); !errors.Is(err, ErrBlocked) || !strings.Contains(s.read("alerts"), "a1 blocked") {
		t.Fatalf("guard = %v, alerts = %q", err, s.read("alerts"))
	}
	if err := Run(context.Background(), cfg, a); !errors.Is(err, ErrPending) {
		t.Fatalf("second Run = %v", err)
	}
}

func TestAlertSurvivesACollectorOutage(t *testing.T) {
	s, a := newInstall(t, deadImage)
	s.write(t, "collector-down", "")
	if err := Run(context.Background(), s.config(), a); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("Run = %v", err)
	}
	if err := os.Remove(s.file("collector-down")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := Recover(context.Background(), s.config()); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Count(s.read("alerts"), "\n") != 1 {
		t.Fatalf("alerts = %q, want one", s.read("alerts"))
	}
}

func TestOnlyOneProcessOwnsTheInstallation(t *testing.T) {
	s, a := newInstall(t, newImage)
	cfg := s.config()
	err := journalDir(cfg.Dir).locked(func() error {
		if err := Recover(context.Background(), cfg); !errors.Is(err, ErrBusy) {
			t.Errorf("Recover = %v", err)
		}
		return Run(context.Background(), cfg, a)
	})
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("Run = %v", err)
	}
	s.assertRuns(t, oldImage)
}

// The daemon still runs when the helper dies before the stop, and it may have
// taken a task in the meantime.
func TestRecoverLeavesARunningDaemonAlone(t *testing.T) {
	s, _ := newInstall(t, newImage)
	pid := s.pgid()
	crashAt(t, s, "swap saved")
	if err := Recover(context.Background(), s.config()); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("Recover = %v", err)
	}
	if s.pgid() != pid {
		t.Fatal("restarted a running daemon")
	}
	s.assertRuns(t, oldImage)
	if !strings.Contains(s.read("alerts"), "a1 rolled_back") {
		t.Fatalf("alerts = %q", s.read("alerts"))
	}
}
