package gitguard

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// git runs plain Git, as the user or a run would.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "protocol.file.allow=always"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s: %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
}

func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func newRepo(t *testing.T) string {
	t.Helper()
	dir := tempDir(t)
	git(t, dir, "init", "-b", "main")
	write(t, filepath.Join(dir, "file.txt"), "one\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-m", "one")
	return dir
}

func newWorktree(t *testing.T) (repo, worktree string) {
	t.Helper()
	repo, worktree = newRepo(t), filepath.Join(tempDir(t), "wt")
	git(t, repo, "worktree", "add", "-b", "task", worktree)
	return repo, worktree
}

func guarded(t *testing.T, dir string, opts Options, args ...string) (string, error) {
	t.Helper()
	cmd, finish, err := Command(dir, opts, args...)
	if err != nil {
		return "", err
	}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), errors.Join(err, finish())
}

// program returns a script that leaves a marker file, and that file.
func program(t *testing.T) (script, marker string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script")
	}
	dir := tempDir(t)
	script, marker = filepath.Join(dir, "program"), filepath.Join(dir, "marker")
	write(t, script, "#!/bin/sh\ntouch '"+marker+"'\n")
	return script, marker
}

func assertNotRun(t *testing.T, marker string) {
	t.Helper()
	if _, err := os.Lstat(marker); err == nil {
		t.Error("the planted program ran")
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	repo, worktree := newWorktree(t)
	got, err := Resolve(worktree)
	want := Repo{WorkTree: worktree, GitDir: filepath.Join(repo, ".git", "worktrees", "wt"), CommonDir: filepath.Join(repo, ".git"), Linked: true}
	if err != nil || got != want {
		t.Errorf("worktree: %+v, %v; want %+v", got, err, want)
	}
	got, err = Resolve(repo)
	if err != nil || got.GitDir != filepath.Join(repo, ".git") || got.Linked {
		t.Errorf("repository: %+v, %v", got, err)
	}
}

func TestResolveRefusesAForeignGitFile(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]func(t *testing.T, worktree string){
		"another repository": func(t *testing.T, worktree string) {
			write(t, filepath.Join(worktree, ".git"), "gitdir: "+filepath.Join(newRepo(t), ".git")+"\n")
		},
		"another worktree": func(t *testing.T, worktree string) {
			_, other := newWorktree(t)
			data, err := os.ReadFile(filepath.Join(other, ".git"))
			if err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(worktree, ".git"), string(data))
		},
		"entry with another repository": func(t *testing.T, worktree string) {
			write(t, filepath.Join(gitDirOf(t, worktree), "commondir"), filepath.Join(newRepo(t), ".git")+"\n")
		},
		"symlink": func(t *testing.T, worktree string) {
			target := filepath.Join(newRepo(t), ".git")
			if err := errors.Join(os.Remove(filepath.Join(worktree, ".git")), os.Symlink(target, filepath.Join(worktree, ".git"))); err != nil {
				t.Skip(err)
			}
		},
		"not a git file": func(t *testing.T, worktree string) {
			write(t, filepath.Join(worktree, ".git"), "hello\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, worktree := newWorktree(t)
			plant(t, worktree)
			if repo, err := Resolve(worktree); !errors.Is(err, ErrRefused) {
				t.Errorf("Resolve = %+v, %v; want a refusal", repo, err)
			}
		})
	}
}

func gitDirOf(t *testing.T, checkout string) string {
	t.Helper()
	repo, err := Resolve(checkout)
	if err != nil {
		t.Fatal(err)
	}
	return repo.GitDir
}

func TestCommandRefusesAnUnknownRepository(t *testing.T) {
	t.Parallel()
	_, worktree := newWorktree(t)
	opts := Options{TrustCommonDir: func(string) bool { return false }}
	if _, _, err := Command(worktree, opts, "status"); !errors.Is(err, ErrRefused) {
		t.Errorf("err = %v, want a refusal", err)
	}
}

