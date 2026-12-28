//go:build unix

// Package updatetx installs a staged daemon release and puts the previous one
// back when the install fails or is interrupted. It runs in a helper process
// outside the daemon's service group. Nothing calls Install yet.
package updatetx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

var (
	ErrBusy    = errors.New("update: another process owns this installation")
	ErrBlocked = errors.New("update: recovery failed, starts stay blocked")
)

const (
	phaseSwap      = "swap"     // the live path holds the prior or the candidate, never launched
	phaseTrial     = "trial"    // the candidate was granted its single start
	phaseRestore   = "restore"  // putting the prior pair back
	phaseBaseline  = "baseline" // the prior was granted its single start
	phaseCommitted = "committed"
	phaseBlocked   = "blocked"
	phaseUntouched = "untouched" // the binary was never replaced: the prior may start

	journalFile, grantFile, configCopy = "journal.json", "grant", "config.prev"
)

type journal struct {
	ID, Phase, PriorSHA, SHA, From, To, Reason string
	Quarantine                                 bool
	Warning                                    string // raw quarantine error; the alert only names it
	Alerted                                    bool   // the blocked incident is recorded
}

var crashPoint = func(string) {} // tests kill the process here

// journalDir is the private directory that holds the journal, grant and lock.
type journalDir string

func (d journalDir) path(name string) string { return filepath.Join(string(d), name) }

// locked makes one process the owner of the installation for the whole attempt.
func (d journalDir) locked(fn func() error) error { return d.lockedOn("lock", fn) }

// HelperLock runs fn as the only update helper of the journal directory, from
// staging to the end of the install. It never waits: a second caller gets ErrBusy.
func HelperLock(dir string, fn func() error) error {
	return journalDir(dir).lockedOn("helper.lock", fn)
}

func (d journalDir) lockedOn(name string, fn func() error) error {
	if info, err := os.Lstat(string(d)); err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("update: journal directory must be a private directory: %w", err)
	}
	f, err := os.OpenFile(d.path(name), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.Join(ErrBusy, err)
	}
	return fn()
}

// Guard runs before every exec of the live executable, including at boot. An
// unfinished attempt allows exactly one start of exactly the granted image.
func Guard(dir, live string) error {
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return fmt.Errorf("%w: no journal directory: %v", ErrBlocked, err)
	}
	_ = mark(dir, live) // Run repeats this and does fail
	cfg := journalDir(dir)
	j, err := cfg.load()
	if err != nil || j == nil || j.Phase == phaseCommitted {
		return err
	}
	if j.Phase == phaseUntouched {
		if got, err := hashFile(live); err != nil || got != j.PriorSHA {
			return fmt.Errorf("%w: live executable is not the prior image: %w", ErrBlocked, err)
		}
		return nil
	}
	if j.Phase != phaseTrial && j.Phase != phaseBaseline {
		return fmt.Errorf("%w: no start allowed in phase %s", ErrBlocked, j.Phase)
	}
	want, err := os.ReadFile(cfg.path(grantFile))
	if err == nil {
		err = os.Remove(cfg.path(grantFile)) // only one caller can consume it
	}
	if err = errors.Join(err, syncDir(dir)); err != nil {
		return fmt.Errorf("%w: no start granted: %w", ErrBlocked, err)
	}
	if got, err := hashFile(live); err != nil || got != string(want) {
		return fmt.Errorf("%w: live executable is not the granted image: %w", ErrBlocked, err)
	}
	return nil
}

// load returns nil, nil when no attempt is open. A journal it cannot read blocks starts.
func (d journalDir) load() (*journal, error) {
	data, err := os.ReadFile(d.path(journalFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var j journal
	if err == nil {
		err = json.Unmarshal(data, &j)
	}
	switch j.Phase {
	case phaseSwap, phaseTrial, phaseRestore, phaseBaseline, phaseCommitted, phaseBlocked, phaseUntouched:
		if err == nil {
			return &j, nil
		}
	}
	return nil, fmt.Errorf("%w: unreadable journal: %w", ErrBlocked, err)
}

func (d journalDir) save(j *journal, phase string) error {
	j.Phase = phase
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	err = writeDurable(d.path(journalFile), data, 0o600)
	crashPoint(phase + " saved")
	return err
}

func (d journalDir) clear() error {
	err := os.Remove(d.path(journalFile))
	if gerr := os.Remove(d.path(grantFile)); !errors.Is(gerr, fs.ErrNotExist) {
		err = errors.Join(err, gerr)
	}
	return errors.Join(err, syncDir(string(d)))
}
