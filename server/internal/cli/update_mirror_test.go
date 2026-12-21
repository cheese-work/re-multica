package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const mirrorTestVersion = "0.17.0-20261221-0011"

func mirrorTarGz(t *testing.T, binary []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "multica", Mode: 0o755, Size: int64(len(binary)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(binary); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// mirrorServer serves a manifest pinning archive for this platform under
// pinnedSHA, and counts requests that arrive without the daemon token.
type mirrorServer struct {
	*httptest.Server
	unauthenticated atomic.Int32
	assetHits       atomic.Int32
}

// launchable is a build whose --version reports version.
func launchable(version string) []byte {
	return []byte("#!/bin/sh\necho \"multica " + version + " (commit: test)\"\n")
}

func newMirrorServer(t *testing.T, archive []byte, pinnedSHA string) *mirrorServer {
	t.Helper()
	name := "multica-cli-" + mirrorTestVersion + "-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
	manifest := fmt.Sprintf(`{"version":%q,"source":"example/fork","assets":[{"os":%q,"arch":%q,"name":%q,"sha256":%q,"url":%q}]}`,
		mirrorTestVersion, runtime.GOOS, runtime.GOARCH, name, pinnedSHA, "/api/daemon/releases/assets/"+name)
	ms := &mirrorServer{}
	ms.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer daemon-token" {
			ms.unauthenticated.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/daemon/releases/manifest":
			_, _ = w.Write([]byte(manifest))
		case "/api/daemon/releases/assets/" + name:
			ms.assetHits.Add(1)
			_, _ = w.Write(archive)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ms.Close)
	return ms
}

// withTargetExecutable points the installer at a throwaway file and fails the
// test if anything reaches the public release API.
func withTargetExecutable(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "multica")
	if err := os.WriteFile(exe, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	prev := resolveUpdateExecutable
	resolveUpdateExecutable = func() (string, error) { return exe, nil }
	t.Cleanup(func() { resolveUpdateExecutable = prev })

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("mirror update reached the public release API: %s", r.URL.Path)
	}))
	t.Cleanup(upstream.Close)
	t.Setenv(releaseAPIBaseURLEnv, upstream.URL)
	t.Setenv(releaseDownloadBaseURLEnv, upstream.URL)
	return exe
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUpdateViaMirrorInstallsTheVerifiedBuild(t *testing.T) {
	exe := withTargetExecutable(t)
	build := launchable(mirrorTestVersion)
	archive := mirrorTarGz(t, build)
	srv := newMirrorServer(t, archive, sha256Hex(archive))

	if _, err := UpdateViaMirror(context.Background(), srv.URL, "daemon-token", "v"+mirrorTestVersion, 10*time.Second); err != nil {
		t.Fatalf("UpdateViaMirror: %v", err)
	}
	if got := readFile(t, exe); got != string(build) {
		t.Fatalf("executable = %q, want the mirrored build", got)
	}
	if n := srv.unauthenticated.Load(); n != 0 {
		t.Fatalf("%d mirror requests carried no daemon token", n)
	}
}

func TestUpdateViaMirrorRefusesAChecksumMismatch(t *testing.T) {
	exe := withTargetExecutable(t)
	archive := mirrorTarGz(t, []byte("tampered-binary"))
	srv := newMirrorServer(t, archive, sha256Hex([]byte("the pinned build")))

	if _, err := UpdateViaMirror(context.Background(), srv.URL, "daemon-token", mirrorTestVersion, 10*time.Second); err == nil ||
		!strings.Contains(err.Error(), "checksum") {
		t.Fatalf("UpdateViaMirror err = %v, want a checksum refusal", err)
	}
	if got := readFile(t, exe); got != "old-binary" {
		t.Fatalf("executable replaced after a checksum mismatch: %q", got)
	}
}

func TestUpdateViaMirrorRefusesWithoutFallingBack(t *testing.T) {
	archive := mirrorTarGz(t, []byte("new-binary"))
	cases := map[string]func(t *testing.T) (url, target string){
		"mirror unavailable": func(t *testing.T) (string, string) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(srv.Close)
			return srv.URL, mirrorTestVersion
		},
		"redirect": func(t *testing.T) (string, string) {
			elsewhere := newMirrorServer(t, archive, sha256Hex(archive))
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusFound)
			}))
			t.Cleanup(srv.Close)
			return srv.URL, mirrorTestVersion
		},
		"other pinned version": func(t *testing.T) (string, string) {
			return newMirrorServer(t, archive, sha256Hex(archive)).URL, "0.17.0-20261222-0900"
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			exe := withTargetExecutable(t)
			url, target := setup(t)
			if _, err := UpdateViaMirror(context.Background(), url, "daemon-token", target, 10*time.Second); err == nil {
				t.Fatal("UpdateViaMirror succeeded")
			}
			if got := readFile(t, exe); got != "old-binary" {
				t.Fatalf("executable replaced: %q", got)
			}
		})
	}
}