// Every way a run can name a program in the files it controls.
func TestCommandIgnoresPlantedPrograms(t *testing.T) {
	t.Parallel()
	for _, linked := range []bool{true, false} {
		t.Run(map[bool]string{true: "linked", false: "isolated"}[linked], func(t *testing.T) {
			t.Parallel()
			script, marker := program(t)
			repo, dir := newWorktree(t)
			opts := Options{TrustCommonDir: func(common string) bool { return common == filepath.Join(repo, ".git") }}
			target := filepath.Join(gitDirOf(t, dir), "config.worktree")
			if linked {
				git(t, repo, "config", "extensions.worktreeConfig", "true")
			} else {
				dir, opts = repo, Options{}
				target = filepath.Join(repo, ".git", "config")
			}
			hooks := filepath.Join(filepath.Dir(script), "hooks")
			body, err := os.ReadFile(script)
			if err != nil {
				t.Fatal(err)
			}
			for _, hook := range []string{"pre-commit", "post-commit", "post-checkout", "reference-transaction", "post-index-change"} {
				write(t, filepath.Join(hooks, hook), string(body))
			}
			included := filepath.Join(filepath.Dir(script), "included")
			settings := "[core]\n\tfsmonitor = " + script + "\n\thooksPath = " + hooks + "\n\tpager = " + script + "\n\teditor = " + script +
				"\n[filter \"x\"]\n\tclean = " + script + "\n\tsmudge = " + script + "\n\tprocess = " + script +
				"\n[diff]\n\texternal = " + script + "\n[diff \"x\"]\n\ttextconv = " + script + "\n\tcommand = " + script +
				"\n[merge \"x\"]\n\tdriver = " + script + "\n[gpg]\n\tprogram = " + script + "\n[commit]\n\tgpgsign = false\n"
			write(t, included, settings)
			existing, _ := os.ReadFile(target)
			write(t, target, string(existing)+"[user]\n\tname = Run\n\temail = run@example.com\n"+settings+"[include]\n\tpath = "+included+"\n")
			write(t, filepath.Join(dir, ".gitattributes"), "* filter=x diff=x merge=x\n")
			write(t, filepath.Join(dir, "file.txt"), "two\n")

			for _, args := range [][]string{
				{"status", "--porcelain"}, {"diff"}, {"add", "-A"}, {"commit", "-m", "two"},
				{"checkout", "-b", "next"}, {"checkout", "HEAD~1", "--", "file.txt"}, {"log", "-p", "-1"},
			} {
				if out, err := guarded(t, dir, opts, args...); err != nil {
					t.Errorf("git %v: %s: %v", args, out, err)
				}
			}
			assertNotRun(t, marker)
			// Plain settings still count.
			if out, err := guarded(t, dir, opts, "log", "-1", "--format=%an"); err != nil || out != "Run" {
				t.Errorf("author = %q, %v; want the run's own name", out, err)
			}
		})
	}
}

