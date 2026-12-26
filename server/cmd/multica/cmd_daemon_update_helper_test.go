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
	"strings"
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
	onStop              func()
	unhealthy           bool
}

func (h *helperHost) Preflight(context.Context) error { return nil }
func (h *helperHost) Start(context.Context) error     { return nil }

func (h *helperHost) Stop(context.Context) error {
	if h.onStop != nil {
		h.onStop()
	}
	return nil
}

func (h *helperHost) Healthy(_ context.Context, id string) (updatetx.Ack, error) {
	data, err := os.ReadFile(h.live)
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
		if json.NewDecoder(r.Body).Decode(&in) == nil && h.collectorStatus < 300 {
			h.incidents = append(h.incidents, in)
		}
		w.Header().Set("Location", "/api/config") // a redirect is no acknowledgement
		w.WriteHeader(h.collectorStatus)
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
	for name, change := range map[string]func() error{
		"mistyped key": func() error { return os.WriteFile(h.config, []byte(`{"frozzen":true}`), 0o600) },
		"missing keys": func() error { return os.WriteFile(h.config, []byte(`{}`), 0o600) },
		"writable by others": func() error {
			h.save(t)
			return os.Chmod(h.config, 0o620)
		},
	} {
		if err := change(); err != nil {
			t.Fatal(err)
		}
		if err := runUpdateHelper(context.Background(), h.config, true); err == nil {
			t.Errorf("%s: accepted", name)
		}
		h.assertLive(t, helperOld)
	}
}
