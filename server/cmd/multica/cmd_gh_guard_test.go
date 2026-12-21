package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGHGuardRunsRealGHOnlyForValidTitles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake gh; the title rules are covered in internal/prtitle")
	}
	root := t.TempDir()
	guardDir, realDir := filepath.Join(root, "guard"), filepath.Join(root, "real")
	for _, dir := range []string{guardDir, realDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The guard's own shim comes first on PATH and must never run again.
	writeGHFixture(t, filepath.Join(guardDir, "gh"), "#!/bin/sh\necho shim-recursed >&2\nexit 99\n")
	writeGHFixture(t, filepath.Join(realDir, "gh"), "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$GH_CALLS\"\nexit 3\n")
	calls := filepath.Join(root, "calls")
	t.Setenv("GH_CALLS", calls)
	env := map[string]string{
		"PATH":                    guardDir + string(os.PathListSeparator) + realDir,
		"MULTICA_GH_GUARD_DIR":    guardDir,
		"MULTICA_GH_GUARD_TITLES": "required",
	}
	run := func(args ...string) (int, error, string) {
		t.Helper()
		_ = os.Remove(calls)
		var stdout, stderr bytes.Buffer
		code, err := ghGuard(args, mapEnv(env), strings.NewReader(""), &stdout, &stderr)
		got, _ := os.ReadFile(calls)
		return code, err, string(got)
	}

	code, err, got := run("--", "pr", "create", "--title", "fix(x): y (RC-1) [squash]")
	if err != nil || code != 3 || got != "pr\ncreate\n--title\nfix(x): y (RC-1) [squash]\n" {
		t.Fatalf("valid title: code=%d err=%v gh args=%q; want real gh run once with its exit code", code, err, got)
	}
	code, err, got = run("repo", "view")
	if err != nil || code != 3 || got != "repo\nview\n" {
		t.Fatalf("other command: code=%d err=%v gh args=%q; want pass-through", code, err, got)
	}
	for _, args := range [][]string{
		{"pr", "create", "--title", "fix(x): y (RC-1)"},
		{"pr", "create", "--title", "[squash] fix(x): y [merge]"},
		{"pr", "edit", "45", "--title", "fix(x): y"},
	} {
		code, err, got = run(args...)
		if err == nil || !strings.Contains(err.Error(), "[squash] or [merge]") || got != "" {
			t.Fatalf("%q: code=%d err=%v gh args=%q; want refusal before gh runs", args, code, err, got)
		}
	}
	if _, err := ghGuard([]string{"repo", "view"}, mapEnv(map[string]string{"PATH": guardDir, "MULTICA_GH_GUARD_DIR": guardDir}), nil, nil, nil); err == nil || !strings.Contains(err.Error(), "gh not found") {
		t.Fatalf("only the shim on PATH: err=%v, want gh not found", err)
	}
	// Without the title rule, unmarked titles pass and only the leak guard runs.
	delete(env, "MULTICA_GH_GUARD_TITLES")
	if code, err, got = run("pr", "edit", "45", "--title", "fix(x): y"); err != nil || code != 3 || got == "" {
		t.Fatalf("title rule off: code=%d err=%v gh args=%q; want pass-through", code, err, got)
	}
}

// A simulated agent branch that adds an agent PR rule to a product repo's
// workflows is refused at gh pr create; ordinary product CI is not.
func TestGHGuardRefusesAgentRulesInTargetRepoWorkflows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake gh; the diff rules are covered in internal/repoleak")
	}
	root := t.TempDir()
	realDir, repo := filepath.Join(root, "real"), filepath.Join(root, "product")
	for _, dir := range []string{realDir, repo} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeGHFixture(t, filepath.Join(realDir, "gh"), "#!/bin/sh\necho opened >> \"$GH_CALLS\"\n")
	calls := filepath.Join(root, "calls")
	t.Setenv("GH_CALLS", calls)
	env := mapEnv(map[string]string{"PATH": realDir})
	t.Chdir(repo)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "base")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	commitFile := func(branch, path, body string) {
		t.Helper()
		git("checkout", "-q", "-b", branch, "main")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", path)
		git("commit", "-q", "-m", branch)
	}
	create := []string{"pr", "create", "--title", "ci: add checks (RC-1) [squash]", "--body", "x"}

	commitFile("leak", ".github/workflows/pr-title-strategy.yml", "name: PR title strategy\non: pull_request\n")
	_, err := ghGuard(create, env, nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "pr-title-strategy.yml") || !strings.Contains(err.Error(), "Multica") {
		t.Fatalf("agent rule workflow: err=%v, want a one-line refusal naming the file", err)
	}
	if _, statErr := os.Stat(calls); statErr == nil {
		t.Fatal("gh ran although the branch adds an agent rule workflow")
	}

	commitFile("product-ci", ".github/workflows/ci.yml", "name: CI\non: [push, pull_request]\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: make test\n")
	if code, err := ghGuard(append(create, "--base", "main"), env, nil, nil, nil); err != nil || code != 0 {
		t.Fatalf("product CI workflow: code=%d err=%v, want gh to run", code, err)
	}
	if got, _ := os.ReadFile(calls); string(got) != "opened\n" {
		t.Fatalf("gh calls = %q, want one", got)
	}
}

func mapEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func writeGHFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}
