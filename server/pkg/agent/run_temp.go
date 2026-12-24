package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	runTempMinAge = 24 * time.Hour // unchanged for this long before a sweep
	// Daemon start used to remove ZCode and Antigravity folders at once. Those
	// made then have no PID, so their daemon may still be draining.
	runTempOldCredentialTTL = 7 * 24 * time.Hour
)

var runTempProcessStart = time.Now()

// runTempCredentials matches folders whose files hold credentials in the clear.
// They go as soon as their daemon does: a sweep only runs at daemon start or on
// request, so one that waited 24 hours could stay for weeks.
//
// A dead daemon does not prove that its agents are gone. On Linux and macOS they
// run in their own process groups and outlive a SIGKILL until the next start of
// the same daemon stops them. A sweep before that, by another daemon or by
// `multica daemon gc`, can take the files of such an agent. That is accepted: the
// daemon that would receive its result is gone. Waiting would not protect it
// either, because the files are written once, before the agent starts.
var runTempCredentials = regexp.MustCompile(`^multica-(?:mcp|pi-mcp|zcode-providers|agy-mcp)-p\d+-`)

// runTempName matches exactly the names RunTempPattern produces, plus the
// ones older daemons made without the owner's PID. The temp dir is shared, so
// a looser match could take another program's files.
var runTempName = regexp.MustCompile(`^multica-(?:` +
	`(?:mcp|pi-mcp|omp-skills|copilot-usage|probe|zcode-providers|agy-mcp|lark-ca|daemon-lark-ca|(?:claude|codex)-w(?:arm)?|` +
	`[a-z]+-discovery(?:-state)?|repair-check|repair-index)-(?:p(\d+)-)?\d+` +
	`|agy-log-(?:p(\d+)-)?\d+\.log` +
	`|droid-system-(?:p(\d+)-)?\d+\.md)$`)

// RunTempPattern returns the os.MkdirTemp or os.CreateTemp pattern for an entry
// this process removes itself. Its PID lets SweepRunTemp tell a leftover from an
// entry in use. A new prefix must be added to runTempName too.
func RunTempPattern(prefix, suffix string) string {
	return fmt.Sprintf("%sp%d-*%s", prefix, os.Getpid(), suffix)
}

// RunTempLeftover is a temp folder or file whose daemon is gone.
type RunTempLeftover struct {
	Path  string
	Bytes int64
	Age   time.Duration // since the last change to anything in it
}

// RunTempSweep configures SweepRunTemp.
type RunTempSweep struct {
	// DryRun lists leftovers without removing them.
	DryRun bool
	// Startup says that this process has not started a run yet. An entry with
	// its PID is then from an earlier one: a daemon that replaced itself in
	// place, or one in a restarted container, keeps the PID.
	Startup bool
	// LegacyTTL is the age at which entries without a PID go. 0 keeps them,
	// except for runTempOldCredentialTTL.
	LegacyTTL time.Duration
}

// SweepRunTemp removes what killed daemons left in the system temp dir. An
// entry goes only if a daemon of this user made it, that daemon is gone, and
// nothing in it changed for runTempMinAge; credentials do not wait. Age alone is
// not enough: other daemons, such as a draining predecessor, can still have runs.
// legacyKept counts entries kept for want of a PID.
func SweepRunTemp(opts RunTempSweep) (leftovers []RunTempLeftover, legacyKept int) {
	base := os.TempDir()
	entries, _ := os.ReadDir(base)
	for _, entry := range entries {
		match := runTempName.FindStringSubmatch(entry.Name())
		// Type does not follow links, so a planted symlink is neither.
		if match == nil || (!entry.IsDir() && !entry.Type().IsRegular()) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !ownedByThisUser(info) {
			continue
		}
		path, owner := filepath.Join(base, entry.Name()), match[1]+match[2]+match[3]
		size, newest, err := measureRunTemp(path)
		age, minAge, legacyTTL := time.Since(newest), runTempMinAge, opts.LegacyTTL
		if runTempCredentials.MatchString(entry.Name()) {
			minAge = 0
			if owner == strconv.Itoa(os.Getpid()) {
				minAge = time.Since(runTempProcessStart) // never what this process made
			}
		}
		if err != nil || age <= minAge || (owner != "" && runTempOwnerAlive(owner, opts.Startup)) {
			continue
		}
		if legacyTTL <= 0 && (strings.HasPrefix(entry.Name(), zcodeProvidersTempPrefix) || strings.HasPrefix(entry.Name(), antigravityMcpDirPrefix)) {
			legacyTTL = runTempOldCredentialTTL
		}
		if owner == "" && (legacyTTL <= 0 || age <= legacyTTL) {
			legacyKept++
			continue
		}
		if !opts.DryRun && os.RemoveAll(path) != nil {
			continue
		}
		leftovers = append(leftovers, RunTempLeftover{Path: path, Bytes: size, Age: age})
	}
	return leftovers, legacyKept
}

// runTempOwnerAlive errs on the side of alive: a reused PID only delays the
// removal until that process ends too.
func runTempOwnerAlive(owner string, startup bool) bool {
	pid, err := strconv.Atoi(owner)
	if err != nil || pid <= 0 {
		return true
	}
	if pid == os.Getpid() {
		return !startup
	}
	process, err := os.FindProcess(pid)
	if runtime.GOOS == "windows" || err != nil {
		// Windows opens the process to find it and does not support signal 0.
		return err == nil || errors.Is(err, fs.ErrPermission)
	}
	err = process.Signal(syscall.Signal(0))
	return !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH)
}

// measureRunTemp fails when part of the tree cannot be read, because an
// unseen file could be a recent one.
func measureRunTemp(root string) (size int64, newest time.Time, err error) {
	err = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		if !d.IsDir() {
			size += info.Size()
		}
		return nil
	})
	return size, newest, err
}
