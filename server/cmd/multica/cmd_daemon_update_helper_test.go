//go:build unix

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/releasechannel"
	"github.com/multica-ai/multica/server/internal/daemon/updatetx"
)

const (
	helperOld = "#!/bin/sh\necho 'multica 1.2.0 (commit: old)'\n"
	helperNew = "#!/bin/sh\necho 'multica 1.3.0 (commit: new)'\n"
)

// helperHost is a disposable installation with its channel, server and collector.
type helperHost struct {
	config, live, state string
	settings            helperConfig
	incidents           []updatetx.Incident
	collectorStatus     int
	collectorBody       string
	onStop              func()
	onTrial             func(context.Context) // runs while the new release is being verified
	unhealthy           bool
	refusal             error // what Preflight answers
}

func (h *helperHost) Preflight(context.Context) error   { return h.refusal }
func (*helperHost) Drain(context.Context, string) error { return nil }
func (h *helperHost) Start(context.Context) error       { return nil }

func (h *helperHost) Stop(context.Context) error {
	if h.onStop != nil {
		h.onStop()
	}
	return nil
}

func (h *helperHost) Healthy(ctx context.Context, id string) (updatetx.Ack, error) {
	data, err := os.ReadFile(h.live)
	if h.onTrial != nil && string(data) == helperNew {
		h.onTrial(ctx)
		if ctx.Err() != nil {
			return updatetx.Ack{}, ctx.Err()
		}
	}
	if h.unhealthy && string(data) == helperNew {
		return updatetx.Ack{}, errors.New("no acknowledgement")
	}
	return updatetx.Ack{AttemptID: id, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}, err
}

func (h *helperHost) save(t *testing.T) {
	t.Helper()
	data, _ := json.Marshal(h.settings)
	if err := os.WriteFile(h.config, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func newHelperHost(t *testing.T) *helperHost {
	t.Helper()
	clearDaemonTaskEnv(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := func(name string) string { return filepath.Join(root, name) }
	for _, dir := range []string{"journal", "state", "bin"} {
		if err := os.Mkdir(path(dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h := &helperHost{config: path("helper.json"), live: path("bin/multica"), state: path("state"), collectorStatus: http.StatusNoContent}
	for name, body := range map[string]string{"bin/multica": helperOld, "daemon.json": `{"token":"t"}`} {
		if err := os.WriteFile(path(name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "multica", Typeflag: tar.TypeReg, Mode: 0o700, Size: int64(len(helperNew))})
	io.WriteString(tw, helperNew)
	tw.Close()
	gz.Close()

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	var policy []byte
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/policy.json":
			w.Write(policy)
		case "/multica.tar.gz":
			w.Write(archive.Bytes())
		}
	}))
	t.Cleanup(srv.Close)
	payload, _ := json.Marshal(releasechannel.Policy{
		Schema: releasechannel.SchemaVersion, HelperProtocol: releasechannel.HelperProtocol, Generation: 1,
		ExpiresAt: time.Now().Add(time.Hour), Channel: "stable", Version: "1.3.0", OS: runtime.GOOS, Arch: runtime.GOARCH,
		ArtifactURL: srv.URL + "/multica.tar.gz", ArchiveSHA256: fmt.Sprintf("%x", sha256.Sum256(archive.Bytes())),
		BinarySHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(helperNew))), ServerMin: "1.0.0", ServerMax: "2.0.0",
	})
	policy, _ = json.Marshal(map[string][]byte{"payload": payload, "signature": ed25519.Sign(priv, payload)})

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/config" {
			w.Write([]byte(`{"server_version":"1.5.0"}`))
			return
		}
		var in updatetx.Incident
		if json.NewDecoder(r.Body).Decode(&in) == nil && h.collectorStatus < 300 && !strings.Contains(h.collectorBody, "ignored") {
			h.incidents = append(h.incidents, in)
		}
		w.Header().Set("Location", "/api/config") // a redirect is no acknowledgement
		w.WriteHeader(h.collectorStatus)
		io.WriteString(w, h.collectorBody)
	}))
	t.Cleanup(api.Close)

	h.settings = helperConfig{
		JournalDir: path("journal"), StateDir: h.state, Live: h.live, DaemonConfig: path("daemon.json"),
		Unit: "multica.service", HealthURL: "http://127.0.0.1:1/health", Host: "host-a",
		ServerURL: api.URL, CollectorURL: api.URL + "/incidents", Enabled: true,
		PolicyURL: srv.URL + "/policy.json", ArtifactOrigin: srv.URL, Channel: "stable", PublicKey: pub,
	}
	h.save(t)
	oldTransport, oldSupervisor := helperTransport, helperSupervisor
	t.Cleanup(func() { helperTransport, helperSupervisor = oldTransport, oldSupervisor })
	helperTransport = srv.Client().Transport
	helperSupervisor = func(helperConfig, string) updatetx.Supervisor { return h }
	return h
}