// Git's own changes to the configuration reach the real files; a refused
// setting stays where it was and stays unused.
func TestCommandStoresConfigurationChanges(t *testing.T) {
	t.Parallel()
	remote := filepath.Join(tempDir(t), "remote.git")
	git(t, filepath.Dir(remote), "init", "--bare", "-b", "main", remote)
	dir := newRepo(t)
	git(t, dir, "remote", "add", "origin", remote)
	git(t, dir, "config", "alias.kept", "status")
	opts := Options{KnownRemote: func(url string) bool { return url == remote }}
	for _, args := range [][]string{{"push", "-u", "origin", "main"}, {"config", "user.name", "New"}} {
		if out, err := guarded(t, dir, opts, args...); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	for key, want := range map[string]string{
		"branch.main.remote": "origin", "branch.main.merge": "refs/heads/main", "user.name": "New",
		"alias.kept": "status", "remote.origin.url": remote, "core.bare": "false",
	} {
		if got := git(t, dir, "config", "--local", "--get", key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if out := git(t, dir, "config", "--local", "--list"); strings.Contains(out, "gitguard") {
		t.Errorf("the private directory leaked into the configuration:\n%s", out)
	}
}

func TestCommandDropsAnUnknownLocalRemote(t *testing.T) {
	t.Parallel()
	dir := newRepo(t)
	planted := newRepo(t)
	git(t, dir, "remote", "add", "origin", planted)
	if out, err := guarded(t, dir, Options{}, "fetch", "origin"); err == nil {
		t.Errorf("fetched from a repository the run chose: %s", out)
	}
}

func TestNetworkURL(t *testing.T) {
	t.Parallel()
	for url, want := range map[string]bool{
		"https://example.com/a.git": true, "ssh://git@example.com/a": true, "git@example.com:a/b.git": true,
		"/tmp/a": false, "../a": false, "file:///tmp/a": false, `C:\a`: false, "./x:y": false,
		"ext::sh -c x": false, "https::/x": false, "foo://x": false,
	} {
		if got := networkURL(url); got != want {
			t.Errorf("networkURL(%q) = %v, want %v", url, got, want)
		}
	}
}

func TestAllowedRefusesUnknownKeys(t *testing.T) {
	t.Parallel()
	for _, key := range []string{
		"core.fsmonitor", "core.hookspath", "core.sshcommand", "core.worktree", "core.attributesfile", "core.alternaterefscommand",
		"include.path", "includeif.gitdir:/.path", "extensions.worktreeconfig", "remote.origin.uploadpack", "remote.origin.vcs",
		"credential.helper", "url.x.insteadof", "http.proxy", "filter.x.clean", "submodule.x.update", "nodot",
	} {
		if allowed(entry{key: key, value: "x"}, true) {
			t.Errorf("%s must not reach git", key)
		}
	}
}

func TestSubmodules(t *testing.T) {
	t.Parallel()
	dir := newRepo(t)
	git(t, dir, "submodule", "add", newRepo(t), "sub")
	git(t, dir, "commit", "-m", "submodule")
	sub := filepath.Join(dir, "sub")
	if repo, err := Resolve(sub); err != nil || repo.GitDir != filepath.Join(dir, ".git", "modules", "sub") {
		t.Fatalf("Resolve(submodule) = %+v, %v", repo, err)
	}
	if n, err := DirtySubmodules(dir, Options{}); n != 0 || err != nil {
		t.Errorf("clean: %d, %v", n, err)
	}
	write(t, filepath.Join(sub, "file.txt"), "changed\n")
	if n, err := DirtySubmodules(dir, Options{}); n != 1 || err != nil {
		t.Errorf("changed: %d, %v", n, err)
	}
	if out, err := guarded(t, dir, Options{}, "add", "-A"); err != nil {
		t.Errorf("add with an ordinary submodule: %s: %v", out, err)
	}

	// The submodule of a linked worktree is not one itself.
	linked := filepath.Join(t.TempDir(), "linked")
	git(t, dir, "worktree", "add", linked)
	git(t, linked, "submodule", "update", "--init")
	write(t, filepath.Join(linked, "sub", "file.txt"), "changed\n")
	if n, err := DirtySubmodules(linked, Options{RequireLinked: true}); n != 1 || err != nil {
		t.Errorf("changed in a linked worktree: %d, %v", n, err)
	}
	if _, _, err := Command(dir, Options{RequireLinked: true}, "status"); !errors.Is(err, ErrRefused) {
		t.Errorf("a repository in place of a linked worktree: err = %v, want a refusal", err)
	}

	script, marker := program(t)
	git(t, sub, "config", "core.fsmonitor", script)
	if _, err := guarded(t, dir, Options{}, "status"); err != nil {
		t.Errorf("status: %v", err)
	}
	if _, err := guarded(t, dir, Options{}, "add", "-A"); !errors.Is(err, ErrRefused) {
		t.Errorf("add would start git in the submodule; err = %v, want a refusal", err)
	}
	assertNotRun(t, marker)
}

func TestPlantedLinks(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(tempDir(t), "outside")
	for _, name := range []string{"index.lock", "refs/heads/planted", "logs/HEAD", "objects/info", "info/exclude", "COMMIT_EDITMSG"} {
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			link := filepath.Join(dir, ".git", filepath.FromSlash(name))
			if err := os.RemoveAll(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, link); err != nil {
				t.Skip(err)
			}
			if _, _, err := Command(dir, Options{}, "status"); !errors.Is(err, ErrRefused) {
				t.Errorf("Command: %v, want a refusal", err)
			}
			if err := CheckRepository(filepath.Join(dir, ".git")); !errors.Is(err, ErrRefused) {
				t.Errorf("CheckRepository: %v, want a refusal", err)
			}
		})
	}
}

func TestFilesStayInTheGitDirectory(t *testing.T) {
	t.Parallel()
	dir, outside := newRepo(t), tempDir(t)
	target := filepath.Join(outside, "target")
	write(t, target, "original")
	gitDir := filepath.Join(dir, ".git")
	if err := errors.Join(os.Symlink(target, filepath.Join(gitDir, "mine")), os.Symlink(outside, filepath.Join(gitDir, "folder"))); err != nil {
		t.Skip(err)
	}
	if _, err := ReadFile(dir, "mine"); err == nil {
		t.Error("read through a link")
	}
	if err := WriteFile(dir, "mine", []byte("new"), 0o600); err != nil {
		t.Errorf("a link at the name itself is replaced: %v", err)
	}
	if got, err := ReadFile(dir, "mine"); err != nil || string(got) != "new" {
		t.Errorf("ReadFile = %q, %v", got, err)
	}
	if err := WriteFile(dir, "folder/target", []byte("new"), 0o600); err == nil {
		t.Error("wrote through a linked directory")
	}
	if err := RemoveFile(dir, "folder/target"); err == nil {
		t.Error("removed through a linked directory")
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "original" {
		t.Errorf("the outside file is now %q, %v", got, err)
	}
	if err := errors.Join(RemoveFile(dir, "mine"), RemoveFile(dir, "mine")); err != nil {
		t.Errorf("RemoveFile: %v", err)
	}
}

func TestHardenedEnvKeepsCallerConfiguration(t *testing.T) {
	t.Parallel()
	env := HardenedEnv([]string{"A=1", "GIT_DIR=/x", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=Me"})
	if slices.Contains(env, "GIT_DIR=/x") || !slices.Contains(env, "A=1") {
		t.Errorf("env = %v", env)
	}
	cmd := exec.Command("git", "config", "--get-regexp", `^(user\.name|core\.fsmonitor)$`)
	cmd.Dir = t.TempDir()
	cmd.Env = append(env, "PATH="+os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "user.name Me\ncore.fsmonitor false\n" {
		t.Errorf("config = %q, %v", out, err)
	}
}
