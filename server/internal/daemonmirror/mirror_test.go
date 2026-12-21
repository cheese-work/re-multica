package daemonmirror

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

const (
	testVersion = "0.17.0-20261221-0011"
	testSource  = "example/fork"
)

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// writeMirror lays out a mirror directory with one linux/amd64 asset and
// returns the directory and the asset bytes.
func writeMirror(t *testing.T, manifest string, asset []byte) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if asset != nil {
		if err := os.WriteFile(filepath.Join(dir, "multica-linux-amd64.tar.gz"), asset, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func manifestJSON(source, version, sum string) string {
	return `{"version":"` + version + `","source":"` + source + `","assets":[` +
		`{"os":"linux","arch":"amd64","name":"multica-linux-amd64.tar.gz","sha256":"` + sum + `"}]}`
}

func get(t *testing.T, h http.HandlerFunc, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestManifestListsPinnedVersionTargetsURLAndSHA256(t *testing.T) {
	asset := []byte("fork daemon build")
	dir := writeMirror(t, manifestJSON("example/fork", testVersion, digest(asset)), asset)

	rec := get(t, New(dir, testSource).ServeManifest, "/api/daemon/releases/manifest")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var got struct {
		Version string `json:"version"`
		Source  string `json:"source"`
		Assets  []struct {
			OS, Arch, Name, SHA256, URL string
		} `json:"assets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != testVersion || got.Source != "example/fork" || len(got.Assets) != 1 {
		t.Fatalf("manifest = %+v", got)
	}
	a := got.Assets[0]
	if a.OS != "linux" || a.Arch != "amd64" || a.SHA256 != digest(asset) ||
		a.URL != "/api/daemon/releases/assets/multica-linux-amd64.tar.gz" {
		t.Fatalf("asset = %+v", a)
	}
}

func TestAssetIsServedOnlyWhenItsSHA256Matches(t *testing.T) {
	asset := []byte("fork daemon build")
	dir := writeMirror(t, manifestJSON("example/fork", testVersion, digest(asset)), asset)
	m := New(dir, testSource)

	rec := get(t, m.ServeAsset, "/api/daemon/releases/assets/multica-linux-amd64.tar.gz")
	if rec.Code != http.StatusOK || rec.Body.String() != string(asset) {
		t.Fatalf("matching asset: status %d body %q", rec.Code, rec.Body)
	}

	// Tamper with the stored binary: the mirror must refuse rather than serve it.
	if err := os.WriteFile(filepath.Join(dir, "multica-linux-amd64.tar.gz"), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec = get(t, m.ServeAsset, "/api/daemon/releases/assets/multica-linux-amd64.tar.gz")
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "tampered") {
		t.Fatalf("tampered asset: status %d body %q", rec.Code, rec.Body)
	}

	rec = get(t, m.ServeAsset, "/api/daemon/releases/assets/other.tar.gz")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown asset: status %d", rec.Code)
	}
}

func TestMirrorRefusesUpstreamFallback(t *testing.T) {
	assertRefused := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "" {
			t.Fatalf("redirected to %q", loc)
		}
		if strings.Contains(rec.Body.String(), "github.com") {
			t.Fatalf("body points at an upstream download: %s", rec.Body)
		}
	}

	t.Run("unconfigured", func(t *testing.T) {
		m := New("", testSource)
		assertRefused(t, get(t, m.ServeManifest, "/api/daemon/releases/manifest"))
		assertRefused(t, get(t, m.ServeAsset, "/api/daemon/releases/assets/multica-linux-amd64.tar.gz"))
	})

	t.Run("upstream source", func(t *testing.T) {
		asset := []byte("upstream build")
		dir := writeMirror(t, manifestJSON("Multica-AI/Multica", testVersion, digest(asset)), asset)
		// Even an operator who configures the upstream source gets a refusal.
		m := New(dir, "multica-ai/multica")
		assertRefused(t, get(t, m.ServeManifest, "/api/daemon/releases/manifest"))
		assertRefused(t, get(t, m.ServeAsset, "/api/daemon/releases/assets/multica-linux-amd64.tar.gz"))
	})
}

func TestLoadManifestRejectsInvalidPins(t *testing.T) {
	sum := digest([]byte("x"))
	// Control: the same shape with valid values loads, so each case below
	// fails for its own field.
	if _, err := LoadManifest(writeMirror(t, manifestJSON("example/fork", testVersion, sum), nil), testSource); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	cases := map[string]string{
		"floating version":  manifestJSON("example/fork", "latest", sum),
		"unstamped version": manifestJSON("example/fork", "0.17.0", sum),
		"short sha256":      manifestJSON("example/fork", testVersion, "abc123"),
		"missing source":    manifestJSON("", testVersion, sum),
		"download url": `{"version":"` + testVersion + `","source":"example/fork","assets":[{"os":"linux","arch":"amd64",` +
			`"name":"a.tar.gz","sha256":"` + sum + `","url":"https://github.com/example/fork/a.tar.gz"}]}`,
		"unsupported target": `{"version":"` + testVersion + `","source":"example/fork","assets":[{"os":"windows","arch":"amd64",` +
			`"name":"a.zip","sha256":"` + sum + `"}]}`,
		"path traversal": `{"version":"` + testVersion + `","source":"example/fork","assets":[{"os":"linux","arch":"amd64",` +
			`"name":"../secret","sha256":"` + sum + `"}]}`,
		"no assets":           `{"version":"` + testVersion + `","source":"example/fork","assets":[]}`,
		"unconfigured source": manifestJSON("other/project", testVersion, sum),
		"pre-stamp base":      manifestJSON("example/fork", "0.16.0-20261220-1212", sum),
		"impossible stamp":    manifestJSON("example/fork", "0.17.0-20261348-2671", sum),
		"duplicate file name": `{"version":"` + testVersion + `","source":"example/fork","assets":[` +
			`{"os":"linux","arch":"amd64","name":"a.tar.gz","sha256":"` + sum + `"},` +
			`{"os":"linux","arch":"arm64","name":"a.tar.gz","sha256":"` + digest([]byte("y")) + `"}]}`,
		"trailing document": manifestJSON("example/fork", testVersion, sum) + `{"version":"x"}`,
		"padded base":       manifestJSON("example/fork", "0.017.0-20261220-1212", sum),
	}
	for name, manifest := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadManifest(writeMirror(t, manifest, nil), testSource); err == nil {
				t.Fatal("LoadManifest accepted an invalid pin")
			}
		})
	}
}

func TestLoadManifestRefusesWithoutConfiguredSource(t *testing.T) {
	dir := writeMirror(t, manifestJSON("example/fork", testVersion, digest([]byte("x"))), nil)
	if _, err := LoadManifest(dir, ""); err == nil {
		t.Fatal("LoadManifest accepted a manifest with no configured source")
	}
}

// rewriteOnHeader replaces the asset in place at the moment headers are sent,
// the widest window between hashing the file and streaming it.
type rewriteOnHeader struct {
	*httptest.ResponseRecorder
	path string
	t    *testing.T
}

func (w *rewriteOnHeader) WriteHeader(code int) {
	if err := os.WriteFile(w.path, []byte("new"), 0o600); err != nil {
		w.t.Fatal(err)
	}
	w.ResponseRecorder.WriteHeader(code)
}

func TestAssetServesTheBytesItHashed(t *testing.T) {
	asset := []byte("fork daemon build")
	dir := writeMirror(t, manifestJSON("example/fork", testVersion, digest(asset)), asset)
	w := &rewriteOnHeader{httptest.NewRecorder(), filepath.Join(dir, "multica-linux-amd64.tar.gz"), t}

	New(dir, testSource).ServeAsset(w, httptest.NewRequest(http.MethodGet, "/api/daemon/releases/assets/multica-linux-amd64.tar.gz", nil))
	body := w.Body.Bytes()
	if w.Code != http.StatusOK || digest(body) != digest(asset) || w.Header().Get("X-Checksum-Sha256") != digest(body) {
		t.Fatalf("status %d served %q (sha256 %s) under checksum header %s", w.Code, body, digest(body), w.Header().Get("X-Checksum-Sha256"))
	}
}

// discardWriter drops the body, so a test measures only what the handler
// itself allocates.
type discardWriter struct {
	header http.Header
	code   int
	n      int64
	hash   io.Writer
}

func (w *discardWriter) Header() http.Header  { return w.header }
func (w *discardWriter) WriteHeader(code int) { w.code = code }
func (w *discardWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	w.n += int64(len(b))
	return w.hash.Write(b)
}

func serveDiscard(m *Mirror) (*discardWriter, []byte) {
	h := sha256.New()
	w := &discardWriter{header: http.Header{}, hash: h}
	m.ServeAsset(w, httptest.NewRequest(http.MethodGet, "/api/daemon/releases/assets/multica-linux-amd64.tar.gz", nil))
	return w, h.Sum(nil)
}

func assertNoSnapshotsLeft(t *testing.T, tmp string) {
	t.Helper()
	left, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("%d snapshot files left in the temp dir", len(left))
	}
}

func TestAssetSnapshotMemoryDoesNotScaleWithSize(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	asset := make([]byte, 8<<20)
	if _, err := rand.Read(asset); err != nil {
		t.Fatal(err)
	}
	dir := writeMirror(t, manifestJSON("example/fork", testVersion, digest(asset)), asset)
	m := New(dir, testSource)

	serveDiscard(m) // warm up one-time allocations
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	w, sum := serveDiscard(m)
	runtime.ReadMemStats(&after)

	if w.code != http.StatusOK || w.n != int64(len(asset)) || hex.EncodeToString(sum) != digest(asset) {
		t.Fatalf("status %d, %d bytes served", w.code, w.n)
	}
	alloc := after.TotalAlloc - before.TotalAlloc
	t.Logf("serving an 8 MiB asset allocated %d bytes", alloc)
	if alloc > 2<<20 {
		t.Fatalf("serving an 8 MiB asset allocated %d bytes; want a bounded copy buffer", alloc)
	}
	assertNoSnapshotsLeft(t, tmp)
}

func TestOversizedAssetIsRefusedAndCleanedUp(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	asset := []byte("fork daemon build")
	dir := writeMirror(t, manifestJSON("example/fork", testVersion, digest(asset)), asset)
	defer func(old int64) { maxAssetBytes = old }(maxAssetBytes)
	maxAssetBytes = int64(len(asset)) - 1

	w, _ := serveDiscard(New(dir, testSource))
	if w.code == http.StatusOK || w.n > 200 {
		t.Fatalf("oversized asset: status %d, %d bytes", w.code, w.n)
	}
	assertNoSnapshotsLeft(t, tmp)
}

func TestOverlappingDownloadsEachGetTheVerifiedAsset(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	asset := make([]byte, 1<<20)
	if _, err := rand.Read(asset); err != nil {
		t.Fatal(err)
	}
	dir := writeMirror(t, manifestJSON("example/fork", testVersion, digest(asset)), asset)
	m := New(dir, testSource)

	var wg sync.WaitGroup
	results := make([]*discardWriter, 8)
	sums := make([][]byte, len(results))
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], sums[i] = serveDiscard(m)
		}()
	}
	wg.Wait()
	for i, w := range results {
		if w.code != http.StatusOK || hex.EncodeToString(sums[i]) != digest(asset) {
			t.Fatalf("download %d: status %d, sha256 %x", i, w.code, sums[i])
		}
	}
	assertNoSnapshotsLeft(t, tmp)
}

func summaryOf(t *testing.T, m *Mirror) map[string]any {
	t.Helper()
	rec := get(t, m.ServeSummary, "/api/runtimes/mirror")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// Members read the pin, source and targets, never digests, file names or paths.
func TestSummaryShowsThePinWithoutAssetDetails(t *testing.T) {
	asset := []byte("fork daemon build")
	manifest := `{"version":"` + testVersion + `","source":"example/fork","assets":[` +
		`{"os":"linux","arch":"arm64","name":"b.tar.gz","sha256":"` + digest(asset) + `"},` +
		`{"os":"darwin","arch":"arm64","name":"a.tar.gz","sha256":"` + digest(asset) + `"}]}`
	dir := writeMirror(t, manifest, nil)

	got := summaryOf(t, New(dir, testSource))
	want := map[string]any{"state": "serving", "version": testVersion, "source": "example/fork",
		"targets": []any{"darwin/arm64", "linux/arm64"}}
	if b, _ := json.Marshal(got); string(b) != string(must(json.Marshal(want))) {
		t.Fatalf("summary = %s", b)
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

// An unset mirror and a broken one are different answers, and neither
// carries a version the UI could mistake for a pin.
func TestSummaryTellsUnsetFromUnavailable(t *testing.T) {
	broken := writeMirror(t, manifestJSON("multica-ai/multica", testVersion, digest([]byte("x"))), nil)
	for name, c := range map[string]struct {
		m     *Mirror
		state string
	}{
		"unset":          {New("", ""), "not_configured"},
		"no directory":   {New("", testSource), "not_configured"},
		"no source":      {New(broken, ""), "unavailable"},
		"upstream pin":   {New(broken, testSource), "unavailable"},
		"missing folder": {New(filepath.Join(t.TempDir(), "gone"), testSource), "unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			got := summaryOf(t, c.m)
			if len(got) != 1 || got["state"] != c.state {
				t.Fatalf("summary = %v, want only state %q", got, c.state)
			}
		})
	}
}

func TestReportedUpdateSourceKeepsOnlyKnownSources(t *testing.T) {
	for raw, want := range map[string]string{"server": "server", "release": "release", "": "", "Server": "", "github": ""} {
		if got := ReportedUpdateSource(raw); got != want {
			t.Errorf("ReportedUpdateSource(%q) = %q, want %q", raw, got, want)
		}
	}
}
