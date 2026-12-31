//go:build unix

package updatetx

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Supervisor controls the one service that runs the live executable.
type Supervisor interface {
	// Preflight fails, before anything changes, on an installation that cannot be
	// updated safely or a daemon that could not acknowledge the result.
	Preflight(ctx context.Context) error
	// Drain waits for the supervised daemon to approve stopping this attempt.
	Drain(ctx context.Context, attemptID string) error
	// Stop returns only once no process of the service is left.
	Stop(context.Context) error
	// Start launches the service, which must pass Guard before it runs the live executable.
	Start(context.Context) error
	// Healthy waits for the running daemon to acknowledge the attempt.
	Healthy(ctx context.Context, attemptID string) (Ack, error)
}

// Ack is what the running daemon proved: which attempt it answered and which image it runs.
type Ack struct {
	AttemptID string `json:"attempt_id"`
	SHA256    string `json:"sha256"`
}

// Incident is the Ops alert. The collector deduplicates it by ID and Result.
type Incident struct{ ID, Host, From, To, Reason, Result, NextAction string }

type Config struct {
	Dir        string // private journal directory, outside the live executable's directory
	Live       string // executable the service runs
	ConfigFile string // daemon config restored with the executable
	Host       string // alias used in alerts
	Supervisor Supervisor
	Approve    func() error                          // rechecks policy, freeze and pin after the stop
	Alert      func(context.Context, Incident) error // nil error means the collector acknowledged it
	Quarantine func(sha256 string) error

	StopTimeout, StartTimeout, HealthTimeout time.Duration // each defaults to 30s
}

// Attempt names a verified staged binary on the live executable's filesystem.
type Attempt struct{ ID, Staged, SHA256, From, To string }

func (cfg Config) dir() journalDir { return journalDir(cfg.Dir) }

func (cfg Config) owned(fn func() error) error {
	if cfg.Supervisor == nil || cfg.Approve == nil || cfg.Alert == nil || cfg.Quarantine == nil {
		return errors.New("update: supervisor, approval, alert and quarantine are required")
	}
	return cfg.dir().locked(fn)
}

var (
	ErrPending    = errors.New("update: an earlier attempt still needs recovery")
	ErrRolledBack = errors.New("update: previous installation restored")
	ErrNotIdle    = errors.New("update: the daemon is not idle")
)

// Run stops the drained service, swaps in the candidate and starts it once.
// Any failure, including cancellation, restores the previous installation. A
// cancelled attempt says nothing about the release, so it is not quarantined.
func Run(ctx context.Context, cfg Config, a Attempt) error {
	return cfg.owned(func() error {
		if _, err := os.Lstat(cfg.dir().path(journalFile)); !errors.Is(err, fs.ErrNotExist) {
			return errors.Join(ErrPending, err)
		}
		err := mark(cfg.Dir, cfg.Live) // alone, so that ErrNotIdle never covers a fault
		if err == nil {
			err = cfg.Supervisor.Preflight(ctx)
		}
		if err != nil {
			return fmt.Errorf("update: installation not ready: %w", err)
		}
		prior, err := hashFile(cfg.Live)
		if err != nil {
			return err
		}
		if got, err := hashFile(a.Staged); err != nil || got != a.SHA256 || got == prior || a.ID == "" || a.ID != filepath.Base(a.ID) {
			return fmt.Errorf("update: staged binary does not match the attempt: %w", err)
		}
		// Both backups are durable before the journal says they exist.
		if err := copyDurable(cfg.Live, cfg.Live+".prev"); err != nil {
			return err
		}
		if err := copyDurable(cfg.ConfigFile, cfg.dir().path(configCopy)); err != nil {
			return err
		}
		j := &journal{ID: a.ID, PriorSHA: prior, SHA: a.SHA256, From: a.From, To: a.To}
		if err := cfg.dir().save(j, phaseSwap); err != nil {
			return err
		}
		// The journal holds claims until the transaction ends. The daemon waits
		// for work admitted before the journal and decides when it is safe to stop.
		if err := cfg.Supervisor.Drain(ctx, a.ID); err != nil {
			if cerr := cfg.dir().clear(); cerr != nil { // then this is not merely a busy daemon
				return fmt.Errorf("update: journal not cleared after %v: %w", err, cerr)
			}
			return fmt.Errorf("update: installation not ready: %w", err)
		}
		if err := cfg.stop(ctx); err != nil {
			return cfg.restore(ctx, j, "stop failed")
		}
		crashPoint("stopped")
		if err := cfg.Approve(); err != nil {
			return cfg.restore(ctx, j, "approval withdrawn")
		}
		if err := renameDurable(a.Staged, cfg.Live); err != nil {
			return cfg.restore(ctx, j, "swap failed")
		}
		crashPoint("swapped")
		if err := cfg.launch(ctx, j, phaseTrial, a.SHA256); err != nil {
			if ctx.Err() != nil || stopped(ctx) {
				return cfg.restore(ctx, j, "install interrupted")
			}
			j.Quarantine = true
			return cfg.restore(ctx, j, "new daemon failed its health check")
		}
		if err := cfg.dir().save(j, phaseCommitted); err != nil {
			return cfg.restore(ctx, j, "commit failed")
		}
		return cfg.dir().clear()
	})
}

