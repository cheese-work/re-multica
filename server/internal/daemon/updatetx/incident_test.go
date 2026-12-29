//go:build unix

package updatetx

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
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

func (ackingSupervisor) Drain(context.Context, string) error { return nil }
func (ackingSupervisor) Stop(context.Context) error          { return nil }
func (ackingSupervisor) Start(context.Context) error         { return nil }
func (s ackingSupervisor) Healthy(ctx context.Context, _ string) (Ack, error) {
	return s.ack, ctx.Err()
}

func TestCollectorErrorsArePrinted(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = stderr }()
	Config{Alert: func(context.Context, Incident) error { return errors.New("collector says 503") }}.send(context.Background(), Incident{})
	w.Close()
	if out, _ := io.ReadAll(r); !strings.Contains(string(out), "collector says 503") {
		t.Fatalf("stderr = %q", out)
	}
}

// A journal that stays behind is a fault, not a busy daemon.
func TestRunDoesNotHideAFailedJournalClear(t *testing.T) {
	root := t.TempDir()
	path := func(p string) string { return filepath.Join(root, p) }
	if err := os.Mkdir(path("journal"), 0o700); err != nil {
		t.Fatal(err)
	}
	for file, body := range map[string]string{"live": "old", "staged": "new", "config": "{}"} {
		if err := os.WriteFile(path(file), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sha, err := hashFile(path("staged"))
	if err != nil {
		t.Fatal(err)
	}
	busy := &busyOnSecondLook{journal: path("journal")}
	t.Cleanup(func() { os.Chmod(busy.journal, 0o700) })
	err = Run(context.Background(), Config{Dir: busy.journal, Live: path("live"), ConfigFile: path("config"), Supervisor: busy,
		Approve:    func() error { return nil },
		Alert:      func(context.Context, Incident) error { return nil },
		Quarantine: func(string) error { return nil }},
		Attempt{ID: "a1", Staged: path("staged"), SHA256: sha})
	if busy.looks != 1 || err == nil || errors.Is(err, ErrNotIdle) {
		t.Fatalf("Run = %v", err)
	}
}

type busyOnSecondLook struct {
	ackingSupervisor
	journal string
	looks   int
}

func (b *busyOnSecondLook) Drain(context.Context, string) error {
	b.looks++
	if err := os.Chmod(b.journal, 0o500); err != nil { // the journal cannot be removed
		return err
	}
	return ErrNotIdle
}
