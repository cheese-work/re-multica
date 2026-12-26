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
	"slices"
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

// Envelope is the wire format a release administrator signs and publishes.
type Envelope struct {
	Payload   []byte `json:"payload"`
	Signature []byte `json:"signature"`
}

func mustJSON(v any) []byte {
	data, _ := json.Marshal(v)
	return data
}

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

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.live = filepath.Join(root, "bin", "multica")
	if err := os.MkdirAll(filepath.Dir(f.live), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.live, []byte(liveBytes), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "state"), 0o700); err != nil {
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

func (f *fixture) stage() (string, *Policy, error) {
	f.t.Helper()
	return Stage(context.Background(), f.cfg)
}

func readState(t *testing.T, dir string) State {
	t.Helper()
	var st State
	data, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if err == nil {
		err = json.Unmarshal(data, &st)
	}
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	return st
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
	for _, path := range staged {
		if data, _ := os.ReadFile(path); string(data) != liveBytes {
			f.t.Fatalf("staged binary left behind: %s", path)
		}
	}
}

// linkStateDir replaces the state directory with a link to a private directory.
func (f *fixture) linkStateDir(suffix string) {
	f.t.Helper()
	target := f.cfg.StateDir + "-target"
	if err := errors.Join(os.Mkdir(target, 0o700), os.Remove(f.cfg.StateDir), os.Symlink(target, f.cfg.StateDir)); err != nil {
		f.t.Fatal(err)
	}
	f.cfg.StateDir += suffix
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

	staged, p, err := f.stage()
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if p.Version != "1.3.0" || p.Generation != 5 || p.BinarySHA256 != sha256Hex(f.binary) {
		t.Fatalf("policy = %+v", p)
	}
	if filepath.Dir(staged) != f.cfg.StateDir {
		t.Fatalf("staged outside the state directory: %s", staged)
	}
	got, err := os.ReadFile(staged)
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
	if st := readState(t, f.cfg.StateDir); st.Generation != 5 || st.PayloadSHA256 == "" {
		t.Fatalf("state = %+v", st)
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
		if _, _, err := f.stage(); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
}

func TestStageCleanSecondInstallation(t *testing.T) {
	f := newFixture(t)
	f.publish()
	if _, _, err := f.stage(); err != nil {
		t.Fatalf("first installation: %v", err)
	}
	second := f.cfg
	second.StateDir = filepath.Join(filepath.Dir(f.cfg.StateDir), "second-state")
	if err := os.Mkdir(second.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staged, _, err := Stage(context.Background(), second)
	if err != nil {
		t.Fatalf("second installation: %v", err)
	}
	if filepath.Dir(staged) != second.StateDir {
		t.Fatalf("second installation staged into %s", staged)
	}
	if st := readState(t, f.cfg.StateDir); st.Generation != 5 {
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
			if _, _, err := f.stage(); !errors.Is(err, tc.want) {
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
		{name: "archive metadata changed, binary intact", after: func(f *fixture) {
			entries := slices.Clone(f.entries)
			entries[1].body = []byte("changed license")
			f.archive = tarGz(f.t, entries)
		}},
		{name: "trailing data after envelope", after: func(f *fixture) { f.policyBody = append(f.policyBody, []byte(" {}")...) }},
		{name: "trailing data after payload", before: func(f *fixture) {
			f.publish()
			f.rawPayload, f.policyBody = append(mustJSON(f.p), []byte(" {}")...), nil
		}},
		{name: "empty channels", before: func(f *fixture) { f.cfg.Channel, f.p.Channel = "", "" }},
		{name: "plain HTTP artifact origin", before: func(f *fixture) { f.cfg.ArtifactOrigin = strings.Replace(f.cfg.ArtifactOrigin, "https:", "http:", 1) }},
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
			f.seedState(State{Generation: 4, Quarantined: []string{sha256Hex(f.binary)}})
		}},
		{name: "plain HTTP policy", before: func(f *fixture) { f.cfg.PolicyURL = strings.Replace(f.cfg.PolicyURL, "https:", "http:", 1) }},
		{name: "artifact on another origin", before: func(f *fixture) { f.p.ArtifactURL = "https://artifacts.invalid/multica.tar.gz" }},
		{name: "artifact path escape", before: func(f *fixture) { f.p.ArtifactURL = f.srv.URL + "/artifacts/../policy.json" }},
		{name: "artifact encoded escape", before: func(f *fixture) { f.p.ArtifactURL = f.srv.URL + "/artifacts/%2e%2e/policy.json" }},
		{name: "artifact with credentials", before: func(f *fixture) {
			f.p.ArtifactURL = strings.Replace(f.p.ArtifactURL, "https://", "https://user:pass@", 1)
		}},
		{name: "policy redirect", before: func(f *fixture) { f.cfg.PolicyURL = f.srv.URL + "/redirect/policy.json" }},
		{name: "artifact redirect", before: func(f *fixture) { f.p.ArtifactURL = f.srv.URL + "/redirect/artifacts/multica.tar.gz" }},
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
		{name: "duplicate hidden past the decompression limit", before: func(f *fixture) {
			f.entries = []entry{{name: "multica", typ: tar.TypeReg, body: f.binary}, {name: "multica", typ: tar.TypeReg, body: []byte("second")}}
			f.cfg.MaxArchiveBytes = 1024
		}},
		{name: "relative state directory", before: func(f *fixture) { f.cfg.StateDir = "state" }},
		{name: "missing state directory", before: func(f *fixture) { os.Remove(f.cfg.StateDir) }},
		{name: "shared state directory", before: func(f *fixture) { os.Chmod(f.cfg.StateDir, 0o755) }},
		{name: "linked state directory", before: func(f *fixture) { f.linkStateDir("") }},
		{name: "linked state directory with trailing slash", before: func(f *fixture) { f.linkStateDir("/") }},
		{name: "linked state file", before: func(f *fixture) {
			os.Symlink(filepath.Join(f.cfg.StateDir, "absent"), filepath.Join(f.cfg.StateDir, stateFileName))
		}},
		{name: "live executable resolves into the state directory", before: func(f *fixture) {
			target := filepath.Join(f.cfg.StateDir, "multica-1.3.0-5.staged")
			os.WriteFile(target, []byte(liveBytes), 0o700)
			os.Remove(f.live)
			os.Symlink(target, f.live)
		}},
		{name: "relative live path inside the state directory", before: func(f *fixture) {
			f.live = filepath.Join(f.cfg.StateDir, "multica-1.3.0-5.staged")
			os.WriteFile(f.live, []byte(liveBytes), 0o700)
			cwd, _ := os.Getwd()
			f.cfg.LiveExecutable, _ = filepath.Rel(cwd, f.live)
		}},
		{name: "live link at the staged destination pointing outside", before: func(f *fixture) {
			f.cfg.LiveExecutable = filepath.Join(f.cfg.StateDir, "multica-1.3.0-5.staged")
			os.Symlink(f.live, f.cfg.LiveExecutable)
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
			staged, _, err := f.stage()
			if !errors.Is(err, want) {
				t.Fatalf("err = %v, want %v (staged %q)", err, want, staged)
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
	if _, _, err := f.stage(); !errors.Is(err, ErrRejected) {
		t.Fatalf("err = %v, want ErrRejected", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("hung probe took %s", elapsed)
	}
	f.assertNothingInstalled()
}

func TestStageCapsProbeTimeout(t *testing.T) {
	old := maxProbeTimeout
	maxProbeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { maxProbeTimeout = old })
	f := newFixture(t)
	f.binary = []byte("#!/bin/sh\nexec sleep 30\n")
	f.cfg.ProbeTimeout = time.Hour
	f.publish()
	start := time.Now()
	if _, _, err := f.stage(); !errors.Is(err, ErrRejected) {
		t.Fatalf("err = %v, want ErrRejected", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("configured timeout was not capped: took %s", elapsed)
	}
	f.assertNothingInstalled()
}

func TestStageRejectsUnboundedProbeOutput(t *testing.T) {
	f := newFixture(t)
	f.binary = []byte("#!/bin/sh\necho 'multica 1.3.0'\nexec yes multica\n")
	f.publish()
	start := time.Now()
	if _, _, err := f.stage(); !errors.Is(err, ErrRejected) {
		t.Fatalf("err = %v, want ErrRejected", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("output cap did not stop the probe: took %s", elapsed)
	}
	f.assertNothingInstalled()
}

func TestStageRejectsBadStateBeforeFetching(t *testing.T) {
	for name, state := range map[string][]byte{
		"trailing value": []byte(`{} {"Generation":6}`),
		"malformed":      []byte(`{"Generation":`),
		"unknown field":  []byte(`{"Generation":6,"Extra":true}`),
		"oversized":      append([]byte(`{"Generation":6}`), bytes.Repeat([]byte(" "), maxPolicyBytes)...),
		// Each of these decodes to a generation below the published 5, so a lenient reader lets an old release stage.
		"null":                  []byte(`null`),
		"null generation":       []byte(`{"Generation":null}`),
		"duplicate generation":  []byte(`{"Generation":6,"Generation":0}`),
		"case-folded duplicate": []byte(`{"Generation":6,"generation":0}`),
		"positive duplicate":    []byte(`{"Generation":6,"Generation":1,"PayloadSHA256":"","Quarantined":null}`),
		"empty object":          []byte(`{}`),
		"zero generation":       mustJSON(State{}),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.publish()
			if err := os.WriteFile(filepath.Join(f.cfg.StateDir, stateFileName), state, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.stage(); !errors.Is(err, ErrRejected) {
				t.Fatalf("err = %v, want ErrRejected", err)
			}
			if requests, _ := f.counts(); requests != 0 {
				t.Fatalf("fetched %d times with bad state", requests)
			}
			f.assertNothingInstalled()
		})
	}
}

func TestStageKeepsPreexistingDestination(t *testing.T) {
	f := newFixture(t)
	f.publish()
	dst := filepath.Join(f.cfg.StateDir, "multica-1.3.0-5.staged")
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.stage(); !errors.Is(err, ErrRejected) {
		t.Fatalf("err = %v, want ErrRejected", err)
	}
	if info, err := os.Stat(dst); err != nil || !info.IsDir() {
		t.Fatalf("pre-existing destination was removed or replaced: %v", err)
	}
}

func TestProbeRejectsStagedFileChangedBeforeExecution(t *testing.T) {
	f := newFixture(t)
	f.publish()
	if err := checkConfig(&f.cfg); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(filepath.Dir(f.cfg.StateDir), "executed")
	staged := filepath.Join(f.cfg.StateDir, "multica-1.3.0-5.staged")
	changed := "#!/bin/sh\ntouch '" + marker + "'\necho 'multica 1.3.0'\n"
	if err := os.WriteFile(staged, []byte(changed), 0o700); err != nil {
		t.Fatal(err)
	}
	p := f.p // its BinarySHA256 names the approved bytes, not the changed file
	if err := probe(context.Background(), f.cfg, staged, &p); !errors.Is(err, ErrRejected) {
		t.Fatalf("err = %v, want ErrRejected", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("changed staged file was executed: %v", err)
	}
}

func TestQuarantinedBinaryIsNotStagedAgain(t *testing.T) {
	f := newFixture(t)
	f.publish()
	if _, p, err := f.stage(); err != nil {
		t.Fatal(err)
	} else {
		for range 2 {
			if err := Quarantine(f.cfg.StateDir, p.BinarySHA256); err != nil {
				t.Fatal(err)
			}
		}
		if got := readState(t, f.cfg.StateDir).Quarantined; len(got) != 1 {
			t.Fatalf("quarantined = %v", got)
		}
	}
	if _, _, err := f.stage(); !errors.Is(err, ErrRejected) || !strings.Contains(err.Error(), "quarantined") {
		t.Fatalf("Stage = %v", err)
	}
	if err := Quarantine(t.TempDir(), "digest"); !errors.Is(err, ErrRejected) {
		t.Fatalf("Quarantine without state = %v", err)
	}
}

// A quarantine that may not survive power loss must not be reported as done.
func TestQuarantineSyncsItsDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can open an unreadable directory")
	}
	f := newFixture(t)
	f.publish()
	_, p, err := f.stage()
	if err != nil {
		t.Fatal(err)
	}
	// Files can still be replaced here, but the directory cannot be opened to sync it.
	if err := os.Chmod(f.cfg.StateDir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.cfg.StateDir, 0o700) })
	for range 2 { // a retry finds the entry and still has to sync it
		if err := Quarantine(f.cfg.StateDir, p.BinarySHA256); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("Quarantine = %v, want the sync failure", err)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

// A quarantine that lands while Stage fetches must not be overwritten by the
// state Stage loaded before it.
func TestStageKeepsAQuarantineSavedWhileItRuns(t *testing.T) {
	f := newFixture(t)
	f.publish()
	if _, _, err := f.stage(); err != nil {
		t.Fatal(err)
	}
	const digest = "bad-digest"
	next, done := f.cfg.Transport, make(chan error, 1)
	var once sync.Once
	f.cfg.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		once.Do(func() {
			go func() { done <- Quarantine(f.cfg.StateDir, digest) }()
			select {
			case err := <-done:
				done <- err
			case <-time.After(200 * time.Millisecond): // it waits for Stage
			}
		})
		return next.RoundTrip(r)
	})
	f.p.Generation++
	f.republish()
	if _, _, err := f.stage(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := readState(t, f.cfg.StateDir); !slices.Contains(got.Quarantined, digest) || got.Generation != f.p.Generation {
		t.Fatalf("state = %+v", got)
	}
}

// A newer signed policy withdraws the older one even when this installation
// cannot take the newer release.
func TestStageRemembersARefusedNewerPolicy(t *testing.T) {
	for name, refuse := range map[string]func(*Policy){
		"server range": func(p *Policy) { p.ServerMin = "0.18.0" },
		"expired":      func(p *Policy) { p.ExpiresAt = time.Now().Add(-time.Minute).UTC() },
		"platform":     func(p *Policy) { p.OS = "plan9" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.publish()
			older := f.p
			refuse(&f.p)
			f.p.Generation++
			f.republish()
			if _, _, err := f.stage(); !errors.Is(err, ErrRejected) {
				t.Fatalf("newer policy: %v", err)
			}
			f.p = older
			f.republish()
			if _, _, err := f.stage(); !errors.Is(err, ErrRejected) || !strings.Contains(err.Error(), "replayed") {
				t.Fatalf("older policy: %v", err)
			}
		})
	}
}

func TestRecheckNeedsTheApprovalToStillCoverTheStagedRelease(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*fixture, string)
		want   error
	}{
		"unchanged": {func(*fixture, string) {}, nil},
		"renewed":   {func(f *fixture, _ string) { f.p.Generation++; f.republish() }, nil},
		"rebuilt": {func(f *fixture, _ string) {
			f.p.Generation++
			f.p.BinarySHA256 = sha256Hex([]byte("other"))
			f.republish()
		}, ErrRejected},
		"replaced": {func(f *fixture, _ string) { f.p.Generation++; f.p.Version = "1.4.0"; f.republish() }, ErrRejected},
		"expired":  {func(f *fixture, _ string) { f.p.ExpiresAt = time.Now().UTC(); f.republish() }, ErrRejected},
		"pinned":   {func(f *fixture, _ string) { f.cfg.VersionPin = "1.2.5" }, ErrRejected},
		"frozen":   {func(f *fixture, _ string) { f.cfg.Frozen = true }, ErrFrozen},
		"disabled": {func(f *fixture, _ string) { f.cfg.Enabled = false }, ErrDisabled},
		"tampered": {func(_ *fixture, staged string) { os.WriteFile(staged, []byte("other"), 0o700) }, ErrRejected},
		"quarantined": {func(f *fixture, _ string) {
			if err := Quarantine(f.cfg.StateDir, f.p.BinarySHA256); err != nil {
				f.t.Fatal(err)
			}
		}, ErrRejected},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.publish()
			staged, p, err := f.stage()
			if err != nil {
				t.Fatal(err)
			}
			tc.change(f, staged)
			if err := Recheck(context.Background(), f.cfg, staged, p); !errors.Is(err, tc.want) {
				t.Fatalf("Recheck = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestRecheckStopsAtItsDeadline(t *testing.T) {
	f := newFixture(t)
	f.publish()
	staged, p, err := f.stage()
	if err != nil {
		t.Fatal(err)
	}
	recheck := func(cfg Config) error {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		return Recheck(ctx, cfg, staged, p)
	}
	hung := f.cfg
	hung.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	if err := recheck(hung); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hung channel: Recheck = %v", err)
	}
	// Another holder of the state lock must not make the wait unbounded either.
	unlock, err := lock(context.Background(), f.cfg.StateDir, lockFileName)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	before, _ := f.counts()
	if err := recheck(f.cfg); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held lock: Recheck = %v", err)
	}
	if after, _ := f.counts(); after != before+1 {
		t.Fatalf("Recheck made %d requests, so it never reached the lock", after-before)
	}
}

// republish signs the policy as it is now.
func (f *fixture) republish() {
	f.mu.Lock()
	f.policyBody = nil
	f.mu.Unlock()
	f.publish()
}

func TestStageIsOvertakenByANewerPolicy(t *testing.T) {
	f := newFixture(t)
	f.publish()
	staged, p, err := f.stage()
	if err != nil {
		t.Fatal(err)
	}
	release, result := Stall(t, f.cfg, "download")
	f.p.Generation++
	f.republish()
	if err := Recheck(context.Background(), f.cfg, staged, p); err != nil {
		t.Fatalf("Recheck: %v", err)
	}
	release()
	if err := <-result; !errors.Is(err, ErrRejected) || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("overtaken Stage = %v", err)
	}
}

// Calls that overlap would share, and remove, one another's staged file.
func TestStageRunsOneCallAtATime(t *testing.T) {
	f := newFixture(t)
	f.publish()
	release, result := Stall(t, f.cfg, "download")
	before, _ := f.counts()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, _, err := Stage(ctx, f.cfg); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("overlapping Stage = %v", err)
	}
	if after, _ := f.counts(); after != before {
		t.Fatalf("overlapping Stage made %d requests", after-before)
	}
	release()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestStageRemovesOlderStagedFiles(t *testing.T) {
	f := newFixture(t)
	f.publish()
	older, _, err := f.stage()
	if err != nil {
		t.Fatal(err)
	}
	f.p.Generation++
	f.p.Version = "1.4.0" // the binary still reports 1.3.0, so this one fails its probe
	f.republish()
	if _, _, err := f.stage(); !errors.Is(err, ErrRejected) {
		t.Fatalf("Stage = %v", err)
	}
	partial := filepath.Join(f.cfg.StateDir, ".multica-1.3.0-4.staged-1")
	if err := os.WriteFile(partial, nil, 0o600); err != nil { // left by a killed write
		t.Fatal(err)
	}
	if _, err := os.Stat(older); err != nil {
		t.Fatalf("a failed Stage removed an earlier file: %v", err)
	}
	f.p.Generation++
	f.p.Version = "1.3.0"
	f.republish()
	newer, _, err := f.stage()
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(f.cfg.StateDir, "*.staged")); !slices.Equal(left, []string{newer}) {
		t.Fatalf("staged files = %v, want only %s", left, newer)
	}
	if _, err := os.Stat(partial); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial file kept: %v", err)
	}
}

