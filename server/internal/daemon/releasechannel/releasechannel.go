//go:build unix

// Package releasechannel stages signed, approved daemon releases without installing them.
package releasechannel

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
)

const (
	SchemaVersion, HelperProtocol  = 1, 1 // the only versions this build accepts
	DefaultMaxArchiveBytes         = 256 << 20
	maxPolicyBytes, maxProbeOutput = 64 << 10, 4 << 10
	stateFileName                  = "channel-state.json"
	lockFileName                   = "channel-state.lock"
	stagingLockName                = "channel-staging.lock" // one Stage at a time; Quarantine never takes it
)

var (
	ErrDisabled     = errors.New("release channel: not enabled")
	ErrFrozen       = errors.New("release channel: updates frozen")
	ErrRejected     = errors.New("release channel: rejected")
	ErrNoUpdate     = errors.New("release channel: nothing to install") // comes with ErrRejected
	maxProbeTimeout = 10 * time.Second                                  // caps Config.ProbeTimeout; a variable only for tests
)

// Config is private administrator configuration. StateDir must already exist, private, owned and link-free.
type Config struct {
	Enabled, Frozen                                bool
	PolicyURL, ArtifactOrigin, Channel, VersionPin string
	PublicKey                                      ed25519.PublicKey
	CurrentVersion, ServerVersion                  string
	StateDir, LiveExecutable                       string
	Transport                                      http.RoundTripper
	MaxArchiveBytes                                int64
	ProbeTimeout                                   time.Duration
}

// Policy is the signed payload. Its JSON keys are the field names.
type Policy struct {
	Schema, HelperProtocol                  int
	Generation                              uint64
	ExpiresAt                               time.Time
	Channel, Version, OS, Arch, ArtifactURL string
	ArchiveSHA256, BinarySHA256             string
	ServerMin, ServerMax                    string
}

// State persists across attempts and rollbacks. Quarantined holds binary digests.
type State struct {
	Generation    uint64
	PayloadSHA256 string
	Quarantined   []string
}

func failIf(bad bool, format string, args ...any) error {
	if !bad {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrRejected, fmt.Sprintf(format, args...))
}

// Stage returns the path of the verified, probed binary. A failure removes the file this call wrote.
func Stage(ctx context.Context, cfg Config) (staged string, p *Policy, err error) {
	client, err := open(&cfg)
	if err != nil {
		return "", nil, err
	}
	unlock, err := lock(ctx, cfg.StateDir, stagingLockName)
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	var archive, bin []byte
	do := func(step func() error) {
		if err == nil {
			err = step()
		}
	}
	do(func() (e error) { p, e = approve(ctx, client, cfg); return })
	do(func() (e error) { archive, e = fetch(ctx, client, p.ArtifactURL, cfg.MaxArchiveBytes); return })
	do(func() (e error) { bin, e = extractBinary(archive, p, cfg.MaxArchiveBytes); return })
	do(func() (e error) {
		name := fmt.Sprintf("multica-%s-%d.staged", p.Version, p.Generation) // a newer policy's file is its own
		staged, e = writeFileAtomic(cfg.StateDir, name, bin, 0o700)
		return
	})
	do(func() error { return probe(ctx, cfg, staged, p) })
	do(func() error { return stillApproved(ctx, cfg.StateDir, p) })
	if err != nil {
		os.Remove(staged)
		return "", nil, err
	}
	removeOtherStaged(cfg.StateDir, filepath.Base(staged))
	return staged, p, nil
}

// Recheck fails unless the channel, as published now, still approves the release
// that Stage returned. ctx bounds the whole check.
func Recheck(ctx context.Context, cfg Config, staged string, p *Policy) error {
	client, err := open(&cfg)
	if err != nil {
		return err
	}
	now, err := approve(ctx, client, cfg)
	if err != nil {
		return err
	}
	bin, err := os.ReadFile(staged)
	return errors.Join(err, failIf(now.Version != p.Version || now.BinarySHA256 != p.BinarySHA256 || sha256Hex(bin) != p.BinarySHA256,
		"the approval no longer covers the staged release"))
}

// removeOtherStaged drops the files earlier calls left behind. Their releases
// are no longer the current approval, and a failure here only costs disk space.
func removeOtherStaged(stateDir, keep string) {
	entries, _ := os.ReadDir(stateDir)
	for _, e := range entries {
		name := e.Name()
		staged := strings.HasPrefix(name, "multica-") && strings.HasSuffix(name, ".staged")
		partial := strings.HasPrefix(name, ".multica-") && strings.Contains(name, ".staged-") // a killed write
		if name != keep && e.Type().IsRegular() && (staged || partial) {
			os.Remove(filepath.Join(stateDir, name))
		}
	}
}

