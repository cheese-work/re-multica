//go:build unix

package releasechannel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	liveBytes  = "live-binary-must-not-change"
	goodScript = "#!/bin/sh\n" +
		"if [ -n \"$MULTICA_TOKEN\" ] || [ -n \"$MULTICA_SERVER_URL\" ]; then echo leaked >&2; exit 3; fi\n" +
		"echo 'multica 1.3.0 (commit: test, built: 2026-12-21T00:00:00Z)'\n" +
		"echo 'go: go1.27.4, os/arch: test'\n"
)

type entry struct {
	name     string
	typ      byte
	body     []byte
	linkname string
}

// fixture serves one signed policy and one artifact over TLS. Tests mutate the
// policy, binary or archive before publish, or tamper with them after.
type fixture struct {
	t    *testing.T
	srv  *httptest.Server
	priv ed25519.PrivateKey
	cfg  Config
	p    Policy
	live string

	binary     []byte
	entries    []entry
	rawPayload []byte

	mu          sync.Mutex
	archive     []byte
	policyBody  []byte
	requests    int
	credentials bool
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("staging supports tar.gz platforms only")
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, priv: priv, binary: []byte(goodScript)}
	mux := http.NewServeMux()
	serve := func(get func() []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			f.requests++
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				f.credentials = true
			}
			body := get()
			f.mu.Unlock()
			w.Write(body)
		}
	}
	mux.HandleFunc("/policy.json", serve(func() []byte { return f.policyBody }))
	mux.HandleFunc("/artifacts/multica.tar.gz", serve(func() []byte { return f.archive }))
	mux.HandleFunc("/redirect/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.TrimPrefix(r.URL.Path, "/redirect"), http.StatusFound)
	})
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)

	root := t.TempDir()
	f.live = filepath.Join(root, "bin", "multica")
	if err := os.MkdirAll(filepath.Dir(f.live), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.live, []byte(liveBytes), 0o755); err != nil {
		t.Fatal(err)
	}
	f.cfg = Config{
		Enabled:        true,
		PolicyURL:      f.srv.URL + "/policy.json",
		PublicKey:      pub,
		ArtifactOrigin: f.srv.URL,
		Channel:        "stable",
		CurrentVersion: "1.2.0",
		ServerVersion:  "0.17.0",
		StateDir:       filepath.Join(root, "state"),
		LiveExecutable: f.live,
		Transport:      f.srv.Client().Transport,
		ProbeTimeout:   5 * time.Second,
	}
	f.p = Policy{
		Schema:         SchemaVersion,
		Channel:        "stable",
		Generation:     5,
		ExpiresAt:      time.Now().Add(time.Hour).UTC(),
		Version:        "1.3.0",
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		ArtifactURL:    f.srv.URL + "/artifacts/multica.tar.gz",
		ServerMin:      "0.16.0",
		ServerMax:      "0.18.0",
		HelperProtocol: HelperProtocol,
	}
	return f
}

func (f *fixture) publish() {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.entries == nil {
		f.entries = []entry{
			{name: "multica_1.3.0/", typ: tar.TypeDir},
			{name: "multica_1.3.0/LICENSE", typ: tar.TypeReg, body: []byte("license")},
			{name: "multica_1.3.0/multica", typ: tar.TypeReg, body: f.binary},
		}
	}
	if f.archive == nil {
		f.archive = tarGz(f.t, f.entries)
	}
	if f.p.ArchiveSHA256 == "" {
		f.p.ArchiveSHA256 = sha256Hex(f.archive)
	}
	if f.p.BinarySHA256 == "" {
		f.p.BinarySHA256 = sha256Hex(f.binary)
	}
	if f.policyBody == nil {
		payload := f.rawPayload
		if payload == nil {
			payload = mustJSON(f.p)
		}
		f.policyBody = mustJSON(Envelope{Payload: payload, Signature: ed25519.Sign(f.priv, payload)})
	}
}

func (f *fixture) counts() (requests int, credentials bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests, f.credentials
}

func (f *fixture) stage() (*Staged, error) {
	f.t.Helper()
	return Stage(context.Background(), f.cfg)
}

