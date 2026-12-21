// Package daemonmirror serves pinned daemon release binaries and their
// SHA-256 digests from server-hosted storage, so daemons can update from the
// server they already trust instead of a public release host.
//
// The mirror directory holds manifest.json plus the asset files it names.
// The manifest carries file names only, never download URLs, so the server
// has no code path that fetches or redirects to another host. When the
// mirror is unconfigured, invalid, or pinned to the upstream repository, the
// endpoints answer 503 instead of falling back anywhere.
package daemonmirror

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ManifestFile is the pin file read from the mirror directory.
const ManifestFile = "manifest.json"

// AssetPathPrefix is the route prefix assets are served under.
const AssetPathPrefix = "/api/daemon/releases/assets/"

// maxAssetBytes bounds the on-disk snapshot of one asset. A variable so tests can
// exercise the limit without large fixtures.
var maxAssetBytes int64 = 512 << 20

// upstreamSource is refused as a mirror source: the mirror exists so that
// daemons never update from the upstream release line.
const upstreamSource = "multica-ai/multica"

var (
	// versionPattern requires a sortable build stamp: 0.17.0-YYYYMMDD-HHMM.
	// Base components carry no leading zeros, so equal versions sort equally.
	versionPattern = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)-(\d{8}-\d{4})$`)
	// minStampedBase is the first base version released with build stamps.
	minStampedBase = [3]int{0, 17, 0}
	sourcePattern  = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	sha256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	namePattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	targets        = map[string]bool{"linux/amd64": true, "linux/arm64": true, "darwin/arm64": true}
)

var errNotConfigured = errors.New("daemon release mirror is not configured")

// Asset is one pinned binary archive for one target.
type Asset struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// Manifest pins one daemon version and the digest of each target's asset.
type Manifest struct {
	Version string  `json:"version"`
	Source  string  `json:"source"`
	Assets  []Asset `json:"assets"`
}

// LoadManifest reads and validates dir/manifest.json. Unknown fields are
// rejected, so a manifest cannot smuggle in a download URL.
func LoadManifest(dir, source string) (*Manifest, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errNotConfigured
	}
	raw, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", ManifestFile, err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: content after the manifest object", ManifestFile)
	}
	return &m, m.validate(strings.TrimSpace(source))
}

func validVersion(v string) bool {
	parts := versionPattern.FindStringSubmatch(v)
	if parts == nil {
		return false
	}
	if _, err := time.Parse("20060102-1504", parts[4]); err != nil {
		return false
	}
	for i, min := range minStampedBase {
		n, err := strconv.Atoi(parts[i+1])
		if err != nil {
			return false
		}
		if n != min {
			return n > min
		}
	}
	return true
}

func (m *Manifest) validate(source string) error {
	if !validVersion(m.Version) {
		return fmt.Errorf("version %q is not a valid pinned build stamp", m.Version)
	}
	if !sourcePattern.MatchString(m.Source) {
		return fmt.Errorf("source %q is not owner/repo", m.Source)
	}
	if strings.EqualFold(m.Source, upstreamSource) {
		return fmt.Errorf("source %q is the upstream release line; refusing to mirror it", m.Source)
	}
	if source == "" {
		return errors.New("no release source is configured; refusing every manifest")
	}
	if !strings.EqualFold(m.Source, source) {
		return fmt.Errorf("source %q is not the configured release source %q", m.Source, source)
	}
	if len(m.Assets) == 0 {
		return errors.New("manifest pins no assets")
	}
	seen, names := map[string]bool{}, map[string]bool{}
	for _, a := range m.Assets {
		target := a.OS + "/" + a.Arch
		switch {
		case !targets[target]:
			return fmt.Errorf("unsupported target %q", target)
		case seen[target]:
			return fmt.Errorf("target %q is pinned twice", target)
		case names[a.Name]:
			return fmt.Errorf("asset name %q is pinned twice", a.Name)
		case !namePattern.MatchString(a.Name):
			return fmt.Errorf("asset name %q is not a plain file name", a.Name)
		case !sha256Pattern.MatchString(a.SHA256):
			return fmt.Errorf("asset %q needs a lowercase hex sha256", a.Name)
		}
		seen[target], names[a.Name] = true, true
	}
	return nil
}

// Mirror serves the manifest and assets from one directory.
type Mirror struct{ dir, source string }

// New returns a mirror rooted at dir that only serves builds from source
// (owner/repo). An empty dir or source leaves it unconfigured.
func New(dir, source string) *Mirror {
	return &Mirror{dir: strings.TrimSpace(dir), source: strings.TrimSpace(source)}
}

// load returns the validated manifest, or writes a 503 and returns nil.
func (m *Mirror) load(w http.ResponseWriter) *Manifest {
	manifest, err := LoadManifest(m.dir, m.source)
	if err != nil {
		if !errors.Is(err, errNotConfigured) {
			slog.Warn("daemon release mirror refused", "error", err)
		}
		writeError(w, http.StatusServiceUnavailable, "daemon release mirror is unavailable; no fallback source is used")
		return nil
	}
	return manifest
}

type manifestAsset struct {
	Asset
	URL string `json:"url"`
}

// ServeManifest answers GET /api/daemon/releases/manifest.
func (m *Mirror) ServeManifest(w http.ResponseWriter, r *http.Request) {
	manifest := m.load(w)
	if manifest == nil {
		return
	}
	assets := make([]manifestAsset, 0, len(manifest.Assets))
	for _, a := range manifest.Assets {
		assets = append(assets, manifestAsset{Asset: a, URL: AssetPathPrefix + a.Name})
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(struct {
		Version string          `json:"version"`
		Source  string          `json:"source"`
		Assets  []manifestAsset `json:"assets"`
	}{manifest.Version, manifest.Source, assets})
}

// ServeAsset answers GET /api/daemon/releases/assets/{name}. It copies the
// stored file once into a private temporary snapshot, hashes it on the way,
// and serves that snapshot only when the digest matches the manifest pin, so
// a file replaced while the response is being written cannot be served under
// the old digest. The snapshot is removed on every exit.
func (m *Mirror) ServeAsset(w http.ResponseWriter, r *http.Request) {
	manifest := m.load(w)
	if manifest == nil {
		return
	}
	name := path.Base(r.URL.Path)
	var pinned *Asset
	for i := range manifest.Assets {
		if manifest.Assets[i].Name == name {
			pinned = &manifest.Assets[i]
		}
	}
	if pinned == nil {
		writeError(w, http.StatusNotFound, "asset is not pinned by the mirror manifest")
		return
	}
	f, err := os.Open(filepath.Join(m.dir, pinned.Name))
	if err != nil {
		slog.Warn("daemon release mirror asset missing", "asset", pinned.Name, "error", err)
		writeError(w, http.StatusNotFound, "pinned asset is missing from the mirror")
		return
	}
	defer f.Close()
	// Copy into a private temporary file while hashing, so memory stays at
	// one copy buffer and the bytes served are the bytes hashed.
	snap, err := os.CreateTemp("", "daemon-mirror-*")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "snapshot pinned asset")
		return
	}
	defer func() {
		_ = snap.Close()
		_ = os.Remove(snap.Name())
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(snap, h), io.LimitReader(f, maxAssetBytes+1))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "snapshot pinned asset")
		return
	}
	if n > maxAssetBytes {
		slog.Error("daemon release mirror asset too large", "asset", pinned.Name, "limit", maxAssetBytes)
		writeError(w, http.StatusBadGateway, "stored asset exceeds the size limit; refusing to serve it")
		return
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != pinned.SHA256 {
		slog.Error("daemon release mirror sha256 mismatch", "asset", pinned.Name, "expected", pinned.SHA256, "actual", got)
		writeError(w, http.StatusBadGateway, "stored asset does not match its pinned sha256; refusing to serve it")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Checksum-Sha256", pinned.SHA256)
	if _, err := snap.Seek(0, io.SeekStart); err != nil {
		writeError(w, http.StatusInternalServerError, "snapshot pinned asset")
		return
	}
	http.ServeContent(w, r, pinned.Name, time.Time{}, snap)
}

// ServeSummary answers GET /api/runtimes/mirror for workspace members: the
// pinned version, source and targets, or why there is none. It never returns
// digests, file names or the mirror directory.
func (m *Mirror) ServeSummary(w http.ResponseWriter, r *http.Request) {
	resp := map[string]any{"state": "not_configured"}
	if manifest, err := LoadManifest(m.dir, m.source); err == nil {
		targets := make([]string, 0, len(manifest.Assets))
		for _, a := range manifest.Assets {
			targets = append(targets, a.OS+"/"+a.Arch)
		}
		sort.Strings(targets)
		resp = map[string]any{"state": "serving", "version": manifest.Version, "source": manifest.Source, "targets": targets}
	} else if !errors.Is(err, errNotConfigured) {
		slog.Warn("daemon release mirror summary unavailable", "error", err)
		resp["state"] = "unavailable"
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(resp)
}

// ReportedUpdateSource keeps only the update sources a daemon may report:
// "server" (this mirror) or "release" (public releases).
func ReportedUpdateSource(raw string) string {
	if raw == "server" || raw == "release" {
		return raw
	}
	return ""
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
