//go:build unix

package updatetx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// hostGoingDown is a unit on which the candidate never acknowledges and, until
// the host is back, neither does the prior daemon: the helper is told to stop
// while it waits. Every start goes through the launch guard.
type hostGoingDown struct {
	dir, live, prior string
	stop             context.CancelFunc
	consume, back    bool
	running          bool
}

func (h *hostGoingDown) Preflight(context.Context) error { return nil }
func (h *hostGoingDown) Stop(context.Context) error      { h.running = false; return nil }

func (h *hostGoingDown) Start(context.Context) error {
	data, err := os.ReadFile(h.live)
	if err != nil {
		return err
	}
	old := string(data) == h.prior
	if old && !h.back && !h.consume { // the start job is refused or killed
		h.stop()
		return errors.New("start failed")
	}
	if err := Guard(h.dir, h.live); err != nil {
		return err
	}
	h.running = true
	return nil
}

func (h *hostGoingDown) Healthy(_ context.Context, id string) (Ack, error) {
	data, err := os.ReadFile(h.live)
	if string(data) != h.prior || !h.back || !h.running {
		if string(data) == h.prior {
			h.stop()
		}
		return Ack{}, errors.New("no acknowledgement")
	}
	sha, err := hashFile(h.live)
	return Ack{id, sha}, err
}

// An interrupted rollback must leave an attempt that the next boot and recover
// can finish, whether or not the prior daemon had used up its start.
func TestInterruptedRollbackIsNotBlocked(t *testing.T) {
	for name, consume := range map[string]bool{"start refused": false, "start consumed": true} {
		for _, during := range []string{"run", "recover"} {
			t.Run(name+" during "+during, func(t *testing.T) {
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
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				h := &hostGoingDown{dir: path("journal"), live: path("live"), prior: "old", stop: cancel, consume: consume}
				var incidents []Incident
				cfg := Config{
					Dir: h.dir, Live: h.live, ConfigFile: path("config"), Supervisor: h,
					Approve:    func() error { return nil },
					Alert:      func(_ context.Context, in Incident) error { incidents = append(incidents, in); return nil },
					Quarantine: func(string) error { return nil },
				}
				attempt := Attempt{ID: "a1", Staged: path("staged"), SHA256: sha}
				if during == "run" {
					err = Run(ctx, cfg, attempt)
				} else { // a killed helper left the trial for recover to roll back
					prior, _ := hashFile(h.live)
					if err := errors.Join(copyDurable(h.live, h.live+".prev"), copyDurable(cfg.ConfigFile, cfg.dir().path(configCopy)),
						cfg.dir().save(&journal{ID: "a1", PriorSHA: prior, SHA: sha}, phaseTrial)); err != nil {
						t.Fatal(err)
					}
					err = Recover(ctx, cfg)
				}
				if !errors.Is(err, ErrPending) || errors.Is(err, ErrBlocked) || len(incidents) != 0 {
					t.Fatalf("interrupted = %v, incidents %+v", err, incidents)
				}
				h.back, h.running = true, false
				if err := Guard(h.dir, h.live); err != nil {
					t.Fatalf("start after boot: %v", err)
				}
				h.running = true
				if err := Recover(context.Background(), cfg); !errors.Is(err, ErrRolledBack) || !h.running {
					t.Fatalf("Recover = %v, running %v", err, h.running)
				}
			})
		}
	}
}

// A stop of the helper signals its process group; a systemctl in flight must finish.
func TestSystemctlRunsOutsideTheHelpersProcessGroup(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\ncut -d' ' -f5 /proc/$$/stat 2>/dev/null || ps -o pgid= $$\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := systemctl(context.Background(), "start", "x")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got == "" || got == strconv.Itoa(syscall.Getpgrp()) {
		t.Fatalf("systemctl ran in process group %q", got)
	}
}

func TestDocumentedHelperUnitsSignalOnlyTheHelper(t *testing.T) {
	doc, err := os.ReadFile("OPERATIONS.md")
	if err != nil {
		t.Fatal(err)
	}
	units := regexp.MustCompile("(?s)`multica-update[\\w-]*\\.service`:\n\n +```ini\n(.*?)```").FindAllStringSubmatch(string(doc), -1)
	if len(units) != 2 {
		t.Fatalf("helper units = %d", len(units))
	}
	for _, unit := range units {
		if !strings.Contains(unit[1], "KillMode=mixed") {
			t.Errorf("unit without KillMode=mixed:\n%s", unit[1])
		}
	}
}