// A retry finds the generation already saved and still has to make it durable.
func TestStageSyncsTheSavedGeneration(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can open an unreadable directory")
	}
	f := newFixture(t)
	f.publish()
	if _, _, err := f.stage(); err != nil {
		t.Fatal(err)
	}
	f.p.Generation++
	f.republish()
	if err := os.Chmod(f.cfg.StateDir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.cfg.StateDir, 0o700) })
	for attempt := range 2 {
		if _, _, err := f.stage(); !errors.Is(err, os.ErrPermission) {
			t.Fatalf("attempt %d: Stage = %v, want the sync failure", attempt+1, err)
		}
	}
}

func TestStageRefusesALinkedLockFile(t *testing.T) {
	for _, name := range []string{lockFileName, stagingLockName} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.publish()
			target := filepath.Join(filepath.Dir(f.cfg.StateDir), "elsewhere")
			if err := os.Symlink(target, filepath.Join(f.cfg.StateDir, name)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.stage(); err == nil {
				t.Fatal("Stage followed a linked lock file")
			}
			if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("link target: %v", err)
			}
			f.assertNothingInstalled()
		})
	}
}

// Saving a refused policy must never lower the generation or cross channels.
func TestStageLeavesStateAloneForAnOlderOrForeignPolicy(t *testing.T) {
	for name, change := range map[string]func(*Policy){
		"older":         func(p *Policy) { p.Generation-- },
		"other channel": func(p *Policy) { p.Channel, p.Generation = "beta", p.Generation+1 },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.publish()
			if _, _, err := f.stage(); err != nil {
				t.Fatal(err)
			}
			seen := readState(t, f.cfg.StateDir)
			change(&f.p)
			f.republish()
			for range 2 {
				if _, _, err := f.stage(); !errors.Is(err, ErrRejected) {
					t.Fatalf("Stage = %v", err)
				}
			}
			if got := readState(t, f.cfg.StateDir); got.Generation != seen.Generation || got.PayloadSHA256 != seen.PayloadSHA256 {
				t.Fatalf("state = %+v, was %+v", got, seen)
			}
		})
	}
}