func (h *helperHost) assertLive(t *testing.T, want string) {
	t.Helper()
	if got, err := os.ReadFile(h.live); err != nil || string(got) != want {
		t.Fatalf("live = %q, %v", got, err)
	}
}

func TestUpdateHelperInstallsTheApprovedRelease(t *testing.T) {
	h := newHelperHost(t)
	if err := runUpdateHelper(context.Background(), h.config, true); err != nil {
		t.Fatal(err)
	}
	h.assertLive(t, helperNew)
}

func TestUpdateHelperRechecksApprovalAfterTheStop(t *testing.T) {
	h := newHelperHost(t)
	h.onStop = func() {
		h.settings.Frozen = true
		h.save(t)
	}
	if err := runUpdateHelper(context.Background(), h.config, true); !errors.Is(err, updatetx.ErrRolledBack) {
		t.Fatalf("run = %v", err)
	}
	h.assertLive(t, helperOld)
	if len(h.incidents) != 1 || h.incidents[0].Reason != "approval withdrawn" {
		t.Fatalf("incidents = %+v", h.incidents)
	}
}

// The daemon is stopped during the recheck, so a silent channel must not keep it down.
func TestUpdateHelperBoundsTheRecheck(t *testing.T) {
	h := newHelperHost(t)
	old := approvalTimeout
	t.Cleanup(func() { approvalTimeout = old })
	approvalTimeout = 200 * time.Millisecond
	h.onStop = func() { helperTransport = silentTransport{} }
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	if err := runUpdateHelper(ctx, h.config, true); !errors.Is(err, updatetx.ErrRolledBack) {
		t.Fatalf("run = %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("recheck was not bounded: took %s", elapsed)
	}
	h.assertLive(t, helperOld)
}

// silentTransport never answers.
type silentTransport struct{}

func (silentTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

// A Multica webhook answers 200 to an event it drops, such as for a paused autopilot.
func TestUpdateHelperKeepsAnIncidentTheCollectorDropped(t *testing.T) {
	h := newHelperHost(t)
	h.unhealthy, h.collectorStatus, h.collectorBody = true, http.StatusOK, `{"status":"ignored","reason":"autopilot_paused"}`
	if err := runUpdateHelper(context.Background(), h.config, true); !errors.Is(err, updatetx.ErrRolledBack) {
		t.Fatalf("run = %v", err)
	}
	outbox := func() int {
		kept, _ := filepath.Glob(filepath.Join(h.settings.JournalDir, "incident-*.json"))
		return len(kept)
	}
	if outbox() != 1 {
		t.Fatalf("a dropped incident left the outbox")
	}
	h.collectorBody = `{"status":"accepted","run_id":"r"}`
	for range 2 { // the second run has nothing left to send
		if err := runUpdateHelper(context.Background(), h.config, false); err != nil {
			t.Fatal(err)
		}
	}
	if outbox() != 0 || len(h.incidents) != 1 || h.incidents[0].Result != "rolled_back" {
		t.Fatalf("outbox %d, incidents = %+v", outbox(), h.incidents)
	}
}

// The URL of a webhook is its credential, and the helper prints this error to the journal.
func TestPostIncidentKeepsTheCollectorURLOutOfErrors(t *testing.T) {
	const secret = "/api/webhooks/autopilots/s3cr3t-token"
	refuse := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }
	hangUp := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	// What the collector sends back is not ours to print either: a proxy can echo the request.
	redirect := func(to string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header()["Location"] = []string{to}
			w.WriteHeader(http.StatusFound)
		}
	}
	answer := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }
	}
	for name, handler := range map[string]http.HandlerFunc{"refused": refuse, "hung up": hangUp, "not listening": nil, "malformed": nil,
		"redirect": redirect("https://elsewhere.test" + secret), "malformed redirect": redirect("https://elsewhere.test:s3cr3t/%zz"),
		"echoed status": answer(`{"status":"s3cr3t"}`), "echoed text": answer(`{"s3cr3t`), "accepted": func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"status":"accepted"}`)
		}} {
		srv := httptest.NewServer(handler)
		target := srv.URL + secret
		if handler == nil {
			srv.Close()
		} else {
			t.Cleanup(srv.Close)
		}
		if name == "malformed" {
			target = "https://collector.test:port" + secret + "%zz"
		}
		err := postIncident(target)(context.Background(), updatetx.Incident{ID: "a", Result: "blocked"})
		if (err == nil) != (name == "accepted") {
			t.Errorf("%s: error = %v", name, err)
		}
		if err != nil && (strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "webhooks") || strings.Contains(err.Error(), "zz")) {
			t.Errorf("%s: the error shows the URL: %v", name, err)
		}
	}
}

func TestPostIncidentNeedsAcceptance(t *testing.T) {
	for body, accepted := range map[string]bool{
		"": true, "ok": true, `{}`: true, `{"status":"accepted"}`: true,
		`{"status":"ignored"}`: false, `{"status":"skipped","run_id":"r"}`: false, `{"status":"duplicate"}`: false,
		`{"status":""}`: false, `{"status":null}`: false, `{"status":"ignored","rea`: false,
		strings.Repeat(" ", 64<<10) + `{"status":"ignored"}`:       false,
		`{"status":"accepted"}` + strings.Repeat(" ", 64<<10):      false, // too long to judge, so it is sent again
		`{"status":"accepted"}` + strings.Repeat(" ", (64<<10)-21): true,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }))
		err := postIncident(srv.URL)(context.Background(), updatetx.Incident{ID: "a", Result: "blocked"})
		srv.Close()
		if (err == nil) != accepted {
			t.Errorf("answer %q: %v", body, err)
		}
	}
}

