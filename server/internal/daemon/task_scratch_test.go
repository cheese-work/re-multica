package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRunTaskScratch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script agent fixture is POSIX-only")
	}
	fake := filepath.Join(t.TempDir(), "claude")
	writeTestExecutable(t, fake, []byte(`#!/bin/sh
set -eu
if [ "${MULTICA_SCRATCH_DIR-<unset>}" != "<unset>" ]; then
  if [ "$MULTICA_SCRATCH_DIR" != "$CUSTOM_SCRATCH" ]; then
    printf 'retained\n' >> "$MULTICA_SCRATCH_DIR/probe"
  fi
fi
printf '%s\n' "${MULTICA_SCRATCH_DIR-<unset>}" > "$CAPTURE"
cp CLAUDE.md "$CAPTURE.brief"
IFS= read -r _
printf '%s\n' '{"type":"system","session_id":"scratch-session"}'
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"session_id":"scratch-session","result":"done"}'
`))
	d, _ := newLocalWorktreeReuseTestDaemon(t, "claude", fake)
	task := leaderReuseTestTask("scratch-first")
	task.IsLeaderTask = false
	capture := filepath.Join(t.TempDir(), "capture")
	env := map[string]string{"CAPTURE": capture, "CUSTOM_SCRATCH": filepath.Join(t.TempDir(), "custom")}
	task.Agent.CustomEnv = env
	run := func(task Task, want string, brief bool) string {
		t.Helper()
		result, err := d.runTask(t.Context(), task, "claude", 0, d.logger)
		if err != nil || result.Status != "completed" {
			t.Fatalf("run status %q, error %v, comment %q", result.Status, err, result.Comment)
		}
		got := readScratchProbe(t, capture)
		if want == "" {
			want = filepath.Join(result.WorkDir, ".cache", "scratch")
		}
		if got != want {
			t.Errorf("scratch env = %q, want %q", got, want)
		}
		if has := strings.Contains(readScratchProbe(t, capture+".brief"), "$MULTICA_SCRATCH_DIR"); has != brief {
			t.Errorf("brief mentions scratch = %v, want %v", has, brief)
		}
		return result.WorkDir
	}
	workdir := run(task, "", true)
	task.ID, task.PriorWorkDir = "scratch-retry", workdir
	task.PriorSessionResumeUnavailable = true
	run(task, "", true)
	probe := filepath.Join(workdir, ".cache", "scratch", "probe")
	if got := readScratchProbe(t, probe); got != "retained\nretained" {
		t.Fatalf("probe after reuse = %q", got)
	}

	task.ID = "scratch-custom"
	env["MULTICA_SCRATCH_DIR"] = env["CUSTOM_SCRATCH"]
	run(task, env["CUSTOM_SCRATCH"], true)
	if _, err := os.Stat(env["CUSTOM_SCRATCH"]); !os.IsNotExist(err) {
		t.Fatalf("daemon touched the custom path: %v", err)
	}

	local := t.TempDir()
	ref, err := json.Marshal(localDirectoryRef{LocalPath: local, DaemonID: d.cfg.DaemonID})
	if err != nil {
		t.Fatal(err)
	}
	task.ID, task.PriorWorkDir = "scratch-local", ""
	task.ProjectResources = []ProjectResourceData{{ResourceType: localDirectoryResourceType, ResourceRef: ref}}
	run(task, "<unset>", false)
	if _, err := os.Stat(filepath.Join(local, ".cache")); !os.IsNotExist(err) {
		t.Fatalf("local project got a scratch cache: %v", err)
	}

	task.ID, task.IsLeaderTask = "scratch-local-leader", true
	run(task, "<unset>", false)

	runGitForGC(t, workdir, "init")
	status := runGitForGC(t, workdir, "status", "--short", "--untracked-files=all", "--", ".cache")
	if status != "" {
		t.Fatalf("scratch appears in git status: %s", status)
	}
}

func readScratchProbe(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func TestPrepareTaskScratchKeepsEmptyWorkdirClassification(t *testing.T) {
	root := t.TempDir()
	workdir := filepath.Join(root, "workdir")
	if err := os.Mkdir(workdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareTaskScratch(workdir); err != nil {
		t.Fatal(err)
	}
	scan := inspectTaskWorkdir(t.Context(), root)
	if scan.hasNonCheckoutContent || len(scan.checkouts) != 0 || !scan.allCleanAndPushed() {
		t.Fatalf("scratch changed classification of an otherwise empty workdir: %+v", scan)
	}
}

func TestPrepareTaskScratchRejectsCacheSymlink(t *testing.T) {
	workdir, target := t.TempDir(), t.TempDir()
	if err := os.Symlink(target, filepath.Join(workdir, ".cache")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := prepareTaskScratch(workdir); err == nil {
		t.Fatal("scratch setup accepted a linked cache")
	}
	if _, err := os.Stat(filepath.Join(target, "scratch")); !os.IsNotExist(err) {
		t.Fatalf("scratch setup touched the symlink target: %v", err)
	}
}
