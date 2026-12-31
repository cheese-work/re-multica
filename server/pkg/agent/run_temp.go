package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const runTempMinAge = 24 * time.Hour // unchanged for this long before a sweep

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
var runTempCredentials = regexp.MustCompile(`^multica-(?:(?:mcp|pi-mcp|zcode-providers|agy-mcp)-p\d+-|agy-mcp-[0-9a-f]{32}$)`)

var runTempWarmWorker = regexp.MustCompile(`^multica-(?:claude|codex)-w(?:arm)?-p[0-9]+-[0-9]+$`)

// runTempOwnerFile holds the owner's PID in an Antigravity MCP folder. The name
// of such a folder repeats when a conversation resumes, so it has no PID.
var runTempOwnerFile = filepath.Join(".agents", "daemon.pid")

// runTempNamedByConversation matches the names makeAntigravityMcpDir derives.
var runTempNamedByConversation = regexp.MustCompile(`^multica-agy-mcp-[0-9a-f]{32}$`)

// runTempName matches exactly the names RunTempPattern produces, plus the
// ones older daemons made without the owner's PID. The temp dir is shared, so
// a looser match could take another program's files.
var runTempName = regexp.MustCompile(`^multica-(?:` +
	`(?:mcp|pi-mcp|omp-skills|copilot-usage|probe|zcode-providers|agy-mcp|lark-ca|daemon-lark-ca|(?:claude|codex)-w(?:arm)?|` +
	`(?:codebuddy|copilot|devin|dim|grok|hermes|kimi|kiro|mcode|qoder|reasonix|traecli|zcode)-discovery|` +
	`reasonix-discovery-state|repair-check|repair-index)-(?:p(\d+)-)?\d+` +
	`|agy-mcp-[0-9a-f]{32}` +
	`|agy-log-(?:p(\d+)-)?\d+\.log` +
	`|droid-system-(?:p(\d+)-)?\d+\.md)$`)

// runTempMatch returns the runTempName submatches of an entry the sweep may
// take, or nil.
func runTempMatch(name string, mode fs.FileMode) []string {
	want := fs.ModeDir
	if ext := filepath.Ext(name); ext == ".log" || ext == ".md" {
		want = 0 // a regular file
	}
	// The exact type: a symlink is neither, and neither is a Windows junction,
	// which is a folder that is also irregular.
	if mode.Type() != want {
		return nil
	}
	return runTempName.FindStringSubmatch(name)
}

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
	// LegacyTTL is the age at which entries without a PID go. 0 keeps them.
	LegacyTTL time.Duration
}

// SweepRunTemp removes what killed daemons left in the system temp dir. An
// entry goes only if a daemon of this user made it (on Windows nothing shows
// that, so nothing goes), that daemon is gone, and
// nothing in it changed for runTempMinAge. Credential folders and warm worker
// folders with a confirmed dead worker can go sooner. Age alone is
// not enough: other daemons, such as a draining predecessor, can still have runs.
// legacyKept counts entries kept for want of a PID.
func SweepRunTemp(opts RunTempSweep) (leftovers []RunTempLeftover, legacyKept int) {
	base := os.TempDir()
	entries, _ := os.ReadDir(base)
	for _, entry := range entries {
		match := runTempMatch(entry.Name(), entry.Type())
		if match == nil {
			continue
		}
		info, err := entry.Info()
		if err != nil || !ownedByThisUser(info) {
			continue
		}
		path, owner := filepath.Join(base, entry.Name()), match[1]+match[2]+match[3]
		if owner == "" && runTempNamedByConversation.MatchString(entry.Name()) {
			raw, _ := os.ReadFile(filepath.Join(path, runTempOwnerFile))
			owner = strings.TrimSpace(string(raw))
		}
		var workerRecorded bool
		if runTempWarmWorker.MatchString(entry.Name()) {
			var workerGone bool
			workerRecorded, workerGone = warmWorkerSweepStatus(path)
			if workerRecorded && !workerGone {
				continue
			}
		}
		size, newest, err := measureRunTemp(path)
		age, minAge := time.Since(newest), runTempMinAge
		if workerRecorded || (owner != "" && runTempCredentials.MatchString(entry.Name())) {
			minAge = 0
			if owner == strconv.Itoa(os.Getpid()) {
				minAge = time.Since(runTempProcessStart) // never what this process made
			}
		}
		if err != nil || age <= minAge || (owner != "" && runTempOwnerAlive(owner, opts.Startup)) {
			continue
		}
		if owner == "" && (opts.LegacyTTL <= 0 || age <= opts.LegacyTTL) {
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

// A daemon can die before its worker. A present record protects the directory
// until both the worker and its process group are absent. An unreadable or
// incomplete record also protects it. Older directories can lack the record.
func warmWorkerSweepStatus(dir string) (recorded, gone bool) {
	path := filepath.Join(dir, warmWorkerPIDFile)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false
	}
	if err != nil || !info.Mode().IsRegular() || !ownedByThisUser(info) || info.Size() > 20 {
		return true, false
	}
	raw, err := os.ReadFile(path)
	value, complete := strings.CutSuffix(string(raw), "\n")
	pid, parseErr := strconv.ParseInt(value, 10, 32)
	return true, err == nil && complete && parseErr == nil && pid > 0 &&
		!runTempOwnerAlive(value, false) && warmWorkerGroupGone(int(pid))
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
	if err != nil {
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