func TestFetchMirrorManifestRejectsUnsafeManifests(t *testing.T) {
	sum := sha256Hex([]byte("x"))
	asset := func(url string) string {
		return fmt.Sprintf(`{"os":"linux","arch":"amd64","name":"a.tar.gz","sha256":%q,"url":%q}`, sum, url)
	}
	cases := map[string]string{
		"off-server url":   `{"version":"` + mirrorTestVersion + `","source":"example/fork","assets":[` + asset("https://github.com/example/fork/a.tar.gz") + `]}`,
		"other asset path": `{"version":"` + mirrorTestVersion + `","source":"example/fork","assets":[` + asset("/api/daemon/releases/assets/b.tar.gz") + `]}`,
		"unstamped":        `{"version":"0.17.0","source":"example/fork","assets":[` + asset("/api/daemon/releases/assets/a.tar.gz") + `]}`,
		"unknown field":    `{"version":"` + mirrorTestVersion + `","source":"example/fork","extra":1,"assets":[]}`,
		"trailing json":    `{"version":"` + mirrorTestVersion + `","source":"example/fork","assets":[` + asset("/api/daemon/releases/assets/a.tar.gz") + `]}{}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			t.Cleanup(srv.Close)
			if _, err := FetchMirrorManifest(context.Background(), srv.URL, "daemon-token"); err == nil {
				t.Fatal("FetchMirrorManifest accepted an unsafe manifest")
			}
		})
	}
}

func TestIsNewerMirrorVersion(t *testing.T) {
	cases := []struct {
		latest, current string
		want            bool
	}{
		{"0.17.0-20261221-0011", "0.17.0-20261220-1212", true},
		{"0.17.0-20261221-0011", "v0.17.0", true},
		{"0.17.0-20261221-0011", "0.17.0-20261221-0011", false},
		{"0.17.0-20261220-1212", "0.17.0-20261221-0011", false},
		{"0.17.0-20261221-0011", "0.18.0", false},
		{"0.18.0-20260101-0000", "0.17.0-20261231-2359", true},
		{"0.17.0", "0.16.0", false},
		{"0.17.0-20261348-2671", "0.16.0", false},
		{"0.17.0-20261221-0011", "v0.2.15-235-gdaf0e935", false},
	}
	for _, c := range cases {
		if got := IsNewerMirrorVersion(c.latest, c.current); got != c.want {
			t.Errorf("IsNewerMirrorVersion(%q, %q) = %v, want %v", c.latest, c.current, got, c.want)
		}
	}
}

func assertOnlyExecutable(t *testing.T, exe string) {
	t.Helper()
	if got := readFile(t, exe); got != "old-binary" {
		t.Fatalf("executable replaced: %q", got)
	}
	entries, err := os.ReadDir(filepath.Dir(exe))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("%d files beside the executable; staged builds must be removed", len(entries))
	}
}

func TestUpdateViaMirrorProbesTheStagedBuildBeforeActivating(t *testing.T) {
	for name, build := range map[string][]byte{
		"unlaunchable":  []byte("correctly hashed, but not an executable"),
		"wrong version": launchable("0.16.0-20261201-0000"),
	} {
		t.Run(name, func(t *testing.T) {
			exe := withTargetExecutable(t)
			archive := mirrorTarGz(t, build)
			srv := newMirrorServer(t, archive, sha256Hex(archive))
			if _, err := UpdateViaMirror(context.Background(), srv.URL, "daemon-token", "", 10*time.Second); err == nil {
				t.Fatal("UpdateViaMirror activated a build that failed its probe")
			}
			assertOnlyExecutable(t, exe)
		})
	}
}

func TestUpdateViaMirrorRejectsMalformedTargetsBeforeDownloading(t *testing.T) {
	archive := mirrorTarGz(t, launchable(mirrorTestVersion))
	for _, target := range []string{"v", " ", "\t", "v" + mirrorTestVersion + " "} {
		t.Run(fmt.Sprintf("%q", target), func(t *testing.T) {
			exe := withTargetExecutable(t)
			srv := newMirrorServer(t, archive, sha256Hex(archive))
			if _, err := UpdateViaMirror(context.Background(), srv.URL, "daemon-token", target, 10*time.Second); err == nil {
				t.Fatal("UpdateViaMirror accepted a malformed target")
			}
			if n := srv.assetHits.Load(); n != 0 {
				t.Fatalf("downloaded the asset %d times for a malformed target", n)
			}
			assertOnlyExecutable(t, exe)
		})
	}
}
