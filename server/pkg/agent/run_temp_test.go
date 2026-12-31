//go:build !windows

package agent

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

func newTestTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	setTestTempDir(t, dir)
	return dir
}

// deadPID is the PID of a process that has exited.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func ageTree(t *testing.T, root string, age time.Duration) {
	t.Helper()
	when := time.Now().Add(-age)
	if err := filepath.WalkDir(root, func(path string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(path, when, when)
	}); err != nil {
		t.Fatal(err)
	}
}

// tempEntry makes a folder with one 5-byte file, or just the file when name
// has an extension.
func tempEntry(t *testing.T, base, name string, age time.Duration) string {
	t.Helper()
	path := filepath.Join(base, name)
	file := path
	if filepath.Ext(name) == "" {
		file = filepath.Join(path, "tmp", "data")
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(file, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	ageTree(t, path, age)
	return path
}

func sweptNames(leftovers []RunTempLeftover) []string {
	names := []string{}
	for _, l := range leftovers {
		names = append(names, filepath.Base(l.Path))
	}
	slices.Sort(names)
	return names
}

func TestSweepRunTempRemovesOnlyOldLeftoversOfDeadDaemons(t *testing.T) {
	base := newTestTempDir(t)
	dead, day := deadPID(t), 24*time.Hour

	want := []string{}
	for _, format := range []string{
		"multica-mcp-p%d-1", "multica-pi-mcp-p%d-1", "multica-omp-skills-p%d-1", "multica-copilot-usage-p%d-1",
		"multica-probe-p%d-1", "multica-claude-w-p%d-1", "multica-codex-w-p%d-1", "multica-lark-ca-p%d-1",
		"multica-reasonix-discovery-p%d-1", "multica-reasonix-discovery-state-p%d-1",
		"multica-repair-check-p%d-1", "multica-repair-index-p%d-1",
		"multica-daemon-lark-ca-p%d-1", "multica-agy-log-p%d-1.log", "multica-droid-system-p%d-1.md",
	} {
		name := fmt.Sprintf(format, dead)
		tempEntry(t, base, name, 25*time.Hour)
		want = append(want, name)
	}
	slices.Sort(want)

	kept := []string{
		tempEntry(t, base, fmt.Sprintf("multica-probe-p%d-2", dead), 23*time.Hour),
		tempEntry(t, base, fmt.Sprintf("multica-mcp-p%d-3", os.Getpid()), 30*day), // a live daemon's
		tempEntry(t, base, fmt.Sprintf("multica-mcp-p%d-4", os.Getppid()), 30*day),
		tempEntry(t, base, "multica-mcp-123456", 30*day), // no PID: an older daemon's
		tempEntry(t, base, fmt.Sprintf("multica-mcp-p%d-notes", dead), 30*day),
		tempEntry(t, base, fmt.Sprintf("multica-mcp-server-p%d-1", dead), 30*day),
		tempEntry(t, base, fmt.Sprintf("multica-model-discovery-notes-p%d-1", dead), 30*day),
		tempEntry(t, base, fmt.Sprintf("multica-repair-p%d-1", dead), 30*day),
		tempEntry(t, base, "multica-task-123", 30*day),
		tempEntry(t, base, "other", 30*day),
	}
	// Old folder, but something in it changed an hour ago.
	busy := tempEntry(t, base, fmt.Sprintf("multica-claude-w-p%d-5", dead), 30*day)
	recent := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(busy, "tmp", "data"), recent, recent); err != nil {
		t.Fatal(err)
	}
	kept = append(kept, busy)

	preview, legacy := SweepRunTemp(RunTempSweep{DryRun: true})
	if got := sweptNames(preview); !slices.Equal(got, want) {
		t.Fatalf("dry run lists %v, want %v", got, want)
	}
	if legacy != 1 {
		t.Fatalf("legacyKept = %d, want 1", legacy)
	}
	for _, l := range preview {
		if l.Bytes != 5 || l.Age < 25*time.Hour || l.Age > 26*time.Hour {
			t.Fatalf("leftover = %+v, want 5 bytes and an age of 25h", l)
		}
		if _, err := os.Stat(l.Path); err != nil {
			t.Fatalf("dry run removed %s: %v", l.Path, err)
		}
	}

	removed, _ := SweepRunTemp(RunTempSweep{})
	if got := sweptNames(removed); !slices.Equal(got, want) {
		t.Fatalf("sweep removed %v, want %v", got, want)
	}
	for _, l := range removed {
		if _, err := os.Stat(l.Path); !os.IsNotExist(err) {
			t.Fatalf("%s still exists: %v", l.Path, err)
		}
	}
	for _, path := range kept {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("sweep removed %s: %v", path, err)
		}
	}
}

