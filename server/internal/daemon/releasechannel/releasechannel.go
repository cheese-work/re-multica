//go:build unix

// Package releasechannel reads a signed daemon release policy and stages the
// approved binary in a private directory. It never installs, swaps or restarts:
// the live executable is only stat'ed. Nothing calls Stage yet.
package releasechannel

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
)

const (
	SchemaVersion, HelperProtocol = 1, 1 // the only policy schema and helper protocol this build accepts
	DefaultMaxArchiveBytes        = 256 << 20
	DefaultProbeTimeout           = 10 * time.Second
	maxPolicyBytes                = 64 << 10
	stateFileName                 = "channel-state.json"
)

var (
	ErrDisabled = errors.New("release channel: not enabled")
	ErrFrozen   = errors.New("release channel: updates frozen")
	ErrRejected = errors.New("release channel: rejected")
	errRedirect = errors.New("redirects are not followed")
)

// Config comes from the installation administrator's private configuration.
// PolicyURL is the fixed HTTPS policy location, ArtifactOrigin the only host
// artifacts may come from, VersionPin an optional exact version, StateDir a
// private directory on the live executable's filesystem.
type Config struct {
	Enabled, Frozen                                bool
	PolicyURL, ArtifactOrigin, Channel, VersionPin string
	PublicKey                                      ed25519.PublicKey
	CurrentVersion, ServerVersion, StateDir        string
	LiveExecutable, GOOS, GOARCH                   string // GOOS and GOARCH default to this process
	Transport                                      http.RoundTripper
	MaxArchiveBytes                                int64
	ProbeTimeout                                   time.Duration
}

// Policy is the signed payload published by the release administrator.
type Policy struct {
	Schema         int       `json:"schema"`
	Channel        string    `json:"channel"`
	Generation     uint64    `json:"generation"`
	ExpiresAt      time.Time `json:"expires_at"`
	Version        string    `json:"version"`
	OS             string    `json:"os"`
	Arch           string    `json:"arch"`
	ArtifactURL    string    `json:"artifact_url"`
	ArchiveSHA256  string    `json:"archive_sha256"`
	BinarySHA256   string    `json:"binary_sha256"`
	ServerMin      string    `json:"server_min"`
	ServerMax      string    `json:"server_max"`
	HelperProtocol int       `json:"helper_protocol"`
}

// Envelope carries the exact payload bytes and their Ed25519 signature.
type Envelope struct {
	Payload   []byte `json:"payload"`
	Signature []byte `json:"signature"`
}

// State persists across attempts and rollbacks. Quarantined holds binary digests.
type State struct {
	Generation    uint64   `json:"generation"`
	PayloadSHA256 string   `json:"payload_sha256"`
	Quarantined   []string `json:"quarantined,omitempty"`
}

// Staged describes a verified binary waiting in StateDir.
type Staged struct {
	Path, Version, BinarySHA256 string
	Generation                  uint64
}

func failIf(bad bool, format string, args ...any) error {
	if !bad {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrRejected, fmt.Sprintf(format, args...))
}

// Stage verifies the policy, then downloads, verifies, stages and probes the
// approved binary. Any failure leaves no staged file behind.
func Stage(ctx context.Context, cfg Config) (*Staged, error) {
	if !cfg.Enabled {
		return nil, ErrDisabled
	}
	if cfg.Frozen {
		return nil, ErrFrozen
	}
	if err := checkConfig(&cfg); err != nil {
		return nil, err
	}
	client := &http.Client{Transport: cfg.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect }}
	raw, err := fetch(ctx, client, cfg.PolicyURL, maxPolicyBytes)
	if err != nil {
		return nil, fmt.Errorf("fetch policy: %w", err)
	}
	p, digest, err := verifyPolicy(cfg, raw)
	if err != nil {
		return nil, err
	}
	st, err := loadState(cfg.StateDir)
	if err != nil {
		return nil, fmt.Errorf("read channel state: %w", err)
	}
	if err := errors.Join(
		failIf(p.Generation < st.Generation, "replayed generation %d, already saw %d", p.Generation, st.Generation),
		failIf(p.Generation == st.Generation && digest != st.PayloadSHA256, "conflicting policy for generation %d", p.Generation),
		failIf(slices.Contains(st.Quarantined, p.BinarySHA256), "binary %s is quarantined", p.BinarySHA256),
	); err != nil {
		return nil, err
	}
	st.Generation, st.PayloadSHA256 = p.Generation, digest
	if err := writeFileAtomic(cfg.StateDir, stateFileName, mustJSON(st), 0o600); err != nil {
		return nil, fmt.Errorf("save channel state: %w", err)
	}
	archive, err := fetch(ctx, client, p.ArtifactURL, cfg.MaxArchiveBytes)
	if err != nil {
		return nil, fmt.Errorf("fetch artifact: %w", err)
	}
	bin, err := extractBinary(archive, p, cfg.MaxArchiveBytes)
	if err != nil {
		return nil, err
	}
	staged := filepath.Join(cfg.StateDir, "multica-"+strings.TrimPrefix(p.Version, "v")+".staged")
	if err := writeFileAtomic(cfg.StateDir, filepath.Base(staged), bin, 0o700); err != nil {
		return nil, fmt.Errorf("write staged binary: %w", err)
	}
	if err := probe(ctx, cfg, staged, p); err != nil {
		os.Remove(staged)
		return nil, err
	}
	return &Staged{Path: staged, Version: p.Version, BinarySHA256: p.BinarySHA256, Generation: p.Generation}, nil
}

