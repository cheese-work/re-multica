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
	newProductRepo(t, filepath.Join(root, "product"))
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
		{"pr", "create", "--title", "sync upstream v0.17.0 (RC-1) [merge]"},
		{"pr", "edit", "45", "--title", "[squash] design(x): y (RC-1)"},
		{"pr", "create", "--title", "fix( ): blank scope [squash]"},
		{"pr", "edit", "45", "--title", "[squash] fix: \u3000"},
		{"pr", "create", "--title", "  fix: padded [merge]"},
		{"pr", "edit", "45", "--title", "  fix: padded [merge]"},
		{"pr", "create", "--title", "[merge] x\nsecond line"},
		{"pr", "create", "--help", "--help=false", "-t", "fix(x): y"},
		{"pr", "edit", "1", "--attach", "-hero.png", "-t", "fix(x): y"},
		{"pr", "create", "--attach", "-hero.png", "--fill"},
		{"pr", "create", "--frobnicate", "-t", "[merge] fix(x): y"},
		{"pr", "create", "-e", "-t", "[merge] fix(x): y"},
		{"pr", "create", "--help=0", "--fill"},
		{"pr", "create", "--help=f", "--fill"},
		{"pr", "create", "--recover", "false", "-t", "test [merge]"},
		{"pr", "create", "--recover=", "-t", "test [merge]"},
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

