package daemon

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/internal/daemon/localenv"
)

type recordingEnvironmentReporter struct {
	mu          sync.Mutex
	calls       []environmentReportCall
	err         error
	changesOnly bool
}

type environmentReportCall struct {
	taskID string
	envs   []TaskEnvironmentReport
}

func (r *recordingEnvironmentReporter) ReportTaskEnvironments(_ context.Context, taskID string, envs []TaskEnvironmentReport) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, environmentReportCall{taskID: taskID, envs: envs})
	return r.err == nil && r.changesOnly, r.err
}

func (r *recordingEnvironmentReporter) take() []environmentReportCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	calls := r.calls
	r.calls = nil
	return calls
}

func newTestEnvironmentService(t *testing.T) (*environmentService, *recordingEnvironmentReporter) {
	t.Helper()
	reporter := &recordingEnvironmentReporter{}
	s := newEnvironmentService(Config{WorkspacesRoot: t.TempDir()}, reporter, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return s, reporter
}

func detectedEnv(taskID, key string) localenv.Environment {
	return localenv.Environment{
		Key: key, TaskID: taskID, IssueID: "issue-" + taskID, Source: localenv.SourceDetected,
		Name: "node", URL: "http://localhost:5173", Port: 5173, State: localenv.StateRunning,
		StartedAt: time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC),
	}
}

func TestEnvironmentReportSendsChangesHeartbeatsAndAFinalEmptySnapshot(t *testing.T) {
	s, reporter := newTestEnvironmentService(t)
	ctx := context.Background()
	now := time.Now()

	s.report(ctx, now)
	if calls := reporter.take(); len(calls) != 0 {
		t.Fatalf("reported %d snapshots with nothing running", len(calls))
	}

	s.detected = []localenv.Environment{detectedEnv("task-a", "detected:aaa")}
	s.report(ctx, now)
	calls := reporter.take()
	if len(calls) != 1 || calls[0].taskID != "task-a" || len(calls[0].envs) != 1 || calls[0].envs[0].URL != "http://localhost:5173" {
		t.Fatalf("first snapshot = %+v", calls)
	}

	s.report(ctx, now.Add(20*time.Second))
	if calls := reporter.take(); len(calls) != 0 {
		t.Fatalf("an unchanged snapshot was re-sent before the heartbeat: %+v", calls)
	}
	s.report(ctx, now.Add(environmentHeartbeat+time.Second))
	if calls := reporter.take(); len(calls) != 1 {
		t.Fatalf("heartbeat sent %d snapshots, want 1", len(calls))
	}

	s.detected = nil
	s.report(ctx, now.Add(2*environmentHeartbeat))
	calls = reporter.take()
	if len(calls) != 1 || calls[0].taskID != "task-a" || len(calls[0].envs) != 0 {
		t.Fatalf("after the server stopped = %+v, want one empty snapshot", calls)
	}
	s.report(ctx, now.Add(3*environmentHeartbeat))
	if calls := reporter.take(); len(calls) != 0 {
		t.Fatalf("an empty snapshot was sent again: %+v", calls)
	}
}

// A server that tells unreachable environments from the runtime heartbeat
// answers changes_only; it then gets a snapshot when one changes, and an
// unchanged one only every environmentChangesOnlyResend.
func TestEnvironmentReportSlowsTheHeartbeatWhenTheServerSaysChangesOnly(t *testing.T) {
	s, reporter := newTestEnvironmentService(t)
	reporter.changesOnly = true
	ctx := context.Background()
	now := time.Now()

	s.detected = []localenv.Environment{detectedEnv("task-a", "detected:aaa")}
	s.report(ctx, now)
	if calls := reporter.take(); len(calls) != 1 {
		t.Fatalf("first snapshot sent %d times, want 1", len(calls))
	}
	s.report(ctx, now.Add(10*environmentHeartbeat))
	if calls := reporter.take(); len(calls) != 0 {
		t.Fatalf("an unchanged snapshot was re-sent at the minute heartbeat: %+v", calls)
	}

	changed := detectedEnv("task-a", "detected:aaa")
	changed.Detail = "Remote debugging on localhost:9229"
	s.detected = []localenv.Environment{changed}
	s.report(ctx, now.Add(11*environmentHeartbeat))
	if calls := reporter.take(); len(calls) != 1 || calls[0].envs[0].Detail != changed.Detail {
		t.Fatalf("a changed snapshot = %+v, want it sent once", calls)
	}
	resent := now.Add(11*environmentHeartbeat + environmentChangesOnlyResend)
	s.report(ctx, resent.Add(-time.Second))
	if calls := reporter.take(); len(calls) != 0 {
		t.Fatalf("an unchanged snapshot was re-sent early: %+v", calls)
	}
	s.report(ctx, resent)
	if calls := reporter.take(); len(calls) != 1 {
		t.Fatalf("an unchanged snapshot was re-sent %d times after %s, want 1", len(calls), environmentChangesOnlyResend)
	}

	s.detected = nil
	s.report(ctx, resent.Add(time.Second))
	if calls := reporter.take(); len(calls) != 1 || len(calls[0].envs) != 0 {
		t.Fatalf("after the server stopped = %+v, want one empty snapshot", calls)
	}
}