// checkConfig fills defaults and requires a private state directory on the
// same filesystem as the live executable, so a later swap can be a rename.
func checkConfig(cfg *Config) error {
	cfg.GOOS, cfg.GOARCH = cmp.Or(cfg.GOOS, runtime.GOOS), cmp.Or(cfg.GOARCH, runtime.GOARCH)
	cfg.MaxArchiveBytes = cmp.Or(cfg.MaxArchiveBytes, DefaultMaxArchiveBytes)
	cfg.ProbeTimeout = cmp.Or(cfg.ProbeTimeout, DefaultProbeTimeout)
	if err := failIf(!isHTTPS(cfg.PolicyURL) || !filepath.IsAbs(cfg.StateDir), "policy URL must be HTTPS and the state directory absolute"); err != nil {
		return err
	}
	var state, live syscall.Stat_t
	mkErr := os.MkdirAll(cfg.StateDir, 0o700)
	info, err := os.Lstat(cfg.StateDir)
	statErr := errors.Join(syscall.Stat(cfg.StateDir, &state), syscall.Stat(filepath.Dir(cfg.LiveExecutable), &live))
	return errors.Join(
		failIf(mkErr != nil || err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0, "state directory must be a private directory, not a link"),
		failIf(statErr != nil || state.Dev != live.Dev, "state directory must share the live executable's filesystem"),
	)
}

// verifyPolicy checks the signature over the exact payload bytes before
// parsing them, then every field. It returns the payload digest.
func verifyPolicy(cfg Config, raw []byte) (*Policy, string, error) {
	var env Envelope
	var p Policy
	if err := decodeStrict(raw, &env); err != nil || len(cfg.PublicKey) != ed25519.PublicKeySize ||
		!ed25519.Verify(cfg.PublicKey, env.Payload, env.Signature) {
		return nil, "", failIf(true, "envelope signature does not verify")
	}
	if err := decodeStrict(env.Payload, &p); err != nil {
		return nil, "", failIf(true, "malformed policy: %v", err)
	}
	u, err := url.Parse(p.ArtifactURL)
	origin, oerr := url.Parse(cfg.ArtifactOrigin)
	urlOK := err == nil && oerr == nil && isHTTPS(p.ArtifactURL) && u.Host == origin.Host && u.RawQuery == "" &&
		u.Fragment == "" && u.RawPath == "" && path.Clean(u.Path) == u.Path && !strings.Contains(u.Path, "..")
	serverOK := cli.IsReleaseVersion(cfg.ServerVersion) && cli.IsReleaseVersion(p.ServerMin) && cli.IsReleaseVersion(p.ServerMax) &&
		!cli.IsNewerVersion(p.ServerMin, cfg.ServerVersion) && !cli.IsNewerVersion(cfg.ServerVersion, p.ServerMax)
	isDigest := func(s string) bool { return len(s) == 2*sha256.Size && strings.Trim(s, "0123456789abcdef") == "" }
	return &p, sha256Hex(env.Payload), errors.Join(
		failIf(p.Schema != SchemaVersion, "unknown schema %d", p.Schema),
		failIf(p.Channel != cfg.Channel || p.Generation == 0, "policy is for channel %q generation %d", p.Channel, p.Generation),
		failIf(!time.Now().Before(p.ExpiresAt), "policy expired at %s", p.ExpiresAt.Format(time.RFC3339)),
		failIf(p.OS != cfg.GOOS || p.Arch != cfg.GOARCH, "policy is for %s/%s", p.OS, p.Arch),
		failIf(p.HelperProtocol != HelperProtocol, "unsupported helper protocol %d", p.HelperProtocol),
		failIf(!cli.IsReleaseVersion(p.Version) || !cli.IsNewerVersion(p.Version, cfg.CurrentVersion), "version %q is not a release newer than %q", p.Version, cfg.CurrentVersion),
		failIf(cfg.VersionPin != "" && strings.TrimPrefix(p.Version, "v") != strings.TrimPrefix(cfg.VersionPin, "v"), "version %s conflicts with pin %s", p.Version, cfg.VersionPin),
		failIf(!serverOK, "server %q is outside %q..%q", cfg.ServerVersion, p.ServerMin, p.ServerMax),
		failIf(!isDigest(p.ArchiveSHA256) || !isDigest(p.BinarySHA256), "policy digests must be lowercase SHA-256 hex"),
		failIf(!urlOK, "artifact URL %q is outside the allowed origin", p.ArtifactURL),
	)
}