// A daemon that replaces itself in place, or restarts in a container, can have
// the PID of the one before it.
func TestSweepRunTempAtStartupTakesOldEntriesWithOwnPID(t *testing.T) {
	base := newTestTempDir(t)
	path := tempEntry(t, base, fmt.Sprintf("multica-mcp-p%d-1", os.Getpid()), 25*time.Hour)
	if got, _ := SweepRunTemp(RunTempSweep{}); len(got) != 0 {
		t.Fatalf("a running daemon swept its own entry: %v", got)
	}
	if got, _ := SweepRunTemp(RunTempSweep{Startup: true}); len(got) != 1 || got[0].Path != path {
		t.Fatalf("startup sweep = %v, want %s", got, path)
	}
}

func TestSweepRunTempLegacyTTL(t *testing.T) {
	base := newTestTempDir(t)
	tempEntry(t, base, "multica-codex-warm-1", 72*time.Hour)
	tempEntry(t, base, "multica-agy-log-2.log", 30*time.Hour)
	tempEntry(t, base, "multica-mcp-3", time.Hour)

	if got, kept := SweepRunTemp(RunTempSweep{}); len(got) != 0 || kept != 2 {
		t.Fatalf("no TTL: swept %v, kept %d; want none and 2", got, kept)
	}
	got, kept := SweepRunTemp(RunTempSweep{LegacyTTL: 48 * time.Hour})
	if !slices.Equal(sweptNames(got), []string{"multica-codex-warm-1"}) || kept != 1 {
		t.Fatalf("48h TTL: swept %v, kept %d", got, kept)
	}
	// A TTL below the minimum age does not lower it.
	got, _ = SweepRunTemp(RunTempSweep{LegacyTTL: time.Nanosecond})
	if !slices.Equal(sweptNames(got), []string{"multica-agy-log-2.log"}) {
		t.Fatalf("1ns TTL: swept %v", got)
	}
}

// Folders with credentials in clear text do not wait 24 hours once their daemon
// is gone. A draining daemon still runs, so its folders stay at any age.
func TestSweepRunTempCredentialFolders(t *testing.T) {
	base := newTestTempDir(t)
	dead := deadPID(t)
	want := []string{}
	for _, prefix := range []string{"multica-agy-mcp-", "multica-mcp-", "multica-pi-mcp-", "multica-zcode-providers-"} {
		tempEntry(t, base, fmt.Sprintf("%sp%d-1", prefix, os.Getppid()), 30*24*time.Hour)
		tempEntry(t, base, fmt.Sprintf("%sp%d-2", prefix, os.Getpid()), 0) // made by this process
		want = append(want, filepath.Base(tempEntry(t, base, fmt.Sprintf("%sp%d-3", prefix, dead), time.Minute)))
	}
	// Without a PID nothing shows that the daemon is gone, so only the operator's
	// age limit removes them.
	for i, prefix := range []string{"multica-agy-mcp-", "multica-zcode-providers-", "multica-mcp-"} {
		tempEntry(t, base, fmt.Sprintf("%s%d", prefix, i+4), 30*24*time.Hour)
	}
	slices.Sort(want)

	got, legacyKept := SweepRunTemp(RunTempSweep{Startup: true})
	if !slices.Equal(sweptNames(got), want) || legacyKept != 3 {
		t.Fatalf("swept %v, kept %d without a PID; want %v and 3", sweptNames(got), legacyKept, want)
	}
	// The setting applies to them.
	if got, _ := SweepRunTemp(RunTempSweep{LegacyTTL: 48 * time.Hour}); len(got) != 3 {
		t.Fatalf("48h TTL swept %v, want the three without a PID", sweptNames(got))
	}
}

