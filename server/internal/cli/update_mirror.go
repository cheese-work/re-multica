package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/selfexec"
)

// Server mirror update source: the pinned build, daemon token, SHA-256 and a
// --version probe before activation. No redirect, no public release fallback.

const (
	mirrorManifestPath    = "/api/daemon/releases/manifest"
	mirrorAssetPathPrefix = "/api/daemon/releases/assets/"
	maxMirrorArchiveBytes = 512 << 20
)

var (
	mirrorVersionPattern = regexp.MustCompile(`^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-(\d{8}-\d{4}))?$`)
	mirrorSHA256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type MirrorAsset struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	URL    string `json:"url"`
}

type MirrorManifest struct {
	Version string        `json:"version"`
	Source  string        `json:"source"`
	Assets  []MirrorAsset `json:"assets"`
}

// resolveUpdateExecutable returns the binary to replace; a variable for tests.
var resolveUpdateExecutable = func() (string, error) {
	exePath, err := selfexec.Resolve()
	if err == nil {
		exePath, err = filepath.EvalSymlinks(exePath)
	}
	if err != nil {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	return exePath, nil
}

// parseMirrorVersion splits 0.17.0[-YYYYMMDD-HHMM] into base and a valid stamp.
func parseMirrorVersion(v string) (base [3]int, stamp string, ok bool) {
	m := mirrorVersionPattern.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return base, "", false
	}
	for i := range base {
		base[i], _ = strconv.Atoi(m[i+1]) // digits only; the pattern bounds them
	}
	if _, err := time.Parse("20060102-1504", m[4]); m[4] != "" && err != nil {
		return base, "", false
	}
	return base, m[4], true
}

// IsMirrorVersion reports whether v is a stamped build like 0.17.0-20261221-0011.
func IsMirrorVersion(v string) bool {
	_, stamp, ok := parseMirrorVersion(v)
	return ok && stamp != ""
}

// IsNewerMirrorVersion: stamped latest vs stamped or plain current; a stamp
// outranks the plain release with the same base.
func IsNewerMirrorVersion(latest, current string) bool {
	lb, ls, okL := parseMirrorVersion(latest)
	cb, cs, okC := parseMirrorVersion(current)
	if !okL || !okC || ls == "" {
		return false
	}
	for i := range lb {
		if lb[i] != cb[i] {
			return lb[i] > cb[i]
		}
	}
	return ls > cs
}

func mirrorGet(ctx context.Context, timeout time.Duration, serverURL, token, path string, limit int64) ([]byte, error) {
	client := &http.Client{Timeout: timeout, Transport: DefaultTransport(), CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("daemon release mirror redirected; refusing to follow")
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(serverURL, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("daemon release mirror returned %d for %s", resp.StatusCode, path)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err == nil && int64(len(body)) > limit {
		return nil, fmt.Errorf("daemon release mirror response for %s exceeds %d bytes", path, limit)
	}
	return body, err
}

// FetchMirrorManifest reads and validates the server's pinned release.
func FetchMirrorManifest(ctx context.Context, serverURL, token string) (*MirrorManifest, error) {
	if strings.TrimSpace(serverURL) == "" || token == "" {
		return nil, errors.New("daemon release mirror needs the server URL and a daemon token")
	}
	raw, err := mirrorGet(ctx, 30*time.Second, serverURL, token, mirrorManifestPath, 64<<10)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m MirrorManifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("parse mirror manifest: %w", err)
	}
	if err := dec.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("parse mirror manifest: content after the manifest object")
	}
	if !IsMirrorVersion(m.Version) {
		return nil, fmt.Errorf("mirror manifest version %q is not a stamped build", m.Version)
	}
	for _, a := range m.Assets {
		if !mirrorSHA256Pattern.MatchString(a.SHA256) || a.Name == "" || a.URL != mirrorAssetPathPrefix+a.Name {
			return nil, fmt.Errorf("mirror manifest asset %q is not a pinned server asset", a.Name)
		}
	}
	return &m, nil
}

// UpdateViaMirror installs the mirror's build for this platform. A non-empty
// targetVersion must equal the pinned version.
func UpdateViaMirror(ctx context.Context, serverURL, token, targetVersion string, timeout time.Duration) (string, error) {
	want := strings.TrimPrefix(targetVersion, "v")
	if targetVersion != "" && (want != strings.TrimSpace(want) || !IsMirrorVersion(want)) {
		return "", fmt.Errorf("target version %q is not a stamped build", targetVersion)
	}
	m, err := FetchMirrorManifest(ctx, serverURL, token)
	if err != nil {
		return "", err
	}
	if want != "" && want != m.Version {
		return "", fmt.Errorf("daemon release mirror pins %s, not the requested %s", m.Version, want)
	}
	var asset *MirrorAsset
	for i := range m.Assets {
		if m.Assets[i].OS == runtime.GOOS && m.Assets[i].Arch == runtime.GOARCH {
			asset = &m.Assets[i]
		}
	}
	if asset == nil {
		return "", fmt.Errorf("daemon release mirror pins no build for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	archive, err := mirrorGet(ctx, updateDownloadTimeoutOrDefault(timeout), serverURL, token, asset.URL, maxMirrorArchiveBytes)
	if err != nil {
		return "", fmt.Errorf("download failed: %w", err)
	}
	if err := verifyAssetSHA256(archive, asset.SHA256, asset.Name); err != nil {
		return "", fmt.Errorf("verify download: %w", err)
	}
	exePath, err := resolveUpdateExecutable()
	if err != nil {
		return "", err
	}
	return installReleaseArchive(exePath, asset.Name, archive, probeMirrorBuild(m.Version))
}

// probeMirrorBuild runs the staged binary's --version with an empty
// environment and a 10s limit, and requires it to report the pinned version.
func probeMirrorBuild(version string) func(string) error {
	return func(path string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, "--version")
		cmd.Env, cmd.WaitDelay = []string{}, 2*time.Second
		out, err := cmd.Output()
		line, _, _ := strings.Cut(string(out), "\n")
		if f := strings.Fields(line); err != nil || len(f) < 2 || f[0] != "multica" || strings.TrimPrefix(f[1], "v") != version {
			return fmt.Errorf("staged build failed its --version probe (err %v, reported %q), want %s", err, strings.TrimSpace(line), version)
		}
		return nil
	}
}