// A server rolled back to one without changes_only is noticed at the next
// slow resend, and gets the minute heartbeat again from then on.
func TestEnvironmentReportReturnsToTheHeartbeatForARolledBackServer(t *testing.T) {
	s, reporter := newTestEnvironmentService(t)
	reporter.changesOnly = true
	ctx := context.Background()
	now := time.Now()
	s.detected = []localenv.Environment{detectedEnv("task-a", "detected:aaa")}
	s.report(ctx, now)
	reporter.take()

	reporter.changesOnly = false
	now = now.Add(environmentChangesOnlyResend)
	s.report(ctx, now)
	if calls := reporter.take(); len(calls) != 1 {
		t.Fatalf("slow resend sent %d snapshots, want 1", len(calls))
	}
	s.report(ctx, now.Add(environmentHeartbeat))
	if calls := reporter.take(); len(calls) != 1 {
		t.Fatalf("heartbeat after the rollback sent %d snapshots, want 1", len(calls))
	}
}

func TestReportTaskEnvironmentsReadsChangesOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"accepted":1,"changes_only":true}`, true},
		{`{"accepted":1}`, false},
		{``, false},
		{`not json`, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, tc.body)
		}))
		got, err := NewClient(srv.URL).ReportTaskEnvironments(context.Background(), "task", nil)
		srv.Close()
		if err != nil || got != tc.want {
			t.Errorf("body %q: changes_only %v, err %v; want %v, nil", tc.body, got, err, tc.want)
		}
	}
}

func TestEnvironmentReportRetriesFailuresAndDropsRefusedTasks(t *testing.T) {
	s, reporter := newTestEnvironmentService(t)
	ctx := context.Background()
	now := time.Now()
	s.detected = []localenv.Environment{detectedEnv("task-a", "detected:aaa")}

	reporter.err = errors.New("connection refused")
	s.report(ctx, now)
	reporter.err = nil
	s.report(ctx, now.Add(time.Second))
	if calls := reporter.take(); len(calls) != 2 {
		t.Fatalf("a failed snapshot was not retried: %d calls", len(calls))
	}

	s.detected = []localenv.Environment{detectedEnv("task-b", "detected:bbb")}
	reporter.err = &requestError{StatusCode: http.StatusNotFound}
	s.report(ctx, now.Add(2*time.Second))
	reporter.take()
	if _, ok := s.reported["task-b"]; ok {
		t.Fatal("a task the server refused is still tracked")
	}
}

func TestEnvironmentReportKeepsADetectedServerOnItsFirstTask(t *testing.T) {
	s, reporter := newTestEnvironmentService(t)
	ctx := context.Background()
	now := time.Now()
	s.detected = []localenv.Environment{detectedEnv("task-a", "detected:aaa")}
	s.report(ctx, now)
	reporter.take()

	// A later task reuses the directory; the same server is still task-a's.
	s.detected = []localenv.Environment{detectedEnv("task-b", "detected:aaa")}
	s.report(ctx, now.Add(time.Second))
	if calls := reporter.take(); len(calls) != 0 {
		t.Fatalf("the server moved tasks: %+v", calls)
	}
}

func TestEnvironmentServiceClosesOutTasksReportedBeforeARestart(t *testing.T) {
	s, reporter := newTestEnvironmentService(t)
	s.detected = []localenv.Environment{detectedEnv("task-a", "detected:aaa")}
	s.report(context.Background(), time.Now())
	reporter.take()

	restarted := newEnvironmentService(Config{WorkspacesRoot: filepath.Dir(filepath.Dir(s.stateDir))}, reporter, nil, s.logger)
	restarted.loadReported()
	restarted.report(context.Background(), time.Now())
	calls := reporter.take()
	if len(calls) != 1 || calls[0].taskID != "task-a" || len(calls[0].envs) != 0 {
		t.Fatalf("after restart = %+v, want an empty snapshot closing task-a", calls)
	}
}

func TestEnvironmentResolveAttributesRunningAndFinishedTasks(t *testing.T) {
	s, _ := newTestEnvironmentService(t)
	running := filepath.Join(s.workspacesRoot, "ws-1", "task-running")
	finished := filepath.Join(s.workspacesRoot, "ws-1", "task-finished")
	for _, dir := range []string{filepath.Join(running, "workdir", "app"), filepath.Join(finished, "workdir")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	untrack := s.trackTask(running, localenv.Task{TaskID: "t-run", IssueID: "i-run", WorkspaceID: "ws-1"})
	if err := execenv.WriteGCMeta(finished, execenv.GCMeta{Kind: execenv.GCKindIssue, IssueID: "i-done", TaskID: "t-done", WorkspaceID: "ws-1"}, s.logger); err != nil {
		t.Fatal(err)
	}

	if task, ok := s.resolve(filepath.Join(running, "workdir", "app")); !ok || task.TaskID != "t-run" || task.RootDir != running {
		t.Fatalf("running task resolved to %+v, %v", task, ok)
	}
	if task, ok := s.resolve(filepath.Join(finished, "workdir")); !ok || task.TaskID != "t-done" || task.IssueID != "i-done" {
		t.Fatalf("finished task resolved to %+v, %v", task, ok)
	}
	for _, dir := range []string{"/Users/me/own-project", filepath.Join(s.workspacesRoot, ".repos", "x"), s.workspacesRoot} {
		if _, ok := s.resolve(dir); ok {
			t.Fatalf("%s was attributed to a task", dir)
		}
	}
	untrack()
	if _, ok := s.resolve(filepath.Join(running, "workdir")); ok {
		t.Fatal("an untracked task without metadata still resolves")
	}

	s.detected = []localenv.Environment{{Key: "detected:x", Dir: finished, State: localenv.StateRunning}}
	if !s.servesFrom(finished) || s.servesFrom(running) {
		t.Fatal("servesFrom does not follow the detected server's directory")
	}
}

func doEnvironmentRequest(handler http.HandlerFunc, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func TestEnvironmentFocusRefusesBrowsersAndUnknownApps(t *testing.T) {
	s, _ := newTestEnvironmentService(t)
	s.detected = []localenv.Environment{detectedEnv("task-a", "detected:server")}
	d := &Daemon{logger: s.logger, environments: s}
	focus := func(body string, header map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/environments/focus", strings.NewReader(body))
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		d.environmentFocusHandler()(rec, req)
		return rec
	}
	jsonBody := map[string]string{"Content-Type": "application/json"}

	if rec := focus(`{"key":"detected:server"}`, map[string]string{"Content-Type": "application/json", "Origin": "https://evil.example"}); rec.Code != http.StatusForbidden {
		t.Fatalf("a request from a web page = %d, want 403", rec.Code)
	}
	if rec := focus(`{"key":"detected:server"}`, map[string]string{"Content-Type": "text/plain"}); rec.Code != http.StatusForbidden {
		t.Fatalf("a request a browser could send without a preflight = %d, want 403", rec.Code)
	}
	for _, key := range []string{"detected:server", "detected:gone"} {
		rec := focus(`{"key":"`+key+`"}`, jsonBody)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"reason":"gone"`) {
			t.Fatalf("focus %s = %d %s, want 404 gone: only a detected app can be brought forward", key, rec.Code, rec.Body)
		}
	}
}

