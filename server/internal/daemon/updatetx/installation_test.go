//go:build unix

package updatetx

import (
	"context"
	"errors"
	"testing"
)

// A daemon that could never acknowledge must be refused before anything moves,
// or the install rolls back and then blocks on the prior binary.
func TestRunChangesNothingWhenPreflightRefuses(t *testing.T) {
	s, a := newInstall(t, newImage)
	s.notReady = true
	pid := s.pgid()
	if err := Run(context.Background(), s.config(), a); err == nil {
		t.Fatal("installed on a daemon that cannot acknowledge")
	}
	if s.read("bin/multica") != oldImage || s.pgid() != pid || s.read("state/"+journalFile) != "" || s.read("alerts") != "" {
		t.Fatal("a refused install touched the installation")
	}
}

// A task can start between the first check and the journal that stops claiming.
func TestRunStopsNothingWhenATaskArrivedAfterPreflight(t *testing.T) {
	s, a := newInstall(t, newImage)
	cfg, pid := s.config(), s.pgid()
	cfg.Supervisor = lateTask{s, new(int)}
	if err := Run(context.Background(), cfg, a); err == nil {
		t.Fatal("installed over a running task")
	}
	if s.pgid() != pid || s.read("bin/multica") != oldImage || s.read("state/"+journalFile) != "" {
		t.Fatal("the busy daemon was stopped or the attempt left open")
	}
}

type lateTask struct {
	service
	checks *int
}

func (l lateTask) Preflight(context.Context) error {
	if *l.checks++; *l.checks > 1 {
		return errors.New("the daemon is not idle")
	}
	return nil
}

func TestExclusiveSharesTheInstallationLock(t *testing.T) {
	s, _ := newInstall(t, newImage)
	dir, live := s.file("state"), s.file("bin/multica")
	ran := 0
	write := func() error { ran++; return nil }
	if err := Exclusive(live, write); err != nil || ran != 1 {
		t.Fatalf("unmanaged binary: %v", err)
	}
	if err := Guard(dir, live); err != nil { // the unit's first start marks the binary
		t.Fatal(err)
	}
	if err := Exclusive(live, write); err != nil || ran != 2 {
		t.Fatalf("managed, idle: %v", err)
	}
	err := journalDir(dir).locked(func() error { return Exclusive(live, write) })
	if !errors.Is(err, ErrBusy) || ran != 2 {
		t.Fatalf("beside the helper: %v", err)
	}
	if err := journalDir(dir).save(&journal{ID: "a1"}, phaseBlocked); err != nil {
		t.Fatal(err)
	}
	if err := Exclusive(live, write); !errors.Is(err, ErrPending) || ran != 2 {
		t.Fatalf("open attempt: %v", err)
	}
}
