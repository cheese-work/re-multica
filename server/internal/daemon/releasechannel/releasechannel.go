// Package releasechannel reads a signed daemon release policy from a fixed
// HTTPS URL and stages the approved binary in a private directory. It never
// installs, swaps or restarts anything: the live executable is only stat'ed to
// keep the staged copy on the same filesystem. Nothing calls Stage yet, so the
// daemon's behavior is unchanged until an activation layer opts in.
package releasechannel

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

const (
	// SchemaVersion and HelperProtocol are the only policy values this build understands.
	SchemaVersion  = 1
	HelperProtocol = 1

	maxPolicyBytes         = 64 << 10
	DefaultMaxArchiveBytes = 256 << 20
	DefaultProbeTimeout    = 10 * time.Second
	stateFileName          = "channel-state.json"
	binaryName             = "multica"
)

var (
	ErrDisabled = errors.New("release channel: not enabled")
	ErrFrozen   = errors.New("release channel: updates frozen")
	ErrRejected = errors.New("release channel: rejected")
)

// Config is set by the installation administrator. Keys, URLs and pins come
// from private configuration, never from the server or a workspace.
type Config struct {
	Enabled         bool   // opt-in; false stages nothing and fetches nothing
	Frozen          bool   // update freeze; blocks new staging
	PolicyURL       string // fixed HTTPS URL of the signed policy
	PublicKey       ed25519.PublicKey
	ArtifactOrigin  string // https://host[:port] every artifact URL must use
	Channel         string
	VersionPin      string // optional exact version
	CurrentVersion  string
	ServerVersion   string
	StateDir        string // private directory for state and staged binaries
	LiveExecutable  string // the installed binary; read-only here
	GOOS, GOARCH    string // default runtime.GOOS / runtime.GOARCH
	Transport       http.RoundTripper
	MaxArchiveBytes int64
	ProbeTimeout    time.Duration
	Now             func() time.Time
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

// State persists across staging attempts and rollbacks.
type State struct {
	Generation    uint64   `json:"generation"`
	PayloadSHA256 string   `json:"payload_sha256"`
	Quarantined   []string `json:"quarantined,omitempty"` // binary SHA-256 digests
}

// Staged describes a verified binary waiting in StateDir.
type Staged struct {
	Path         string
	Version      string
	BinarySHA256 string
	Generation   uint64
}

var errRedirect = errors.New("redirects are not followed")

func rejectf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRejected, fmt.Sprintf(format, args...))
}

// errNotImplemented marks the red stub that the tests are written against.
var errNotImplemented = errors.New("release channel: not implemented")

// Stage is a stub: it neither verifies nor stages anything yet.
func Stage(ctx context.Context, cfg Config) (*Staged, error) { return nil, errNotImplemented }

func checkConfig(cfg *Config) error { return errNotImplemented }

func probe(ctx context.Context, cfg Config, staged string, p *Policy) error { return errNotImplemented }

func loadState(dir string) (State, error) { return State{}, errNotImplemented }

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func mustJSON(v any) []byte {
	data, _ := json.Marshal(v)
	return data
}

var _ = ed25519.PublicKeySize