// The connection drops inside the answer: the incident must stay in the outbox.
func TestUpdateHelperKeepsAnIncidentAfterACutAnswer(t *testing.T) {
	h := newHelperHost(t)
	h.unhealthy, h.collectorStatus = true, http.StatusOK
	full := `{"status":"accepted"}` + strings.Repeat(" ", (64<<10)-21) // parses up to the read limit
	body := "accepted"
	cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)+1))
		io.WriteString(w, body)
	}))
	t.Cleanup(cut.Close)
	h.settings.CollectorURL = cut.URL
	h.save(t)
	outbox := func() int {
		kept, _ := filepath.Glob(filepath.Join(h.settings.JournalDir, "incident-*.json"))
		return len(kept)
	}
	if err := runUpdateHelper(context.Background(), h.config, true); !errors.Is(err, updatetx.ErrRolledBack) {
		t.Fatalf("run = %v", err)
	}
	if outbox() != 1 {
		t.Fatal("a cut answer acknowledged the incident")
	}
	body = full
	if err := runUpdateHelper(context.Background(), h.config, false); err != nil {
		t.Fatal(err)
	}
	if outbox() != 1 {
		t.Fatal("an answer cut at the read limit acknowledged the incident")
	}
}

func TestUpdateHelperQuarantinesAFailedRelease(t *testing.T) {
	h := newHelperHost(t)
	h.unhealthy, h.collectorStatus = true, http.StatusFound
	if err := runUpdateHelper(context.Background(), h.config, true); !errors.Is(err, updatetx.ErrRolledBack) {
		t.Fatalf("run = %v", err)
	}
	h.assertLive(t, helperOld)

	// Frozen: nothing is installed, but the unacknowledged alert is sent again.
	h.settings.Frozen, h.collectorStatus = true, http.StatusOK
	h.save(t)
	if err := runUpdateHelper(context.Background(), h.config, false); err != nil {
		t.Fatal(err)
	}
	if len(h.incidents) != 1 || h.incidents[0].Result != "rolled_back" {
		t.Fatalf("incidents = %+v", h.incidents)
	}
	if err := runUpdateHelper(context.Background(), h.config, true); !errors.Is(err, releasechannel.ErrFrozen) {
		t.Fatalf("frozen run = %v", err)
	}

	h.settings.Frozen, h.unhealthy = false, false
	h.save(t)
	if err := runUpdateHelper(context.Background(), h.config, true); err == nil || !strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("run after rollback = %v", err)
	}
	h.assertLive(t, helperOld)
}