// Recover finishes an interrupted attempt and resends unacknowledged alerts.
// The helper calls it on every start, before anything else. Cancellation does not
// stop it, because each of its steps has its own timeout; it only keeps a failure
// from being final.
func Recover(ctx context.Context, cfg Config) error {
	live := context.WithoutCancel(ctx) // for every step; ctx still tells of a stop
	return cfg.owned(func() error {
		defer cfg.flush(live)
		j, err := cfg.dir().load()
		if j == nil {
			return err
		}
		switch j.Phase {
		case phaseCommitted: // work may have started on it: never roll back
			return cfg.dir().clear()
		case phaseBlocked:
			if !j.Alerted { // the helper died before the incident was recorded
				return cfg.block(live, j)
			}
			return ErrBlocked
		case phaseBaseline:
			// Never replay a consumed start: only verify what runs.
			if os.Remove(cfg.dir().path(grantFile)) == nil {
				break // unused, so restoring again is safe
			}
			if err := cfg.verify(live, j, j.PriorSHA); err != nil {
				return cfg.unproven(ctx, j, err)
			}
			return cfg.restored(live, j)
		case phaseSwap, phaseUntouched:
			if got, err := hashFile(cfg.Live); err == nil && got == j.PriorSHA {
				return cfg.resume(live, j)
			}
		case phaseTrial:
			j.Quarantine = true
		}
		return cfg.restore(ctx, j, cmp.Or(j.Reason, "install interrupted"))
	})
}

// resume ends an attempt that never replaced the binary. The daemon may still be
// running work, so it is started, which leaves an active service alone.
func (cfg Config) resume(ctx context.Context, j *journal) error {
	ctx = context.WithoutCancel(ctx)
	j.Reason = cmp.Or(j.Reason, "install interrupted")
	if err := cfg.dir().save(j, phaseUntouched); err != nil {
		return errors.Join(ErrBlocked, err)
	}
	start, cancel := context.WithTimeout(ctx, cmp.Or(cfg.StartTimeout, 30*time.Second))
	defer cancel()
	if err := cfg.Supervisor.Start(start); err != nil {
		cfg.alert(ctx, j, "blocked")
		return errors.Join(ErrBlocked, err)
	}
	return cfg.restored(ctx, j)
}

func (cfg Config) restore(parent context.Context, j *journal, reason string) error {
	ctx := context.WithoutCancel(parent) // a cancelled install still has to recover
	j.Reason = reason
	if err := cfg.dir().save(j, phaseRestore); err != nil {
		return errors.Join(ErrBlocked, err)
	}
	// Each failure below leaves the restore phase in place for the next Recover.
	err := os.Remove(cfg.dir().path(grantFile))
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err == nil {
		err = cfg.stop(ctx)
	}
	// After the stop, and never a gate: the prior binary comes back either way.
	if j.Quarantine {
		j.Warning = ""
		if qerr := cfg.Quarantine(j.SHA); qerr != nil {
			j.Warning = qerr.Error()
			fmt.Fprintf(os.Stderr, "multica update: quarantine failed: %v\n", qerr)
		}
	}
	if got, herr := hashFile(cfg.Live); err == nil && (herr != nil || got != j.PriorSHA) {
		if got, err = hashFile(cfg.Live + ".prev"); err == nil && got != j.PriorSHA {
			err = errors.New("update: backup does not match the prior binary")
		}
		if err == nil { // copy, so .prev survives another interruption
			err = copyDurable(cfg.Live+".prev", cfg.Live)
		}
	}
	crashPoint("binary restored")
	if err == nil {
		err = cfg.restoreConfig()
	}
	if err != nil {
		cfg.alert(ctx, j, "blocked")
		return errors.Join(ErrBlocked, err)
	}
	if err := cfg.launch(ctx, j, phaseBaseline, j.PriorSHA); err != nil {
		return cfg.unproven(parent, j, err)
	}
	return cfg.restored(ctx, j)
}

// unproven handles a prior daemon that did not acknowledge. A helper told to stop
// cannot tell a broken install from a host going down, so it grants the start of
// the prior binary again and leaves the baseline phase for the next Recover.
func (cfg Config) unproven(ctx context.Context, j *journal, cause error) error {
	if stopped(ctx) {
		return errors.Join(ErrPending, cause, writeDurable(cfg.dir().path(grantFile), []byte(j.PriorSHA), 0o600))
	}
	return errors.Join(cfg.block(context.WithoutCancel(ctx), j), cause)
}

