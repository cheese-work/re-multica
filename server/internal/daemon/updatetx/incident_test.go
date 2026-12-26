//go:build unix

package updatetx

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/selfexec"
)

// One attempt can raise two results, and neither may overwrite the other.
func TestOutboxKeepsOneIncidentPerResult(t *testing.T) {
	s, _ := newInstall(t, newImage)
	cfg, j := s.config(), &journal{ID: "a1"}
	s.write(t, "collector-down", "")
	cfg.alert(context.Background(), j, "blocked")
	cfg.alert(context.Background(), j, "rolled_back")
	if err := os.Remove(s.file("collector-down")); err != nil {
		t.Fatal(err)
	}
	cfg.flush(context.Background())
	got := s.read("alerts")
	if !strings.Contains(got, "a1 blocked") || !strings.Contains(got, "a1 rolled_back") {
		t.Fatalf("alerts = %q", got)
	}
}

func TestGuardRefusesAnotherImageOnAnUntouchedAttempt(t *testing.T) {
	s, _ := newInstall(t, newImage)
	prior, err := hashFile(s.file("bin/multica"))
	if err != nil {
		t.Fatal(err)
	}
	if err := journalDir(s.file("state")).save(&journal{ID: "a1", PriorSHA: prior}, phaseUntouched); err != nil {
		t.Fatal(err)
	}
	if err := Guard(s.file("state"), s.file("bin/multica")); err != nil {
		t.Fatalf("prior image: %v", err)
	}
	s.write(t, "bin/multica", newImage)
	if err := Guard(s.file("state"), s.file("bin/multica")); !errors.Is(err, ErrBlocked) {
		t.Fatalf("another image: %v", err)
	}
}

// os.Executable alone fails in launch environments that omit its metadata.
func TestSelfIsResolvedWithTheFallback(t *testing.T) {
	if reflect.ValueOf(resolveSelf).Pointer() != reflect.ValueOf(selfexec.Resolve).Pointer() {
		t.Fatal("resolveSelf is not selfexec.Resolve")
	}
}

// A stop signal during recovery must not turn a healthy baseline into a block.
func TestRecoverIgnoresCancellation(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := journalDir(dir).save(&journal{ID: "a1", PriorSHA: "prior", SHA: "next"}, phaseBaseline); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := Recover(ctx, Config{
		Dir: dir, Supervisor: ackingSupervisor{Ack{"a1", "prior"}},
		Approve:    func() error { return nil },
		Alert:      func(context.Context, Incident) error { return nil },
		Quarantine: func(string) error { return nil },
	})
	if !errors.Is(err, ErrRolledBack) {
		t.Fatalf("Recover = %v", err)
	}
}

type ackingSupervisor struct{ ack Ack }

func (ackingSupervisor) Preflight(context.Context) error { return nil }
func (ackingSupervisor) Stop(context.Context) error      { return nil }
func (ackingSupervisor) Start(context.Context) error     { return nil }
func (s ackingSupervisor) Healthy(ctx context.Context, _ string) (Ack, error) {
	return s.ack, ctx.Err()
}