// fetch sends no credentials, refuses redirects and bounds the body.
func fetch(ctx context.Context, client *http.Client, rawURL string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	return data, errors.Join(
		failIf(resp.StatusCode != http.StatusOK, "HTTP %d from %s", resp.StatusCode, rawURL),
		failIf(int64(len(data)) > limit, "response from %s exceeds %d bytes", rawURL, limit),
	)
}

// extractBinary checks the archive digest, then returns the single regular
// `multica` entry if its digest matches. Links, devices, absolute or escaping
// names and a second candidate are rejected, and decompression is bounded.
func extractBinary(archive []byte, p *Policy, limit int64) ([]byte, error) {
	if sha256Hex(archive) != p.ArchiveSHA256 {
		return nil, failIf(true, "archive digest does not match the policy")
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, failIf(true, "archive: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(io.LimitReader(gz, limit))
	var bin []byte
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, failIf(true, "archive: %v", err)
		}
		name := path.Clean(hdr.Name)
		target := hdr.Typeflag == tar.TypeReg && path.Base(name) == "multica"
		if err := errors.Join(
			failIf(path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../"), "archive entry %q escapes the archive", hdr.Name),
			failIf(hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeDir, "archive entry %q is not a regular file", hdr.Name),
			failIf(target && bin != nil, "archive has more than one multica entry"),
		); err != nil {
			return nil, err
		}
		if target {
			if bin, err = io.ReadAll(tr); err != nil {
				return nil, failIf(true, "archive: %v", err)
			}
		}
	}
	return bin, failIf(bin == nil || sha256Hex(bin) != p.BinarySHA256, "archive has no multica entry matching the policy digest")
}

// probe re-hashes the staged file, then runs `--version` with an empty
// environment in a throwaway directory so no daemon credentials are visible.
func probe(ctx context.Context, cfg Config, staged string, p *Policy) error {
	if onDisk, err := os.ReadFile(staged); err != nil || sha256Hex(onDisk) != p.BinarySHA256 {
		return failIf(true, "staged binary changed before execution")
	}
	home, err := os.MkdirTemp(cfg.StateDir, ".probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	ctx, cancel := context.WithTimeout(ctx, cfg.ProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, staged, "--version")
	cmd.Dir, cmd.Env, cmd.WaitDelay = home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, time.Second
	out, err := cmd.Output()
	if err != nil {
		return failIf(true, "version probe failed: %v", err)
	}
	line, _, _ := strings.Cut(string(out), "\n")
	f := strings.Fields(line)
	return failIf(len(f) < 2 || f[0] != "multica" || strings.TrimPrefix(f[1], "v") != strings.TrimPrefix(p.Version, "v"),
		"version probe reported %q, want %s", line, p.Version)
}

func loadState(dir string) (st State, err error) {
	data, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &st)
	}
	return st, err
}

func writeFileAtomic(dir, name string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(dir, "."+name+"-")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func isHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func mustJSON(v any) []byte {
	data, _ := json.Marshal(v)
	return data
}