func TestEnvironmentReportCarriesTheKind(t *testing.T) {
	s, reporter := newTestEnvironmentService(t)
	app := detectedEnv("task-a", "detected:app")
	app.Kind, app.URL, app.Port = localenv.KindApp, "", 0
	s.detected = []localenv.Environment{app}
	s.report(context.Background(), time.Now())
	calls := reporter.take()
	if len(calls) != 1 || calls[0].envs[0].Kind != localenv.KindApp || calls[0].envs[0].URL != "" {
		t.Fatalf("reported = %+v, want the app kind without a URL", calls)
	}
}

func TestEnvironmentHandlersRequireATaskCredential(t *testing.T) {
	s, _ := newTestEnvironmentService(t)
	d := &Daemon{logger: s.logger, environments: s}
	for path, handler := range map[string]http.HandlerFunc{
		"/environments/start": d.environmentStartHandler(),
		"/environments/stop":  d.environmentStopHandler(),
		"/environments/list":  d.environmentListHandler(),
	} {
		rec := doEnvironmentRequest(handler, path, "", `{}`)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s without a credential = %d", path, rec.Code)
		}
		rec = doEnvironmentRequest(handler, path, "mat_unknown", `{}`)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s with an unknown credential = %d", path, rec.Code)
		}
	}
}

