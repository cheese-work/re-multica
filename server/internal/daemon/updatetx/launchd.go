//go:build unix

package updatetx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Launchd supervises a managed daemon that runs as a LaunchAgent of this user.
// launchd has no hook before a start, so the job runs the guard, which then
// becomes the daemon. All paths are absolute and Live is not a symlink.
type Launchd struct {
	Label, Plist  string // the job and the file it is loaded from
	Health        string // the daemon's /health URL
	Journal, Live string
	ControlDir    string
	Guard         string // if set, the only executable the job may guard with
}

var (
	// launchdVerified stays false until a macOS host has run this adapter, so
	// that no installation can be activated on it before then.
	launchdVerified = false
	launchctl       = func(ctx context.Context, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "launchctl", args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // a stop of the helper must not kill it
		return cmd.CombinedOutput()
	}
	plutil = func(ctx context.Context, path string) ([]byte, error) {
		return exec.CommandContext(ctx, "plutil", "-convert", "json", "-o", "-", path).Output()
	}
	groupAlive = func(pgid int) bool { return !errors.Is(syscall.Kill(-pgid, 0), syscall.ESRCH) }
)

// groupFile, in the journal directory, holds the process groups a stop has yet
// to see empty. launchd forgets an unloaded job, so a retry could not ask it.
const groupFile = "launchd.groups"

func (l Launchd) domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }
func (l Launchd) target() string { return l.domain() + "/" + l.Label }

// job reads what launchd has loaded. pid is 0 while no process runs.
func (l Launchd) job(ctx context.Context) (path string, pid int, loaded bool, err error) {
	out, err := launchctl(ctx, "print", l.target())
	if err != nil {
		if strings.Contains(string(out), "Could not find service") {
			return "", 0, false, nil
		}
		return "", 0, false, fmt.Errorf("update: launchctl print %s: %w: %s", l.Label, err, strings.TrimSpace(string(out)))
	}
	for _, line := range strings.Split(string(out), "\n") {
		switch key, value, _ := strings.Cut(strings.TrimSpace(line), " = "); {
		case key == "path" && path == "":
			path = value
		case key == "pid" && pid == 0:
			pid, _ = strconv.Atoi(value)
		}
	}
	return path, pid, true, nil
}

// Preflight refuses every installation until the adapter is verified, then one
// the transaction cannot keep safe.
func (l Launchd) Preflight(ctx context.Context) error {
	if !launchdVerified {
		return errors.New("update: launchd is not supported yet: no macOS host has verified it")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	live, err := checkPaths(l.Live, l.Journal)
	if err != nil {
		return err
	}
	data, err := plutil(ctx, l.Plist)
	var plist struct {
		Label, Program       string
		ProgramArguments     []string
		EnvironmentVariables map[string]string
		AbandonProcessGroup  bool
	}
	if err == nil {
		err = json.Unmarshal(data, &plist)
	}
	if err != nil {
		return fmt.Errorf("update: cannot read %s: %w", l.Plist, err)
	}
	args := plist.ProgramArguments
	want := []string{"daemon", "update-guard", "--journal", l.Journal, "--live", l.Live, "--", l.Live, "daemon", "start", "--foreground"}
	if plist.Label != l.Label || plist.Program != "" || len(args) <= len(want) || !slices.Equal(args[1:len(want)+1], want) {
		return fmt.Errorf("update: %s does not start %s through the launch guard", l.Plist, l.Live)
	}
	info, err := os.Stat(args[0]) // a pinned copy: a candidate cannot vouch for itself
	pinned, perr := os.Stat(l.Guard)
	if err != nil || os.SameFile(info, live) || l.Guard != "" && (perr != nil || !os.SameFile(info, pinned)) {
		return fmt.Errorf("update: %s has no launch guard run by a pinned copy", l.Plist)
	}
	if plist.AbandonProcessGroup || plist.EnvironmentVariables["MULTICA_DAEMON_UPDATE_JOURNAL"] != l.Journal {
		return fmt.Errorf("update: %s must keep its process group and name the journal to the daemon", l.Plist)
	}
	path, pid, loaded, err := l.job(ctx)
	if err != nil {
		return err
	}
	if !loaded || path != l.Plist {
		return fmt.Errorf("update: %s is not loaded from %s", l.Label, l.Plist)
	}
	return checkDaemon(ctx, l.Health, l.Journal, l.Label, pid)
}

func (l Launchd) Drain(ctx context.Context, id string) error {
	_, pid, loaded, err := l.job(ctx)
	if err != nil || !loaded {
		return fmt.Errorf("update: launchd job unavailable: %w", err)
	}
	if err := drainDaemon(ctx, l.Health, strconv.Itoa(pid), id, l.ControlDir); err != nil {
		return err
	}
	_, current, loaded, err := l.job(ctx)
	if err != nil || !loaded || current != pid {
		return fmt.Errorf("update: launchd daemon changed during drain: %w", err)
	}
	return nil
}

// groups returns pid's process group and any an unproven stop left behind, and
// records them all.
func (l Launchd) groups(pid int) ([]int, error) {
	path := journalDir(l.Journal).path(groupFile)
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var groups []int
	for _, field := range strings.Fields(string(data)) {
		pgid, err := strconv.Atoi(field)
		if err != nil || pgid <= 1 {
			return nil, fmt.Errorf("update: unreadable process group record %s", path)
		}
		groups = append(groups, pgid)
	}
	if pid <= 0 || slices.Contains(groups, pid) {
		return groups, nil
	}
	groups = append(groups, pid)
	return groups, writeDurable(path, []byte(strings.Trim(fmt.Sprint(groups), "[]")), 0o600)
}

// Stop unloads the job and returns once its process group, and that of every
// stop before it that failed, is empty. Without cgroups, a child that left the
// group is not seen.
func (l Launchd) Stop(ctx context.Context) error {
	_, pid, loaded, err := l.job(ctx)
	if err != nil {
		return err
	}
	// Recorded before the bootout, which makes launchd forget the job.
	groups, err := l.groups(pid)
	if err != nil {
		return err
	}
	var out []byte
	if loaded {
		out, err = launchctl(ctx, "bootout", l.target()) // the poll decides
	}
	for {
		_, _, loaded, perr := l.job(ctx)
		if perr == nil && !loaded && !slices.ContainsFunc(groups, groupAlive) {
			if err := os.Remove(journalDir(l.Journal).path(groupFile)); !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("update: %s still has processes: %w", l.Label, errors.Join(ctx.Err(), err, perr, errors.New(string(out))))
		case <-time.After(pollEvery):
		}
	}
}

// Start loads the job, which runs it, or starts a loaded one that is not running.
func (l Launchd) Start(ctx context.Context) error {
	_, _, loaded, err := l.job(ctx)
	if err != nil {
		return err
	}
	args := []string{"bootstrap", l.domain(), l.Plist}
	if loaded {
		args = []string{"kickstart", l.target()}
	}
	if out, err := launchctl(ctx, args...); err != nil {
		return fmt.Errorf("update: launchctl %s %s: %w: %s", args[0], l.Label, err, out)
	}
	return nil
}

// Healthy waits for the daemon's acknowledgement of this attempt.
func (l Launchd) Healthy(ctx context.Context, attemptID string) (Ack, error) {
	return awaitAck(ctx, l.Health, attemptID)
}
