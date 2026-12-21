package main

import (
	"bytes"
	"os"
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
	pathList := guardDir + string(os.PathListSeparator) + realDir
	run := func(args ...string) (int, error, string) {
		t.Helper()
		_ = os.Remove(calls)
		var stdout, stderr bytes.Buffer
		code, err := ghGuard(args, pathList, guardDir, strings.NewReader(""), &stdout, &stderr)
		got, _ := os.ReadFile(calls)
		return code, err, string(got)
	}

	code, err, got := run("--", "pr", "create", "--title", "fix(x): y (RC-1) [squash]")
	if err != nil || code != 3 || got != "pr\ncreate\n--title\nfix(x): y (RC-1) [squash]\n" {
		t.Fatalf("valid title: code=%d err=%v gh args=%q; want real gh run once with its exit code", code, err, got)
	}
	code, err, got = run("pr", "-R", "o/r", "create", "--title", "[merge] fix(x): y (RC-1)")
	if err != nil || code != 3 || got != "pr\n-R\no/r\ncreate\n--title\n[merge] fix(x): y (RC-1)\n" {
		t.Fatalf("valid title after a repo flag: code=%d err=%v gh args=%q; want one gh run", code, err, got)
	}
	code, err, got = run("pr", "create", "--help")
	if err != nil || code != 3 || got != "pr\ncreate\n--help\n" {
		t.Fatalf("help: code=%d err=%v gh args=%q; want one gh run", code, err, got)
	}
	code, err, got = run("pr", "create", "--help=t")
	if err != nil || code != 3 || got != "pr\ncreate\n--help=t\n" {
		t.Fatalf("help=t: code=%d err=%v gh args=%q; want one gh run", code, err, got)
	}
	code, err, got = run("repo", "view")
	if err != nil || code != 3 || got != "repo\nview\n" {
		t.Fatalf("other command: code=%d err=%v gh args=%q; want pass-through", code, err, got)
	}
	for _, args := range [][]string{
		{"pr", "create", "--title", "fix(x): y (RC-1)"},
		{"pr", "create", "--title", "[squash] fix(x): y [merge]"},
		{"pr", "edit", "45", "--title", "fix(x): y"},
		{"-R", "o/r", "pr", "create", "-t", "fix(x): y"},
		{"pr", "--repo=o/r", "edit", "1", "--title", "fix(x): y"},
		{"pr", "create", "--title", "fix [squash_merge] [merge]"},
		{"pr", "create", "--title", "fix [ [merge]"},
		{"pr", "create", "--title", "[merge] x\nsecond line"},
		{"pr", "create", "--help", "--help=false", "-t", "fix(x): y"},
		{"pr", "edit", "1", "--attach", "-hero.png", "-t", "fix(x): y"},
		{"pr", "create", "--attach", "-hero.png", "--fill"},
		{"pr", "create", "--frobnicate", "-t", "[merge] fix(x): y"},
		{"pr", "create", "-e", "-t", "[merge] fix(x): y"},
		{"pr", "create", "--help=0", "--fill"},
		{"pr", "create", "--help=f", "--fill"},
		{"pr", "create", "--recover", "false", "-t", "test [merge]"},
	} {
		code, err, got = run(args...)
		if err == nil || !strings.Contains(err.Error(), "[squash] or [merge]") || got != "" {
			t.Fatalf("%q: code=%d err=%v gh args=%q; want refusal before gh runs", args, code, err, got)
		}
	}
	if _, err := ghGuard([]string{"repo", "view"}, guardDir, guardDir, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "gh not found") {
		t.Fatalf("only the shim on PATH: err=%v, want gh not found", err)
	}
}

func writeGHFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}