func (f *fixture) seedState(st State) {
	f.t.Helper()
	if err := os.MkdirAll(f.cfg.StateDir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.cfg.StateDir, stateFileName), mustJSON(st), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// assertNothingInstalled checks the live executable is byte-identical and that
// no staged binary was left behind.
func (f *fixture) assertNothingInstalled() {
	f.t.Helper()
	got, err := os.ReadFile(f.live)
	if err != nil || string(got) != liveBytes {
		f.t.Fatalf("live executable changed: %q, %v", got, err)
	}
	staged, _ := filepath.Glob(filepath.Join(f.cfg.StateDir, "*.staged"))
	if len(staged) != 0 {
		f.t.Fatalf("staged binaries left behind: %v", staged)
	}
}

func tarGz(t *testing.T, entries []entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o755, Size: int64(len(e.body)), Linkname: e.linkname}
		if e.typ != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestStageApprovedReleaseWithoutInstalling(t *testing.T) {
	t.Setenv("MULTICA_TOKEN", "daemon-secret")
	t.Setenv("MULTICA_SERVER_URL", "https://server.invalid")
	f := newFixture(t)
	f.publish()

	staged, err := f.stage()
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if staged.Version != "1.3.0" || staged.Generation != 5 || staged.BinarySHA256 != sha256Hex(f.binary) {
		t.Fatalf("staged = %+v", staged)
	}
	if filepath.Dir(staged.Path) != f.cfg.StateDir {
		t.Fatalf("staged outside the state directory: %s", staged.Path)
	}
	got, err := os.ReadFile(staged.Path)
	if err != nil || !bytes.Equal(got, f.binary) {
		t.Fatalf("staged bytes differ: %v", err)
	}
	live, _ := os.ReadFile(f.live)
	if string(live) != liveBytes {
		t.Fatalf("live executable changed")
	}
	if _, credentials := f.counts(); credentials {
		t.Fatal("channel requests carried credentials")
	}
	st, err := loadState(f.cfg.StateDir)
	if err != nil || st.Generation != 5 || st.PayloadSHA256 == "" {
		t.Fatalf("state = %+v, %v", st, err)
	}
	probes, _ := filepath.Glob(filepath.Join(f.cfg.StateDir, ".probe-*"))
	if len(probes) != 0 {
		t.Fatalf("probe directories left behind: %v", probes)
	}
}

func TestStageIdenticalRetryIsAllowed(t *testing.T) {
	f := newFixture(t)
	f.publish()
	for i := 0; i < 2; i++ {
		if _, err := f.stage(); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
}

func TestStageCleanSecondInstallation(t *testing.T) {
	f := newFixture(t)
	f.publish()
	if _, err := f.stage(); err != nil {
		t.Fatalf("first installation: %v", err)
	}
	second := f.cfg
	second.StateDir = filepath.Join(filepath.Dir(f.cfg.StateDir), "second-state")
	staged, err := Stage(context.Background(), second)
	if err != nil {
		t.Fatalf("second installation: %v", err)
	}
	if filepath.Dir(staged.Path) != second.StateDir {
		t.Fatalf("second installation staged into %s", staged.Path)
	}
	if st, _ := loadState(f.cfg.StateDir); st.Generation != 5 {
		t.Fatalf("first installation state changed: %+v", st)
	}
}

func TestStageOptOutAndFreezeFetchNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(*Config)
		want   error
	}{
		"opt-out": {func(c *Config) { c.Enabled = false }, ErrDisabled},
		"freeze":  {func(c *Config) { c.Frozen = true }, ErrFrozen},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.publish()
			tc.mutate(&f.cfg)
			if _, err := f.stage(); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if requests, _ := f.counts(); requests != 0 {
				t.Fatalf("made %d requests while %s", requests, name)
			}
			f.assertNothingInstalled()
		})
	}
}