func TestUpdateHelperRefusesAnUnsafeConfig(t *testing.T) {
	h := newHelperHost(t)
	valid := h.settings
	full, _ := json.Marshal(valid)
	write := func(data string) error { return os.WriteFile(h.config, []byte(data), 0o600) }
	without := func(change func()) error {
		h.settings = valid
		change()
		h.save(t)
		return nil
	}
	for name, tc := range map[string]struct {
		want   string // the rule that must be the one refusing
		change func() error
	}{
		"mistyped key":           {"unknown field", func() error { return write(strings.Replace(string(full), "{", `{"frozzen":true,`, 1)) }},
		"missing key":            {"are required", func() error { return without(func() { h.settings.Host = "" }) }},
		"missing state dir":      {"are required", func() error { return without(func() { h.settings.StateDir = "" }) }},
		"trailing data":          {"trailing data", func() error { return write(string(full) + "{}") }},
		"relative journal":       {"absolute", func() error { return without(func() { h.settings.JournalDir = "journal" }) }},
		"relative state dir":     {"absolute", func() error { return without(func() { h.settings.StateDir = "state" }) }},
		"relative live":          {"absolute", func() error { return without(func() { h.settings.Live = "multica" }) }},
		"relative daemon config": {"absolute", func() error { return without(func() { h.settings.DaemonConfig = "daemon.json" }) }},
		"writable by others": {"writable", func() error {
			if err := write(string(full)); err != nil {
				return err
			}
			return os.Chmod(h.config, 0o620)
		}},
	} {
		if err := tc.change(); err != nil {
			t.Fatal(err)
		}
		if err := runUpdateHelper(context.Background(), h.config, true); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
		if err := os.Chmod(h.config, 0o600); err != nil {
			t.Fatal(err)
		}
		h.assertLive(t, helperOld)
	}
}

func TestUpdateHelperRunsOneAtATime(t *testing.T) {
	h := newHelperHost(t)
	var second error
	h.onTrial = func(ctx context.Context) { second = runUpdateHelper(ctx, h.config, true) }
	if err := runUpdateHelper(context.Background(), h.config, true); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(second, updatetx.ErrBusy) || !nothingToDo(second) {
		t.Fatalf("overlapping run = %v", second)
	}
	h.assertLive(t, helperNew)
}

func TestUpdateHelperHoldsItsLockWhileStaging(t *testing.T) {
	h := newHelperHost(t)
	next := helperTransport
	var second error
	var once sync.Once
	helperTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		once.Do(func() { second = runUpdateHelper(r.Context(), h.config, true) })
		return next.RoundTrip(r)
	})
	if err := runUpdateHelper(context.Background(), h.config, true); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(second, updatetx.ErrBusy) {
		t.Fatalf("overlapping run = %v", second)
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Compares deadlines rather than racing them, so a loaded host cannot fail it.
func TestUpdateHelperGivesTheInstallItsOwnDeadline(t *testing.T) {
	h := newHelperHost(t)
	oldStage, oldInstall := stageTimeout, installTimeout
	t.Cleanup(func() { stageTimeout, installTimeout = oldStage, oldInstall })
	stageTimeout, installTimeout = 10*time.Second, 20*time.Second // both under the health check's own
	var stage, install time.Time
	next := helperTransport
	helperTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, ".tar.gz") {
			stage, _ = r.Context().Deadline()
		}
		return next.RoundTrip(r)
	})
	h.onTrial = func(ctx context.Context) { install, _ = ctx.Deadline() }
	if err := runUpdateHelper(context.Background(), h.config, true); err != nil {
		t.Fatal(err)
	}
	if stage.IsZero() || !install.After(stage) {
		t.Fatalf("stage deadline %v, install deadline %v", stage, install)
	}
}

// An interrupted install puts the daemon back and leaves the release usable.
func TestUpdateHelperCommandRollsBackOnAStopSignal(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			h := newHelperHost(t)
			h.onTrial = func(ctx context.Context) {
				if err := syscall.Kill(os.Getpid(), sig); err != nil {
					t.Error(err)
				}
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second):
					t.Error("the signal did not cancel the install")
				}
			}
			if err := executeHelper(t, h.config, "run"); !errors.Is(err, updatetx.ErrRolledBack) {
				t.Fatalf("run = %v", err)
			}
			h.assertLive(t, helperOld)
			if len(h.incidents) != 1 || h.incidents[0].Reason != "install interrupted" {
				t.Fatalf("incidents = %+v", h.incidents)
			}
			h.onTrial = nil
			if err := executeHelper(t, h.config, "run"); err != nil {
				t.Fatalf("next run = %v", err)
			}
			h.assertLive(t, helperNew)
		})
	}
}

func executeHelper(t *testing.T, config, sub string) error {
	t.Helper()
	rootCmd.SetArgs([]string{"daemon", "update-helper", sub, "--config", config})
	defer rootCmd.SetArgs(nil)
	return rootCmd.ExecuteContext(context.Background())
}

