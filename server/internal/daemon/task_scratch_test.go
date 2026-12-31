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
	d, logs := newLocalWorktreeReuseTestDaemon(t, "claude", fake)
	task := leaderReuseTestTask("scratch-first")
	task.IsLeaderTask = false
	capture := filepath.Join(t.TempDir(), "capture")
	env := map[string]string{"CAPTURE": capture, "CUSTOM_SCRATCH": filepath.Join(t.TempDir(), "custom")}
	task.Agent.CustomEnv = env
	run := func(t *testing.T, task Task, want string, brief bool) string {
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
	workdir := run(t, task, "", true)
	task.ID, task.PriorWorkDir = "scratch-retry", workdir
	task.PriorSessionResumeUnavailable = true
	run(t, task, "", true)
	probe := filepath.Join(workdir, ".cache", "scratch", "probe")
	if got := readScratchProbe(t, probe); got != "retained\nretained" {
		t.Fatalf("probe after reuse = %q", got)
	}

	task.ID = "scratch-custom"
	env["MULTICA_SCRATCH_DIR"] = env["CUSTOM_SCRATCH"]
	run(t, task, env["CUSTOM_SCRATCH"], true)
	if _, err := os.Stat(env["CUSTOM_SCRATCH"]); !os.IsNotExist(err) {
		t.Fatalf("daemon touched the custom path: %v", err)
	}

	runGitForGC(t, workdir, "init")
	status := runGitForGC(t, workdir, "status", "--short", "--untracked-files=all", "--", ".cache")
	if status != "" {
		t.Fatalf("scratch appears in git status: %s", status)
	}
	cache := filepath.Join(workdir, ".cache")
	if err := os.Rename(cache, filepath.Join(workdir, ".cache-original")); err != nil {
		t.Fatal(err)
	}
	delete(env, "MULTICA_SCRATCH_DIR")
	for _, kind := range []string{"symlink", "file"} {
		t.Run(kind, func(t *testing.T) {
			target := t.TempDir()
			if kind == "symlink" {
				if err := os.Symlink(target, cache); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(cache, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Remove(cache); err != nil {
					t.Error(err)
				}
			})

			retry := task
			retry.ID = "scratch-path-" + kind
			logStart := logs.Len()
			if got := run(t, retry, "<unset>", true); got != workdir {
				t.Fatalf("run used %q instead of reusing %q", got, workdir)
			}
			if brief := readScratchProbe(t, capture+".brief"); !strings.Contains(brief, "If `$MULTICA_SCRATCH_DIR` is set") {
				t.Error("brief should make the scratch instruction conditional")
			}
			if !strings.Contains(logs.String()[logStart:], "scratch directory unavailable") {
				t.Error("missing scratch setup warning")
			}
			if kind == "symlink" {
				if got, err := os.Readlink(cache); err != nil || got != target {
					t.Fatalf("cache link changed: %q, %v", got, err)
				}
				if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
					t.Fatalf("cache link target was touched: %v, %v", entries, err)
				}
			} else if got := readScratchProbe(t, cache); got != "keep" {
				t.Fatalf("cache file changed: %q", got)
			}
		})
	}
	env["MULTICA_SCRATCH_DIR"] = env["CUSTOM_SCRATCH"]

	local := t.TempDir()
	ref, err := json.Marshal(localDirectoryRef{LocalPath: local, DaemonID: d.cfg.DaemonID})
	if err != nil {
		t.Fatal(err)
	}
	task.ID, task.PriorWorkDir = "scratch-local", ""
	task.ProjectResources = []ProjectResourceData{{ResourceType: localDirectoryResourceType, ResourceRef: ref}}
	run(t, task, "<unset>", false)
	if _, err := os.Stat(filepath.Join(local, ".cache")); !os.IsNotExist(err) {
		t.Fatalf("local project got a scratch cache: %v", err)
	}

	task.ID, task.IsLeaderTask = "scratch-local-leader", true
	run(t, task, "<unset>", false)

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