// open refuses a disabled or frozen channel, and unreadable state before anything is fetched.
func open(cfg *Config) (*http.Client, error) {
	if !cfg.Enabled {
		return nil, ErrDisabled
	}
	if cfg.Frozen {
		return nil, ErrFrozen
	}
	err := checkConfig(cfg)
	if err == nil {
		err = loadState(cfg.StateDir, &State{}) // state is replaced atomically, so no lock to read it
	}
	return &http.Client{Transport: cfg.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, err
}

// lock waits until ctx is done for exclusive use of a lock file. lockFileName
// guards the channel state and is never held across network or probe work: a
// rollback waits for it in Quarantine while the daemon is stopped.
func lock(ctx context.Context, stateDir, name string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(stateDir, name), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if errors.Is(err, syscall.EWOULDBLOCK) {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(50 * time.Millisecond):
				continue
			}
		}
		f.Close()
		return nil, err
	}
}

// approve checks the published policy against the stored state. The generation
// of every authentic newer policy is saved, even one that is refused, so that an
// older approval cannot be served again.
func approve(ctx context.Context, client *http.Client, cfg Config) (*Policy, error) {
	raw, err := fetch(ctx, client, cfg.PolicyURL, maxPolicyBytes)
	if err != nil {
		return nil, err
	}
	unlock, err := lock(ctx, cfg.StateDir, lockFileName)
	if err != nil {
		return nil, err
	}
	defer unlock()
	var st State
	if err := loadState(cfg.StateDir, &st); err != nil {
		return nil, err
	}
	seen := st.Generation
	p, err := verifyPolicy(cfg, &st, raw)
	var serr error
	if st.Generation != seen {
		serr = saveState(cfg.StateDir, st)
	} else {
		serr = syncDir(cfg.StateDir) // an earlier save may not have synced
	}
	if serr != nil {
		return p, serr // alone, so that ErrNoUpdate never covers it
	}
	return p, err
}

// stillApproved rechecks what may have been saved while Stage ran unlocked.
func stillApproved(ctx context.Context, stateDir string, p *Policy) error {
	unlock, err := lock(ctx, stateDir, lockFileName)
	if err != nil {
		return err
	}
	defer unlock()
	var st State
	if err := loadState(stateDir, &st); err != nil {
		return err
	}
	return errors.Join(
		failIf(slices.Contains(st.Quarantined, p.BinarySHA256), "binary %s is quarantined", p.BinarySHA256),
		failIf(st.Generation != p.Generation, "generation %d was replaced by %d while staging", p.Generation, st.Generation))
}

