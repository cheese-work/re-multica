//go:build unix

package releasechannel_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/releasechannel"
	"github.com/multica-ai/multica/server/internal/daemon/updatetx"
)

// deadCandidate is a service on which only the candidate fails its health check.
type deadCandidate struct{ live, candidate string }

func (deadCandidate) Preflight(context.Context) error     { return nil }
func (deadCandidate) Drain(context.Context, string) error { return nil }
func (deadCandidate) Stop(context.Context) error          { return nil }
func (deadCandidate) Start(context.Context) error         { return nil }

func (s deadCandidate) Healthy(_ context.Context, id string) (updatetx.Ack, error) {
	data, err := os.ReadFile(s.live)
	if string(data) == s.candidate {
		return updatetx.Ack{}, errors.New("no acknowledgement")
	}
	return updatetx.Ack{AttemptID: id, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}, err
}

// The daemon is stopped while a rollback quarantines the release, so another
// process stalled anywhere in Stage must not delay it.
func TestRollbackCompletesWhileAStageIsStalled(t *testing.T) {
	for _, point := range releasechannel.StallPoints {
		t.Run(point, func(t *testing.T) { rollbackDuringStall(t, point) })
	}
}

func rollbackDuringStall(t *testing.T, point string) {
	cfg, candidate := releasechannel.StalledFixture(t)
	release, result := releasechannel.Stall(t, cfg, point)

	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	if err := os.Mkdir(path("journal"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"candidate": candidate, "config.json": "{}"} {
		if err := os.WriteFile(path(name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	prior, err := os.ReadFile(cfg.LiveExecutable)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(candidate)))
	done := make(chan error, 1)
	go func() {
		done <- updatetx.Run(context.Background(), updatetx.Config{
			Dir: path("journal"), Live: cfg.LiveExecutable, ConfigFile: path("config.json"), Host: "host-a",
			Supervisor: deadCandidate{cfg.LiveExecutable, candidate},
			Approve:    func() error { return nil },
			Alert:      func(context.Context, updatetx.Incident) error { return nil },
			Quarantine: func(sha string) error { return releasechannel.Quarantine(cfg.StateDir, sha) },
		}, updatetx.Attempt{ID: "a1", Staged: path("candidate"), SHA256: digest, From: "1.2.0", To: "1.3.0"})
	}()
	select {
	case err := <-done:
		if !errors.Is(err, updatetx.ErrRolledBack) {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		release()
		<-done
		t.Fatal("rollback waited for the stalled Stage")
	}
	if got, err := os.ReadFile(cfg.LiveExecutable); err != nil || string(got) != string(prior) {
		t.Fatalf("live = %q, %v", got, err)
	}
	release()
	// The stalled Stage sees the quarantine before it returns.
	if err := <-result; !errors.Is(err, releasechannel.ErrRejected) {
		t.Fatalf("stalled Stage = %v", err)
	}
}