func TestStageRejects(t *testing.T) {
	otherPub, _, _ := ed25519.GenerateKey(nil)
	cases := []struct {
		name   string
		before func(*fixture)
		after  func(*fixture)
		want   error
	}{
		{name: "tampered payload", after: func(f *fixture) {
			var env Envelope
			json.Unmarshal(f.policyBody, &env)
			env.Payload = bytes.Replace(env.Payload, []byte(`"1.3.0"`), []byte(`"1.3.1"`), 1)
			f.policyBody = mustJSON(env)
		}},
		{name: "wrong signing key", before: func(f *fixture) { f.cfg.PublicKey = otherPub }},
		{name: "unsigned envelope", after: func(f *fixture) { f.policyBody = mustJSON(Envelope{Payload: mustJSON(f.p)}) }},
		{name: "tampered archive", after: func(f *fixture) {
			f.archive = tarGz(f.t, []entry{{name: "multica", typ: tar.TypeReg, body: []byte("evil")}})
		}},
		{name: "binary digest mismatch", before: func(f *fixture) { f.p.BinarySHA256 = sha256Hex([]byte("other")) }},
		{name: "uppercase digest", before: func(f *fixture) { f.p.BinarySHA256 = strings.ToUpper(sha256Hex(f.binary)) }},
		{name: "unknown policy field", before: func(f *fixture) {
			f.publish()
			var m map[string]any
			json.Unmarshal(mustJSON(f.p), &m)
			m["install_now"] = true
			f.rawPayload, f.policyBody = mustJSON(m), nil
		}},
		{name: "unknown schema", before: func(f *fixture) { f.p.Schema = 2 }},
		{name: "wrong channel", before: func(f *fixture) { f.p.Channel = "beta" }},
		{name: "expired", before: func(f *fixture) { f.p.ExpiresAt = time.Now().Add(-time.Minute) }},
		{name: "wrong platform", before: func(f *fixture) { f.p.OS = "plan9" }},
		{name: "wrong architecture", before: func(f *fixture) { f.p.Arch = "mips" }},
		{name: "helper protocol mismatch", before: func(f *fixture) { f.p.HelperProtocol = HelperProtocol + 1 }},
		{name: "server newer than range", before: func(f *fixture) { f.cfg.ServerVersion = "0.19.0" }},
		{name: "server older than range", before: func(f *fixture) { f.cfg.ServerVersion = "0.15.9" }},
		{name: "unknown server version", before: func(f *fixture) { f.cfg.ServerVersion = "" }},
		{name: "not newer", before: func(f *fixture) { f.p.Version = "1.2.0" }},
		{name: "unknown version", before: func(f *fixture) { f.p.Version = "1.3.0-rc1" }},
		{name: "pin conflict", before: func(f *fixture) { f.cfg.VersionPin = "1.4.0" }},
		{name: "replayed generation", before: func(f *fixture) { f.seedState(State{Generation: 6, PayloadSHA256: "x"}) }},
		{name: "conflicting generation", before: func(f *fixture) { f.seedState(State{Generation: 5, PayloadSHA256: "other"}) }},
		{name: "quarantined binary", before: func(f *fixture) {
			f.seedState(State{Quarantined: []string{sha256Hex(f.binary)}})
		}},
		{name: "plain HTTP policy", before: func(f *fixture) { f.cfg.PolicyURL = strings.Replace(f.cfg.PolicyURL, "https:", "http:", 1) }},
		{name: "artifact on another origin", before: func(f *fixture) { f.p.ArtifactURL = "https://artifacts.invalid/multica.tar.gz" }},
		{name: "artifact path escape", before: func(f *fixture) { f.p.ArtifactURL = f.srv.URL + "/artifacts/../policy.json" }},
		{name: "artifact encoded escape", before: func(f *fixture) { f.p.ArtifactURL = f.srv.URL + "/artifacts/%2e%2e/policy.json" }},
		{name: "artifact with credentials", before: func(f *fixture) {
			f.p.ArtifactURL = strings.Replace(f.p.ArtifactURL, "https://", "https://user:pass@", 1)
		}},
		{name: "policy redirect", before: func(f *fixture) { f.cfg.PolicyURL = f.srv.URL + "/redirect/policy.json" }, want: errRedirect},
		{name: "artifact redirect", before: func(f *fixture) { f.p.ArtifactURL = f.srv.URL + "/redirect/artifacts/multica.tar.gz" }, want: errRedirect},
		{name: "oversized policy", after: func(f *fixture) { f.policyBody = bytes.Repeat([]byte(" "), maxPolicyBytes+1) }},
		{name: "oversized archive", before: func(f *fixture) { f.cfg.MaxArchiveBytes = 64 }},
		{name: "decompression bomb", before: func(f *fixture) {
			f.binary = append([]byte(goodScript), make([]byte, 1<<20)...)
			f.cfg.MaxArchiveBytes = 64 << 10
		}},
		{name: "symlink entry", before: func(f *fixture) {
			f.entries = []entry{{name: "multica", typ: tar.TypeSymlink, linkname: "/bin/sh"}}
		}},
		{name: "hardlink entry", before: func(f *fixture) {
			f.entries = []entry{{name: "other", typ: tar.TypeReg, body: f.binary}, {name: "multica", typ: tar.TypeLink, linkname: "other"}}
		}},
		{name: "escaping entry", before: func(f *fixture) { f.entries = []entry{{name: "../multica", typ: tar.TypeReg, body: f.binary}} }},
		{name: "absolute entry", before: func(f *fixture) { f.entries = []entry{{name: "/multica", typ: tar.TypeReg, body: f.binary}} }},
		{name: "duplicate binary", before: func(f *fixture) {
			f.entries = []entry{{name: "a/multica", typ: tar.TypeReg, body: f.binary}, {name: "b/multica", typ: tar.TypeReg, body: f.binary}}
		}},
		{name: "missing binary", before: func(f *fixture) { f.entries = []entry{{name: "README", typ: tar.TypeReg, body: []byte("x")}} }},
		{name: "relative state directory", before: func(f *fixture) { f.cfg.StateDir = "state" }},
		{name: "shared state directory", before: func(f *fixture) {
			os.MkdirAll(f.cfg.StateDir, 0o700)
			os.Chmod(f.cfg.StateDir, 0o755)
		}},
		{name: "linked state directory", before: func(f *fixture) {
			target := f.cfg.StateDir + "-target"
			os.MkdirAll(target, 0o700)
			os.Symlink(target, f.cfg.StateDir)
		}},
		{name: "wrong probe version", before: func(f *fixture) {
			f.binary = []byte("#!/bin/sh\necho 'multica 1.2.9 (commit: x)'\n")
		}},
		{name: "failing probe", before: func(f *fixture) { f.binary = []byte("#!/bin/sh\nexit 1\n") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			if tc.before != nil {
				tc.before(f)
			}
			f.publish()
			if tc.after != nil {
				f.mu.Lock()
				tc.after(f)
				f.mu.Unlock()
			}
			want := tc.want
			if want == nil {
				want = ErrRejected
			}
			staged, err := f.stage()
			if !errors.Is(err, want) {
				t.Fatalf("err = %v, want %v (staged %+v)", err, want, staged)
			}
			f.assertNothingInstalled()
		})
	}
}

func TestStageRejectsHungProbeWithinTimeout(t *testing.T) {
	f := newFixture(t)
	f.binary = []byte("#!/bin/sh\nexec sleep 30\n")
	f.cfg.ProbeTimeout = 200 * time.Millisecond
	f.publish()
	start := time.Now()
	if _, err := f.stage(); !errors.Is(err, ErrRejected) {
		t.Fatalf("err = %v, want ErrRejected", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("hung probe took %s", elapsed)
	}
	f.assertNothingInstalled()
}

func TestStageRejectsStagedFileChangedBeforeProbe(t *testing.T) {
	f := newFixture(t)
	f.publish()
	if err := checkConfig(&f.cfg); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(f.cfg.StateDir, "multica-1.3.0.staged")
	if err := os.WriteFile(staged, []byte("#!/bin/sh\necho 'multica 1.3.0'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := f.p
	if err := probe(context.Background(), f.cfg, staged, &p); !errors.Is(err, ErrRejected) {
		t.Fatalf("err = %v, want ErrRejected", err)
	}
}