func TestEnvironmentReportRewritesLoopbackURLsToThePublicHost(t *testing.T) {
	reporter := &recordingEnvironmentReporter{}
	s := newEnvironmentService(Config{WorkspacesRoot: t.TempDir(), EnvPublicHost: "devbox.example.ts.net"}, reporter, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	other := detectedEnv("task-a", "detected:other")
	other.URL = "http://staging.example.com:8080"
	s.detected = []localenv.Environment{detectedEnv("task-a", "detected:aaa"), other}
	s.report(context.Background(), time.Now())
	calls := reporter.take()
	if len(calls) != 1 || len(calls[0].envs) != 2 {
		t.Fatalf("reported = %+v", calls)
	}
	urls := map[string]string{}
	for _, env := range calls[0].envs {
		urls[env.Key] = env.URL
	}
	if urls["detected:aaa"] != "http://devbox.example.ts.net:5173" || urls["detected:other"] != "http://staging.example.com:8080" {
		t.Fatalf("reported URLs = %v", urls)
	}
	// The local record keeps the loopback URL the CLI prints on this machine.
	if s.detected[0].URL != "http://localhost:5173" {
		t.Fatalf("local detected URL changed to %q", s.detected[0].URL)
	}
}

func TestEnvironmentReportKeepsLocalhostWithoutAPublicHost(t *testing.T) {
	s, reporter := newTestEnvironmentService(t)
	s.detected = []localenv.Environment{detectedEnv("task-a", "detected:aaa")}
	s.report(context.Background(), time.Now())
	if calls := reporter.take(); len(calls) != 1 || calls[0].envs[0].URL != "http://localhost:5173" {
		t.Fatalf("reported = %+v, want the localhost URL unchanged", calls)
	}
	if s.bridge != nil {
		t.Fatal("a bridge was set up with no public host")
	}
}

func TestEnvironmentBridgeTargetsAreOwnedRunningLoopbackURLs(t *testing.T) {
	envs := []localenv.Environment{
		{Key: "config:web", URL: "http://localhost:41000", State: localenv.StateRunning},
		// The declared URL names a port another process owns: never bridged.
		{Key: "config:api", URL: "http://127.0.0.1:32785/app", State: localenv.StateRunning},
		{Key: "detected:a", URL: "http://localhost:5173", State: localenv.StateRunning},
		{Key: "config:starting", URL: "http://localhost:41010", State: localenv.StateStarting},
		{Key: "config:stopped", URL: "http://localhost:41020", State: localenv.StateStopped},
		{Key: "config:remote", URL: "http://staging.example.com:8080", State: localenv.StateRunning},
		{Key: "config:noport", URL: "http://localhost", State: localenv.StateRunning},
		{Key: "detected:gone", URL: "http://localhost:3000", State: localenv.StateRunning},
		// A detected database has a port but no URL.
		{Key: "detected:db", Port: 55329, State: localenv.StateRunning},
	}
	owned := map[localenv.Owned][]localenv.Listener{
		{Key: "config:web", Port: 41000}: {{PID: 123}}, {Key: "config:api", Port: 41030}: {{PID: 123}}, {Key: "detected:a", Port: 5173}: {{PID: 123}},
		{Key: "config:starting", Port: 41010}: {{PID: 123}}, {Key: "config:stopped", Port: 41020}: {{PID: 123}}, {Key: "config:remote", Port: 8080}: {{PID: 123}},
		{Key: "detected:db", Port: 55329}: {{PID: 123}},
	}
	got := bridgeTargets(envs, owned)
	if len(got) != 2 || got[0].URL != envs[0].URL || got[1].URL != envs[2].URL {
		t.Fatalf("bridgeTargets = %v, want the two owned web previews", got)
	}
}

func TestEnvironmentPublicAccessFromTailscale(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	origStatus, origLocal := tailscaleStatus, localAddress
	t.Cleanup(func() { tailscaleStatus, localAddress = origStatus, origLocal })
	running := func(context.Context) ([]byte, error) {
		return []byte(`{"BackendState":"Running","Self":{"DNSName":"devbox.example.ts.net.","TailscaleIPs":["100.101.102.103"]}}`), nil
	}
	local := func(ip net.IP) bool { return ip.String() == "100.101.102.103" }
	tailscaleStatus, localAddress = running, local

	// Off: a numeric tailnet host only rewrites URLs; no bridge without the opt-in.
	if host, bridge, cert := environmentPublicAccess(Config{EnvPublicHost: "100.101.102.103"}, logger); host != "100.101.102.103" || bridge != nil || cert != nil {
		t.Fatalf("tailscale off = %q, bridge %v; want the host and no bridge", host, bridge)
	}
	host, bridge, cert := environmentPublicAccess(Config{EnvTailscale: true}, logger)
	if host != "devbox.example.ts.net" || bridge == nil || cert == nil || cert.host != host {
		t.Fatalf("tailscale = %q, bridge %v; want its MagicDNS name and a bridge", host, bridge)
	}
	bridge.Close()
	host, bridge, cert = environmentPublicAccess(Config{EnvTailscale: true, EnvPublicHost: "env.example.com"}, logger)
	if host != "env.example.com" || bridge == nil || cert != nil {
		t.Fatalf("running with override = %q, bridge %v; want the override and a bridge", host, bridge)
	}
	bridge.Close()

	// The reported address is not on this machine: no bridge.
	localAddress = func(net.IP) bool { return false }
	if host, bridge, cert = environmentPublicAccess(Config{EnvTailscale: true}, logger); host != "" || bridge != nil || cert != nil {
		t.Fatalf("address not local = %q, bridge %v; want off", host, bridge)
	}
	// Tailscale unavailable: no bridge, and no host unless one was given.
	localAddress = local
	tailscaleStatus = func(context.Context) ([]byte, error) { return nil, errors.New("not installed") }
	if host, bridge, cert = environmentPublicAccess(Config{EnvTailscale: true}, logger); host != "" || bridge != nil || cert != nil {
		t.Fatalf("tailscale down = %q, bridge %v; want off", host, bridge)
	}
	if host, bridge, cert = environmentPublicAccess(Config{EnvTailscale: true, EnvPublicHost: "env.example.com"}, logger); host != "env.example.com" || bridge != nil || cert != nil {
		t.Fatalf("tailscale down with override = %q, bridge %v", host, bridge)
	}
}

func TestEnvironmentTailscaleCertificateRefresh(t *testing.T) {
	server := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	pair := server.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	bundle := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})
	bundle = append(bundle, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...)

	original := tailscaleCert
	t.Cleanup(func() { tailscaleCert = original })
	calls := 0
	tailscaleCert = func(_ context.Context, _ string) ([]byte, error) {
		calls++
		if calls == 2 {
			return bundle, nil
		}
		return nil, errors.New("certificate unavailable")
	}

	bridge, err := localenv.NewBridge(net.ParseIP("100.101.102.103"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bridge.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	state := environmentBridgeTLS{host: "example.com"}
	expires := server.Certificate().NotAfter
	now := expires.Add(-30 * 24 * time.Hour)

	state.refresh(t.Context(), now, bridge, logger)
	state.refresh(t.Context(), now.Add(time.Minute), bridge, logger)
	if calls != 1 || !state.expires.IsZero() {
		t.Fatalf("unavailable certificate: calls = %d, expires = %v", calls, state.expires)
	}
	state.refresh(t.Context(), now.Add(5*time.Minute), bridge, logger)
	state.refresh(t.Context(), now.Add(10*time.Minute), bridge, logger)
	if calls != 2 || !state.expires.Equal(expires) {
		t.Fatalf("valid certificate: calls = %d, expires = %v", calls, state.expires)
	}
	state.refresh(t.Context(), expires.Add(-time.Hour), bridge, logger)
	if calls != 3 || !state.expires.Equal(expires) {
		t.Fatalf("renewal failure while certificate is valid: calls = %d, expires = %v", calls, state.expires)
	}
	state.refresh(t.Context(), expires, bridge, logger)
	if calls != 4 || !state.expires.IsZero() {
		t.Fatalf("expired certificate: calls = %d, expires = %v", calls, state.expires)
	}
}