// The command's error is its exit code, which the timer's unit reports.
func TestUpdateHelperCommandSeparatesNothingToDoFromFailure(t *testing.T) {
	h := newHelperHost(t)
	h.unhealthy = true
	if err := executeHelper(t, h.config, "run"); !errors.Is(err, updatetx.ErrRolledBack) {
		t.Fatalf("failed release = %v", err)
	}
	if err := executeHelper(t, h.config, "run"); err == nil {
		t.Fatal("a quarantined release still approved is not a success")
	}
	for name, change := range map[string]func(){
		"frozen":   func() { h.settings.Frozen = true },
		"disabled": func() { h.settings.Enabled = false },
		"pinned":   func() { h.settings.VersionPin = "1.2.0" },
	} {
		h = newHelperHost(t)
		change()
		h.save(t)
		if err := executeHelper(t, h.config, "run"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		h.assertLive(t, helperOld)
	}
	h = newHelperHost(t)
	for attempt := range 2 { // the second finds the release installed
		if err := executeHelper(t, h.config, "run"); err != nil {
			t.Fatalf("attempt %d: %v", attempt+1, err)
		}
	}
	if !nothingToDo(fmt.Errorf("update: installation not ready: %w", updatetx.ErrNotIdle)) {
		t.Error("a busy daemon is not a failure")
	}
}

// An installation that cannot be updated is refused before anything is fetched.
func TestUpdateHelperRefusesTheInstallationBeforeDownloading(t *testing.T) {
	unsupported := errors.New("unsupported supervisor")
	for _, refusal := range []error{unsupported, updatetx.ErrNotIdle} {
		h := newHelperHost(t)
		h.refusal = refusal
		channel, requests := helperTransport, 0
		helperTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
			requests++
			return channel.RoundTrip(r)
		})
		if err := runUpdateHelper(context.Background(), h.config, true); !errors.Is(err, refusal) || requests != 0 {
			t.Errorf("%v: run = %v after %d channel requests", refusal, err, requests)
		}
		if err := runUpdateHelper(context.Background(), h.config, false); err != nil {
			t.Errorf("%v: recover = %v", refusal, err)
		}
		h.assertLive(t, helperOld)
	}
}

// Without its own copy as the required guard, an older guard would be accepted.
func TestUpdateHelperSupervisorRequiresTheHelpersGuard(t *testing.T) {
	var guard string
	switch s := helperSupervisor(helperConfig{Unit: "multica.service"}, "/opt/helper").(type) {
	case updatetx.Systemd:
		if runtime.GOOS != "darwin" {
			guard = s.Guard
		}
	case updatetx.Launchd:
		if runtime.GOOS == "darwin" {
			guard = s.Guard
		}
	}
	if guard != "/opt/helper" {
		t.Fatalf("guard of the supervisor for %s = %q", runtime.GOOS, guard)
	}
}

func TestUpdateHelperUsesLaunchdOnMacOS(t *testing.T) {
	t.Setenv("HOME", "/Users/someone")
	got, ok := platformSupervisor("darwin", helperConfig{Unit: "ai.example.daemon"}, "/opt/helper").(updatetx.Launchd)
	if !ok || got.Guard != "/opt/helper" || got.Plist != "/Users/someone/Library/LaunchAgents/ai.example.daemon.plist" {
		t.Fatalf("supervisor = %+v", got)
	}
}

func TestUpdateGuardBecomesOnlyTheBinaryItChecked(t *testing.T) {
	dir, live := t.TempDir(), filepath.Join(t.TempDir(), "multica")
	if err := os.WriteFile(live, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	var ran []string
	old := execImage
	t.Cleanup(func() { execImage = old })
	execImage = func(path string, argv, _ []string) error {
		ran = append([]string{path}, argv...)
		return nil
	}
	if err := guardStart(dir, live, []string{"/usr/bin/other"}); err == nil || ran != nil {
		t.Fatalf("another binary: %v, ran %v", err, ran)
	}
	if err := guardStart(dir, live, nil); err != nil || ran != nil {
		t.Fatalf("check only: %v, ran %v", err, ran)
	}
	if err := guardStart(dir, live, []string{live, "daemon", "start"}); err != nil || !slices.Equal(ran, []string{live, live, "daemon", "start"}) {
		t.Fatalf("start: %v, ran %v", err, ran)
	}
	ran = nil
	if err := os.WriteFile(filepath.Join(dir, "journal.json"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := guardStart(dir, live, []string{live}); !errors.Is(err, updatetx.ErrBlocked) || ran != nil {
		t.Fatalf("blocked: %v, ran %v", err, ran)
	}
}