// saveState returns once the state would survive power loss.
func saveState(stateDir string, st State) error {
	data, _ := json.Marshal(st)
	if _, err := writeFileAtomic(stateDir, stateFileName, data, 0o600); err != nil {
		return err
	}
	return syncDir(stateDir)
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// loadState leaves st empty when no state exists yet.
func loadState(stateDir string, st *State) error {
	var data []byte
	f, e := os.OpenFile(filepath.Join(stateDir, stateFileName), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	} else if e == nil {
		defer f.Close()
		data, e = io.ReadAll(io.LimitReader(f, maxPolicyBytes+1))
	}
	e = errors.Join(e, decodeStrict(data, st))
	canonical, _ := json.Marshal(st) // only this form is written, so null, duplicate or refolded keys never match
	return failIf(e != nil || len(data) > maxPolicyBytes || st.Generation == 0 || !bytes.Equal(data, canonical),
		"unreadable, linked, oversized, ambiguous or zero-generation channel state: %v", e)
}

// Quarantine makes later Stage and Recheck calls refuse the binary with this digest.
func Quarantine(stateDir, binarySHA256 string) error {
	unlock, err := lock(context.Background(), stateDir, lockFileName)
	if err != nil {
		return err
	}
	defer unlock()
	var st State
	if err := loadState(stateDir, &st); err != nil {
		return err
	}
	if err := failIf(st.Generation == 0, "no channel state to quarantine in"); err != nil {
		return err
	}
	// The entry must survive power loss: the caller closes its journal next.
	if slices.Contains(st.Quarantined, binarySHA256) {
		return syncDir(stateDir)
	}
	st.Quarantined = append(st.Quarantined, binarySHA256)
	return saveState(stateDir, st)
}

func checkConfig(cfg *Config) error {
	cfg.MaxArchiveBytes = cmp.Or(cfg.MaxArchiveBytes, DefaultMaxArchiveBytes)
	cfg.ProbeTimeout = min(cmp.Or(cfg.ProbeTimeout, maxProbeTimeout), maxProbeTimeout)
	state := filepath.Clean(cfg.StateDir)
	resolved, rerr := filepath.EvalSymlinks(state)
	live, lerr := filepath.EvalSymlinks(cfg.LiveExecutable)
	var sst, lst syscall.Stat_t
	statErr := errors.Join(rerr, lerr, syscall.Stat(state, &sst), syscall.Stat(filepath.Dir(live), &lst))
	return errors.Join(
		failIf(!isHTTPS(cfg.PolicyURL) || !isHTTPS(cfg.ArtifactOrigin) || strings.Contains(strings.TrimPrefix(cfg.ArtifactOrigin, "https://"), "/") || cfg.Channel == "",
			"policy URL must be HTTPS, artifact origin https://host[:port], and a channel is required"),
		failIf(statErr != nil || resolved != state || cfg.StateDir != state || !filepath.IsAbs(state), "state directory must exist as a clean absolute path without links: %v", statErr),
		failIf(sst.Mode&syscall.S_IFMT != syscall.S_IFDIR || sst.Mode&0o077 != 0 || int(sst.Uid) != os.Getuid(), "state directory must be private and owned by this user"),
		failIf(!filepath.IsAbs(cfg.LiveExecutable) || strings.HasPrefix(filepath.Clean(cfg.LiveExecutable), state+"/") || strings.HasPrefix(live, state+"/") || sst.Dev != lst.Dev,
			"live executable must be an absolute path outside the state directory, on its filesystem"),
	)
}

// verifyPolicy checks the signature over the exact payload bytes before parsing them, then every field and st.
func verifyPolicy(cfg Config, st *State, raw []byte) (*Policy, error) {
	var env struct{ Payload, Signature []byte }
	var p Policy
	if decodeStrict(raw, &env) != nil || len(cfg.PublicKey) != ed25519.PublicKeySize ||
		!ed25519.Verify(cfg.PublicKey, env.Payload, env.Signature) || decodeStrict(env.Payload, &p) != nil {
		return nil, failIf(true, "envelope signature does not verify or the signed policy is malformed")
	}
	digest := sha256Hex(env.Payload)
	u, err := url.Parse(p.ArtifactURL)
	urlOK := err == nil && isHTTPS(p.ArtifactURL) && "https://"+u.Host == cfg.ArtifactOrigin && u.RawQuery == "" && u.Fragment == "" &&
		u.RawPath == "" && filepath.Clean(u.Path) == u.Path && !strings.Contains(u.Path, "..")
	// The range names plain base releases, so a stamped server counts as its base.
	server := baseVersion(cfg.ServerVersion)
	serverOK := cli.IsReleaseVersion(server) && cli.IsReleaseVersion(p.ServerMin) && cli.IsReleaseVersion(p.ServerMax) &&
		!cli.IsNewerVersion(p.ServerMin, server) && !cli.IsNewerVersion(server, p.ServerMax)
	isDigest := func(s string) bool { return len(s) == 2*sha256.Size && strings.Trim(s, "0123456789abcdef") == "" }
	err = errors.Join(
		failIf(p.Schema != SchemaVersion, "unknown schema %d", p.Schema),
		failIf(p.Channel != cfg.Channel || p.Generation == 0, "policy is for channel %q generation %d", p.Channel, p.Generation),
		failIf(!time.Now().Before(p.ExpiresAt), "policy expired at %s", p.ExpiresAt.Format(time.RFC3339)),
		failIf(p.OS != runtime.GOOS || p.Arch != runtime.GOARCH, "policy is for %s/%s", p.OS, p.Arch),
		failIf(p.HelperProtocol != HelperProtocol, "unsupported helper protocol %d", p.HelperProtocol),
		failIf(!cli.IsReleaseVersion(baseVersion(p.Version)) || !cli.IsReleaseVersion(baseVersion(cfg.CurrentVersion)), "version %q and installed %q must be releases", p.Version, cfg.CurrentVersion),
		failIf(!serverOK, "server %q is outside %q..%q", cfg.ServerVersion, p.ServerMin, p.ServerMax),
		failIf(!isDigest(p.ArchiveSHA256) || !isDigest(p.BinarySHA256), "policy digests must be lowercase SHA-256 hex"),
		failIf(!urlOK, "artifact URL %q is outside the allowed origin", p.ArtifactURL),
		failIf(p.Generation < st.Generation, "replayed generation %d, already saw %d", p.Generation, st.Generation),
		failIf(p.Generation == st.Generation && digest != st.PayloadSHA256, "conflicting policy for generation %d", p.Generation),
		failIf(slices.Contains(st.Quarantined, p.BinarySHA256), "binary %s is quarantined", p.BinarySHA256),
	)
	// A sound policy this installation has no use for is not a fault.
	pinned := cfg.VersionPin != "" && strings.TrimPrefix(p.Version, "v") != strings.TrimPrefix(cfg.VersionPin, "v")
	if err == nil && (pinned || !isNewer(p.Version, cfg.CurrentVersion)) {
		err = fmt.Errorf("%w: %w: version %s, installed %s, pin %q", ErrRejected, ErrNoUpdate, p.Version, cfg.CurrentVersion, cfg.VersionPin)
	}
	if p.Channel == cfg.Channel && p.Generation > st.Generation {
		st.Generation, st.PayloadSHA256 = p.Generation, digest
	}
	return &p, err
}

// baseVersion drops a valid fork build stamp (x.y.z-YYYYMMDD-HHMM). Anything
// else comes back unchanged, for cli.IsReleaseVersion to judge.
func baseVersion(v string) string {
	if cli.IsMirrorVersion(v) {
		v, _, _ = strings.Cut(v, "-")
	}
	return v
}

// isNewer ranks a stamp above the plain release and earlier stamps of its base.
func isNewer(target, installed string) bool {
	if cli.IsMirrorVersion(target) {
		return cli.IsNewerMirrorVersion(target, installed)
	}
	return cli.IsNewerVersion(target, baseVersion(installed))
}

func fetch(ctx context.Context, client *http.Client, rawURL string, limit int64) ([]byte, error) {
	var resp *http.Response
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err == nil {
		resp, err = client.Do(req)
	}
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	return data, errors.Join(err,
		failIf(resp.StatusCode != http.StatusOK, "HTTP %d from %s", resp.StatusCode, rawURL),
		failIf(int64(len(data)) > limit, "response from %s exceeds %d bytes", rawURL, limit))
}

func extractBinary(archive []byte, p *Policy, limit int64) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if sha256Hex(archive) != p.ArchiveSHA256 || err != nil {
		return nil, failIf(true, "archive digest does not match the policy or archive is unreadable: %v", err)
	}
	defer gz.Close()
	stream := &io.LimitedReader{R: gz, N: limit + 1}
	tr := tar.NewReader(stream)
	var bin []byte
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		} else if err != nil {
			return nil, failIf(true, "archive: %v", err)
		}
		name := filepath.Clean(hdr.Name)
		target := hdr.Typeflag == tar.TypeReg && filepath.Base(name) == "multica"
		if err := failIf(filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") || (target && bin != nil) ||
			(hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeDir), "archive entry %q escapes, repeats multica or is not a regular file", hdr.Name); err != nil {
			return nil, err
		}
		if target {
			if bin, err = io.ReadAll(tr); err != nil {
				return nil, failIf(true, "archive: %v", err)
			}
		}
	}
	_, err = io.Copy(io.Discard, stream) // a limit on a tar header boundary reads as a clean end
	return bin, errors.Join(
		failIf(err != nil || stream.N == 0, "archive is unreadable or expands beyond %d bytes", limit),
		failIf(bin == nil || sha256Hex(bin) != p.BinarySHA256, "archive has no multica entry matching the policy digest"))
}