// Simulated agent branches that add an agent PR rule to a product repo's
// workflows are refused at gh pr create with zero gh calls; ordinary product
// CI and cleanups reach gh once.
func TestGHGuardRefusesAgentRulesInTargetRepoWorkflows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake gh; the diff rules are covered in internal/repoleak")
	}
	root := t.TempDir()
	realDir, repo := filepath.Join(root, "real"), filepath.Join(root, "product")
	for _, dir := range []string{realDir, filepath.Join(repo, "server")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeGHFixture(t, filepath.Join(realDir, "gh"), "#!/bin/sh\necho opened >> \"$GH_CALLS\"\n")
	calls := filepath.Join(root, "calls")
	t.Setenv("GH_CALLS", calls)
	env := mapEnv(map[string]string{"PATH": realDir})
	git := newProductRepo(t, repo)
	branch := func(name, from string, files map[string]string) {
		t.Helper()
		git("checkout", "-q", "-b", name, from)
		for path, body := range files {
			full := filepath.Join(repo, filepath.FromSlash(path))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		git("add", "-A")
		git("commit", "-q", "--allow-empty", "-m", name)
	}
	const titleCheck = "on: pull_request\njobs:\n  t:\n    runs-on: ubuntu-latest\n    steps:\n      - if: ${{ !contains(github.event.pull_request.title, '[squash]') }}\n        run: exit 1\n"
	const productCI = "name: CI\non: [push, pull_request, merge_group]\njobs:\n  t:\n    runs-on: ubuntu-latest\n    strategy:\n      matrix:\n        mode: [merge, rebase]\n        only: [merge]\n    steps:\n      - run: make test-title\n"
	leak := map[string]string{".github/workflows/pr-title-strategy.yml": "name: PR title strategy\n" + titleCheck}
	branch("leak", "main", leak)
	branch("clean", "main", nil)
	branch("spaced", "main", map[string]string{".github/workflows/PR Hygiene.yml": titleCheck})
	branch("unicode", "main", map[string]string{".github/workflows/tiêu-đề.yaml": titleCheck})
	branch("product-ci", "main", map[string]string{".github/workflows/ci.yml": productCI})
	branch("leaky-base", "main", leak)
	git("update-ref", "refs/remotes/origin/leaky-base", "leaky-base")
	branch("cleanup", "leaky-base", map[string]string{".github/workflows/pr-title-strategy.yml": productCI})
	branch("second-rule", "leaky-base", map[string]string{".github/workflows/pr-title-strategy.yml": "name: PR title strategy\n" + titleCheck + "      - uses: ./.github/actions/merge-admission\n"})
	// origin/topic holds the leak, the local topic branch does not.
	branch("topic", "main", leak)
	git("update-ref", "refs/remotes/origin/topic", "topic")
	git("reset", "-q", "--hard", "main")
	// A branch built on a leaky origin default whose gh merge base is main.
	branch("extend", "leaky-base", nil)
	git("config", "branch.extend.gh-merge-base", "main")
	// A body check switched to read the title.
	bodyGrep := "on: pull_request\njobs:\n  t:\n    runs-on: ubuntu-latest\n    env:\n      TEXT: ${{ github.event.pull_request.body }}\n    steps:\n      - run: echo \"$TEXT\" | grep -E '\\[(squash|merge)\\]'\n"
	branch("body-base", "main", map[string]string{".github/workflows/hygiene.yml": bodyGrep})
	git("update-ref", "refs/remotes/origin/body-base", "body-base")
	branch("activate", "body-base", map[string]string{".github/workflows/hygiene.yml": strings.Replace(bodyGrep, "pull_request.body", "pull_request.title", 1)})

	create := []string{"pr", "create", "--title", "ci: add checks (RC-1) [squash]", "--body", "x"}
	// The default branch already holds the leak for the gh-merge-base case;
	// every other case names --base or branches from main.
	git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/leaky-base")
	with := func(extra ...string) []string { return append(append([]string{}, create...), extra...) }
	for _, tc := range []struct {
		name, checkout, dir string
		args                []string
		refusal             string // "" means gh runs once
	}{
		{"leak at repo root", "leak", "", create, "pr-title-strategy.yml"},
		{"leak seen from a subdirectory", "leak", "server", create, "pr-title-strategy.yml"},
		{"leak named by --head from a clean branch", "clean", "", with("--head", "leak"), "pr-title-strategy.yml"},
		{"leak with -R before pr", "leak", "", append([]string{"-R", "o/r"}, create...), "pr-title-strategy.yml"},
		{"leak with --repo between pr and create", "leak", "", append([]string{"pr", "--repo=o/r"}, create[1:]...), "pr-title-strategy.yml"},
		{"title check in a path with a space", "spaced", "", create, "PR Hygiene.yml"},
		{"title check in a non-ASCII path", "unicode", "", create, "tiêu-đề.yaml"},
		{"clean --head from a leak branch", "leak", "", with("--head", "clean"), ""},
		{"product CI with a merge-method matrix", "product-ci", "", with("--base", "main"), ""},
		{"leaked workflow replaced by plain CI", "cleanup", "", with("--base", "leaky-base"), ""},
		{"help on a clean branch", "clean", "", []string{"pr", "create", "--help"}, ""},
		{"help still checks workflows", "leak", "", []string{"pr", "create", "--help"}, "pr-title-strategy.yml"},
		{"help turned off on a leak branch", "leak", "", with("--help", "--help=false"), "pr-title-strategy.yml"},
		{"unknown flag value read as -h", "leak", "", with("--attach", "-hero.png"), "pr-title-strategy.yml"},
		{"--head whose origin branch leaks", "clean", "", with("--head", "topic"), "pr-title-strategy.yml"},
		{"gh-merge-base config before origin/HEAD", "extend", "", create, "pr-title-strategy.yml"},
		{"body check switched to the title", "activate", "", with("--base", "body-base"), "hygiene.yml"},
		{"second rule beside an unchanged one", "second-rule", "", with("--base", "leaky-base"), "pr-title-strategy.yml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			git("checkout", "-q", tc.checkout)
			t.Chdir(filepath.Join(repo, tc.dir))
			_ = os.Remove(calls)
			code, err := ghGuard(tc.args, env, nil, nil, nil)
			got, _ := os.ReadFile(calls)
			if tc.refusal == "" {
				if err != nil || code != 0 || string(got) != "opened\n" {
					t.Fatalf("code=%d err=%v gh calls=%q; want exactly one gh call", code, err, got)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refusal) || !strings.Contains(err.Error(), "Multica") || len(got) != 0 {
				t.Fatalf("err=%v gh calls=%q; want a refusal naming %q and zero gh calls", err, got, tc.refusal)
			}
		})
	}

	t.Run("no base to compare with", func(t *testing.T) {
		git("checkout", "-q", "leak")
		git("symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
		t.Chdir(repo)
		_ = os.Remove(calls)
		_, err := ghGuard(create, env, nil, nil, nil)
		got, _ := os.ReadFile(calls)
		if err == nil || !strings.Contains(err.Error(), "--base") || len(got) != 0 {
			t.Fatalf("err=%v gh calls=%q; want a --base hint and zero gh calls", err, got)
		}
	})
}

// newProductRepo makes a git repository with main pushed to origin, so gh
// pr create has a base to compare with, and moves the test into it.
func newProductRepo(t *testing.T, repo string) func(args ...string) {
	t.Helper()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "base")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	t.Chdir(repo)
	return git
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

// A task whose repositories include acme/app-fork must not open a PR in the
// upstream acme/app, by gh pr create or by a gh api POST to its pulls
// endpoint. PRs into the fork, repos without a fork and read-only calls on
// the upstream reach gh once.
func TestGHGuardRefusesPRsIntoAnUpstreamWithAnAgentFork(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake gh; the target rules are covered in internal/upstreampr")
	}
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeGHFixture(t, filepath.Join(realDir, "gh"), "#!/bin/sh\necho called >> \"$GH_CALLS\"\n")
	calls := filepath.Join(root, "calls")
	t.Setenv("GH_CALLS", calls)
	git := newProductRepo(t, filepath.Join(root, "product"))
	git("remote", "add", "origin", "https://github.com/acme/app-fork.git")
	env := map[string]string{
		"PATH":                    realDir,
		"MULTICA_GH_GUARD_TITLES": "required",
		"MULTICA_GH_GUARD_REPOS":  "https://github.com/acme/app-fork\nhttps://github.com/acme/tool",
	}
	const refusal = "refused: agent PRs go to acme/app-fork (base main); acme/app is updated only by the fork promotion workflow."
	create := []string{"pr", "create", "--title", "fix(x): y (RC-1) [squash]", "--body", "x", "--base", "main"}
	with := func(pre []string, post ...string) []string {
		return append(append(append([]string{}, pre...), create[2:]...), post...)
	}
	for _, tc := range []struct {
		name   string
		args   []string
		refuse bool
	}{
		{"pr create -R upstream", with([]string{"pr", "create", "-R", "acme/app"}), true},
		{"-R before pr", with([]string{"-R", "github.com/acme/app", "pr", "create"}), true},
		{"--repo= between pr and create", with([]string{"pr", "--repo=acme/app", "create"}), true},
		{"repo given as a URL", with([]string{"pr", "create", "--repo", "https://github.com/ACME/App.git"}), true},
		{"api POST to pulls", []string{"api", "-X", "POST", "repos/acme/app/pulls", "-f", "head=acme:x", "-f", "base=main"}, true},
		{"api with fields defaults to POST", []string{"api", "/repos/acme/app/pulls", "-F", "title=x"}, true},
		{"api --method=post", []string{"api", "--method=post", "https://api.github.com/repos/acme/app/pulls"}, true},
		{"pr into the fork", with([]string{"pr", "create", "-R", "acme/app-fork"}), false},
		{"default remote is the fork", create, false},
		{"repo without a fork sibling", with([]string{"pr", "--repo=acme/tool", "create"}), false},
		{"pr view on upstream", []string{"pr", "view", "301", "-R", "acme/app"}, false},
		{"api GET on upstream pulls", []string{"api", "repos/acme/app/pulls"}, false},
		{"api POST elsewhere on upstream", []string{"api", "-X", "POST", "repos/acme/app/issues", "-f", "title=x"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(calls)
			code, err := ghGuard(tc.args, mapEnv(env), nil, nil, nil)
			got, _ := os.ReadFile(calls)
			if !tc.refuse {
				if err != nil || code != 0 || string(got) != "called\n" {
					t.Fatalf("code=%d err=%v gh calls=%q; want exactly one gh call", code, err, got)
				}
				return
			}
			if err == nil || !strings.HasSuffix(err.Error(), refusal) || strings.Contains(err.Error(), "\n") || len(got) != 0 {
				t.Fatalf("err=%v gh calls=%q; want the one-line refusal %q and zero gh calls", err, got, refusal)
			}
		})
	}

	t.Run("upstream remote outranks origin as gh's default", func(t *testing.T) {
		git("remote", "add", "upstream", "git@github.com:acme/app.git")
		defer git("remote", "remove", "upstream")
		_ = os.Remove(calls)
		if _, err := ghGuard(create, mapEnv(env), nil, nil, nil); err == nil || !strings.HasSuffix(err.Error(), refusal) {
			t.Fatalf("err=%v; want the refusal for the upstream remote", err)
		}
		git("config", "remote.origin.gh-resolved", "base")
		defer git("config", "--unset", "remote.origin.gh-resolved")
		if code, err := ghGuard(create, mapEnv(env), nil, nil, nil); err != nil || code != 0 {
			t.Fatalf("origin resolved as base: code=%d err=%v; want gh to run", code, err)
		}
	})
}