// The folder name of a resumed conversation repeats, so it cannot carry the PID.
// The sweep must still find the owner, or a killed daemon's credentials stay.
func TestSweepRunTempFindsOwnerOfConversationFolder(t *testing.T) {
	newTestTempDir(t)
	write := func(key, owner string) string {
		dir, err := writeAntigravityMcpDir(map[string]any{}, key)
		if err != nil {
			t.Fatal(err)
		}
		if !runTempNamedByConversation.MatchString(filepath.Base(dir)) {
			t.Fatalf("%s is not named by its conversation", dir)
		}
		file := filepath.Join(dir, runTempOwnerFile)
		if owner == "" {
			err = os.Remove(file)
		} else if owner != "self" {
			err = os.WriteFile(file, []byte(owner), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	write("own", "self")
	ageTree(t, write("draining", fmt.Sprint(os.Getppid())), 30*24*time.Hour)
	ageTree(t, write("unreadable", "x"), 30*24*time.Hour)
	ageTree(t, write("no owner", ""), 30*24*time.Hour)
	dead := write("dead", fmt.Sprint(deadPID(t)))

	got, legacyKept := SweepRunTemp(RunTempSweep{Startup: true})
	if len(got) != 1 || got[0].Path != dead || legacyKept != 1 {
		t.Fatalf("swept %v, kept %d without a PID; want only %s and 1", sweptNames(got), legacyKept, dead)
	}
	if again := write("dead", "self"); again != dead {
		t.Fatalf("resumed conversation got %q, want %q", again, dead)
	}
}

// An earlier process with this PID left its credentials just before a restart.
func TestSweepRunTempAtStartupTakesCredentialsOfEarlierProcess(t *testing.T) {
	base := newTestTempDir(t)
	tempEntry(t, base, fmt.Sprintf("multica-agy-mcp-p%d-1", os.Getpid()), time.Since(runTempProcessStart)+time.Minute)
	if got, _ := SweepRunTemp(RunTempSweep{Startup: true}); len(got) != 1 {
		t.Fatalf("swept %v, want the earlier process's folder", got)
	}
}

// The temp dir is shared: a name no creator makes, or the wrong kind of entry,
// is another program's.
func TestSweepRunTempTakesOnlyCreatedNamesAndTypes(t *testing.T) {
	base := newTestTempDir(t)
	dead, old := deadPID(t), 30*24*time.Hour
	for _, format := range []string{
		"multica-custom-discovery-p%d-1", "multica-custom-discovery-%d", "multica-kimi-discovery-state-p%d-1",
	} {
		tempEntry(t, base, fmt.Sprintf(format, dead), old)
	}
	// A folder where a file is expected.
	folder := filepath.Join(base, fmt.Sprintf("multica-agy-log-p%d-1.log", dead))
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	ageTree(t, folder, old)
	// Files where a folder is expected.
	for _, name := range []string{fmt.Sprintf("multica-mcp-p%d-2", dead), "multica-kimi-discovery-3"} {
		path := filepath.Join(base, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		ageTree(t, path, old)
	}
	if got, _ := SweepRunTemp(RunTempSweep{DryRun: true, LegacyTTL: 48 * time.Hour}); len(got) != 0 {
		t.Fatalf("swept %v, want nothing", sweptNames(got))
	}
}

// Windows reports a junction as a folder that is also irregular.
func TestRunTempMatchRejectsLinks(t *testing.T) {
	const name = "multica-mcp-p1-1"
	if runTempMatch(name, fs.ModeDir) == nil {
		t.Fatal("a folder does not match")
	}
	for _, mode := range []fs.FileMode{fs.ModeSymlink, fs.ModeIrregular, fs.ModeDir | fs.ModeIrregular} {
		if runTempMatch(name, mode) != nil {
			t.Errorf("%v matches", mode)
		}
	}
}

func TestSweepRunTempIgnoresSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need a privilege on Windows")
	}
	base := newTestTempDir(t)
	target := tempEntry(t, t.TempDir(), "keep", 30*24*time.Hour)
	link := filepath.Join(base, fmt.Sprintf("multica-mcp-p%d-1", deadPID(t)))
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	// Prove the sweep runs at all.
	tempEntry(t, base, fmt.Sprintf("multica-mcp-p%d-2", deadPID(t)), 25*time.Hour)
	if got, _ := SweepRunTemp(RunTempSweep{}); len(got) != 1 {
		t.Fatalf("swept %v, want only the real folder", got)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("symlink removed: %v", err)
	}
}

// Every creator must use a name the sweep recognises and can tie to this
// process.
func TestRunTempCreatorsNameTheirOwner(t *testing.T) {
	base := newTestTempDir(t)
	mcp := json.RawMessage(`{"mcpServers":{}}`)
	if _, err := writeMcpConfigToTemp(mcp); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"claude", "codex"} {
		dir, _, _, err := prepareWarmSessionDir(provider, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(filepath.Join(dir, warmWorkerPIDFile)); err != nil || len(data) != 0 {
			t.Errorf("%s pre-launch worker PID record = %q, %v, want empty", provider, data, err)
		}
	}
	if _, _, err := (Command{Path: os.Args[0]}).withProbeDirectory(); err != nil {
		t.Fatal(err)
	}
	if _, err := writeAntigravityMcpDir(map[string]any{}, ""); err != nil {
		t.Fatal(err)
	}
	for _, p := range [][2]string{
		{piMcpExtensionDirPrefix, ""}, {"multica-omp-skills-", ""}, {"multica-copilot-usage-", ""},
		{"multica-agy-log-", ".log"}, {"multica-droid-system-", ".md"},
		{"multica-lark-ca-", ""}, {"multica-daemon-lark-ca-", ""},
	} {
		f, err := os.CreateTemp("", RunTempPattern(p[0], p[1]))
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 12 {
		t.Fatalf("made %d entries, want 12", len(entries))
	}
	for _, e := range entries {
		m := runTempName.FindStringSubmatch(e.Name())
		if m == nil || m[1]+m[2]+m[3] != fmt.Sprint(os.Getpid()) {
			t.Errorf("%s does not name its owner", e.Name())
		}
	}
}

func TestSweepRunTempChecksWarmWorkerAfterDaemonExit(t *testing.T) {
	base := newTestTempDir(t)
	daemon := deadPID(t)
	worker := exec.Command("sh", "-c", "read -r path && printf alive > \"$path\"")
	configureProcessGroup(worker)
	stdin, err := worker.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		if worker.ProcessState == nil {
			_ = worker.Wait()
		}
	})
	makeSession := func(name string, pid int, age time.Duration) string {
		t.Helper()
		dir := tempEntry(t, base, name, age)
		if err := os.WriteFile(filepath.Join(dir, "worker.pid"), []byte(fmt.Sprintln(pid)), 0o600); err != nil {
			t.Fatal(err)
		}
		ageTree(t, dir, age)
		return dir
	}
	recent := makeSession(fmt.Sprintf("multica-claude-w-p%d-1", daemon), deadPID(t), time.Minute)
	live := makeSession(fmt.Sprintf("multica-codex-w-p%d-2", daemon), worker.Process.Pid, 25*time.Hour)
	current := makeSession(fmt.Sprintf("multica-codex-w-p%d-3", os.Getpid()), deadPID(t), 0)
	pending := tempEntry(t, base, fmt.Sprintf("multica-codex-w-p%d-4", daemon), 25*time.Hour)
	if err := os.WriteFile(filepath.Join(pending, warmWorkerPIDFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ageTree(t, pending, 25*time.Hour)

	got, _ := SweepRunTemp(RunTempSweep{Startup: true})
	if len(got) != 1 || got[0].Path != recent {
		t.Errorf("startup swept %v, want only %s", sweptNames(got), filepath.Base(recent))
	}
	probe := filepath.Join(live, "tmp", "probe")
	if _, err := fmt.Fprintln(stdin, probe); err != nil {
		t.Fatal(err)
	}
	if err := worker.Wait(); err != nil {
		t.Fatalf("surviving worker could not use its temp directory: %v", err)
	}
	if data, err := os.ReadFile(probe); err != nil || string(data) != "alive" {
		t.Fatalf("surviving worker's probe = %q, %v", data, err)
	}
	got, _ = SweepRunTemp(RunTempSweep{Startup: true})
	if len(got) != 1 || got[0].Path != live {
		t.Fatalf("after worker exit, swept %v, want only %s", sweptNames(got), filepath.Base(live))
	}
	for _, path := range []string{current, pending} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("sweep removed %s: %v", path, err)
		}
	}
}