func TestStageTellsNothingToInstallFromAFault(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*fixture)
		idle   bool
	}{
		"installed":         {func(f *fixture) { f.cfg.CurrentVersion = "1.3.0" }, true},
		"pinned":            {func(f *fixture) { f.cfg.VersionPin = "1.2.0" }, true},
		"expired":           {func(f *fixture) { f.cfg.CurrentVersion = "1.3.0"; f.p.ExpiresAt = time.Now().Add(-time.Minute) }, false},
		"unreleased binary": {func(f *fixture) { f.cfg.CurrentVersion = "dev" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			tc.change(f)
			f.publish()
			if _, _, err := f.stage(); !errors.Is(err, ErrRejected) || errors.Is(err, ErrNoUpdate) != tc.idle {
				t.Fatalf("Stage = %v", err)
			}
		})
	}
}

// A replay generation that could not be saved is a fault, whatever the policy says.
func TestStageDoesNotHideAFailedStateSave(t *testing.T) {
	f := newFixture(t)
	f.cfg.CurrentVersion = "1.3.0"
	f.publish()
	// The lock files exist, so only the state write needs the directory.
	for _, name := range []string{"channel-state.lock", "channel-staging.lock"} {
		if err := os.WriteFile(filepath.Join(f.cfg.StateDir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(f.cfg.StateDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(f.cfg.StateDir, 0o700) })
	if _, _, err := f.stage(); err == nil || errors.Is(err, ErrNoUpdate) || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("Stage = %v", err)
	}
}