// stopGrace is how long a failed start waits for the stop signal that caused it.
const stopGrace = 2 * time.Second

// stopped reports whether the helper was told to stop. A shutdown can fail a
// start job before its signal reaches the helper, so it waits briefly first.
func stopped(ctx context.Context) bool {
	select {
	case <-ctx.Done():
	case <-time.After(stopGrace):
	}
	return errors.Is(ctx.Err(), context.Canceled)
}

func (cfg Config) launch(ctx context.Context, j *journal, phase, sha string) error {
	// The grant lands first: under a trial or baseline journal, a missing grant
	// therefore always means the start was consumed.
	if err := writeDurable(cfg.dir().path(grantFile), []byte(sha), 0o600); err != nil {
		return err
	}
	crashPoint(phase + " granted")
	if err := cfg.dir().save(j, phase); err != nil {
		return err
	}
	start, cancel := context.WithTimeout(ctx, cmp.Or(cfg.StartTimeout, 30*time.Second))
	defer cancel()
	if err := cfg.Supervisor.Start(start); err != nil {
		return err
	}
	crashPoint(phase + " started")
	return cfg.verify(ctx, j, sha)
}

func (cfg Config) verify(ctx context.Context, j *journal, sha string) error {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(cfg.HealthTimeout, 30*time.Second))
	defer cancel()
	ack, err := cfg.Supervisor.Healthy(ctx, j.ID)
	if err == nil && ack != (Ack{j.ID, sha}) {
		err = errors.New("update: stale or foreign acknowledgement")
	}
	return errors.Join(err, ctx.Err())
}

func (cfg Config) stop(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(cfg.StopTimeout, 30*time.Second))
	defer cancel()
	return cfg.Supervisor.Stop(ctx)
}

func (cfg Config) restored(ctx context.Context, j *journal) error {
	cfg.alert(ctx, j, "rolled_back")
	return errors.Join(ErrRolledBack, cfg.dir().clear())
}

func (cfg Config) block(ctx context.Context, j *journal) error {
	err := cfg.dir().save(j, phaseBlocked)
	if cfg.alert(ctx, j, "blocked") {
		j.Alerted = true
		err = errors.Join(err, cfg.dir().save(j, phaseBlocked))
	}
	return errors.Join(ErrBlocked, err)
}

// alert keeps one incident per attempt and result in the outbox until the collector takes it.
// It reports whether the incident was recorded.
func (cfg Config) alert(ctx context.Context, j *journal, result string) bool {
	next := "check why the release failed before approving another"
	if result == "blocked" {
		next = "restore the daemon by hand, then remove the update journal"
	}
	reason := j.Reason
	if j.Warning != "" {
		reason += "; quarantine failed" // the raw error holds local paths
	}
	in := Incident{j.ID, cfg.Host, j.From, j.To, reason, result, next}
	data, _ := json.Marshal(in)
	fmt.Fprintf(os.Stderr, "multica update incident: %s\n", data)
	err := writeDurable(cfg.dir().path("incident-"+j.ID+"-"+result+".json"), data, 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "multica update incident not saved: %v\n", err)
		return cfg.send(ctx, in) // no outbox entry to retry from
	}
	cfg.flush(ctx)
	return true
}

func (cfg Config) flush(ctx context.Context) {
	pending, _ := filepath.Glob(cfg.dir().path("incident-*.json"))
	for _, name := range pending {
		var in Incident
		data, err := os.ReadFile(name)
		if err != nil || json.Unmarshal(data, &in) != nil {
			continue
		}
		if cfg.send(ctx, in) {
			os.Remove(name)
		}
	}
}

// send reports whether the collector acknowledged the incident.
func (cfg Config) send(ctx context.Context, in Incident) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := cfg.Alert(ctx, in)
	if err != nil {
		fmt.Fprintf(os.Stderr, "multica update incident not acknowledged: %v\n", err)
	}
	return err == nil
}

// restoreConfig puts the old config back but keeps a token refreshed since then.
func (cfg Config) restoreConfig() error {
	old, err := os.ReadFile(cfg.dir().path(configCopy))
	if err != nil {
		return err
	}
	var was, now map[string]json.RawMessage
	current, _ := os.ReadFile(cfg.ConfigFile)
	if json.Unmarshal(old, &was) == nil && json.Unmarshal(current, &now) == nil && was != nil && now["token"] != nil {
		was["token"] = now["token"]
		if old, err = json.MarshalIndent(was, "", "  "); err != nil {
			return err
		}
	}
	return writeDurable(cfg.ConfigFile, old, 0o600)
}