// probe re-hashes, then runs `--version` with an empty environment in a throwaway directory.
func probe(ctx context.Context, cfg Config, staged string, p *Policy) error {
	onDisk, rerr := os.ReadFile(staged)
	home, err := os.MkdirTemp(cfg.StateDir, ".probe-")
	defer os.RemoveAll(home)
	if err = errors.Join(rerr, err); err != nil || sha256Hex(onDisk) != p.BinarySHA256 {
		return failIf(true, "staged binary changed before execution: %v", err)
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.ProbeTimeout)
	defer cancel()
	out := &cappedBuffer{}
	cmd := exec.CommandContext(ctx, staged, "--version")
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.WaitDelay = home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, out, time.Second
	if err := cmd.Run(); err != nil {
		return failIf(true, "version probe failed: %v", err)
	}
	f := strings.Fields(strings.SplitN(string(*out), "\n", 2)[0])
	return failIf(len(f) < 2 || f[0] != "multica" || strings.TrimPrefix(f[1], "v") != strings.TrimPrefix(p.Version, "v"),
		"version probe reported %q, want %s", f, p.Version)
}

type cappedBuffer []byte

func (b *cappedBuffer) Write(data []byte) (int, error) {
	*b = append(*b, data...)
	return len(data), failIf(len(*b) > maxProbeOutput, "version output exceeds %d bytes", maxProbeOutput)
}

// writeFileAtomic returns the destination only once written, and refuses a non-regular destination.
func writeFileAtomic(dir, name string, data []byte, mode os.FileMode) (string, error) {
	dst := filepath.Join(dir, name)
	if fi, err := os.Lstat(dst); err == nil && !fi.Mode().IsRegular() {
		return "", failIf(true, "%s exists and is not a regular file", dst)
	}
	f, err := os.CreateTemp(dir, "."+name+"-")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name()) // a no-op once renamed
	_, err = f.Write(data)
	if err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), dst)
	}
	if err != nil {
		return "", err
	}
	return dst, nil
}

func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	_, next := dec.Token()
	return errors.Join(err, failIf(err == nil && next != io.EOF, "trailing data after the JSON value"))
}

func isHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

func sha256Hex(b []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
