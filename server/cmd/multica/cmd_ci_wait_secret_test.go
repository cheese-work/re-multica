package main

import (
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/cli"
)

func syntheticToken() string {
	body := "aB7cD8eF9gH0iJ1kL2mN3oP4qR5sT6"
	n, suffix := crc32.ChecksumIEEE([]byte(body)), ""
	for range 6 {
		suffix = string("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"[n%62]) + suffix
		n /= 62
	}
	return "gh" + "p_" + body + suffix
}

func secretRepo(t *testing.T) (string, func(...string) string, func(string)) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		out, err := c.Output()
		if err != nil {
			t.Fatal("fixture git failed", args[0])
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("commit", "--allow-empty", "-qm", "base")
	git("remote", "add", "origin", "https://example.invalid/repo")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	stage := func(text string) {
		c := exec.Command("git", "-C", dir, "hash-object", "-w", "--stdin")
		c.Stdin = strings.NewReader(text)
		out, err := c.Output()
		if err != nil {
			t.Fatal("fixture blob failed")
		}
		git("update-index", "--add", "--cacheinfo", "100644", strings.TrimSpace(string(out)), "sample.txt")
	}
	return dir, git, stage
}

func secretInput(dir, command string) string {
	data, _ := json.Marshal(map[string]any{"cwd": dir, "tool_name": "Bash", "tool_input": map[string]string{"command": command}})
	return string(data)
}

func TestCIWaitHookSecretBoundary(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	dir, _, stage := secretRepo(t)
	stage(syntheticToken())
	out := runCIWaitHook(t, secretInput(dir, "git commit -qm fixture"))
	if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "github-token") {
		t.Fatal("secret commit was not denied with rule metadata")
	}
	if strings.Contains(out, syntheticToken()) {
		t.Fatal("matched text leaked")
	}
}

func TestCIWaitHookSecretCases(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	dir, git, stage := secretRepo(t)
	check := func(command string, deny bool) {
		t.Helper()
		out := runCIWaitHook(t, secretInput(dir, command))
		if strings.Contains(out, `"permissionDecision":"deny"`) != deny {
			t.Fatalf("unexpected decision for %q", command)
		}
		if strings.Contains(out, syntheticToken()) {
			t.Fatal("matched text leaked")
		}
	}
	for _, c := range []string{"git --no-pager log", "git -c k=v status", "cat <<'EOF'\nit's fine\nEOF", "echo git push", "git commit -qm 'message with spaces'", "git commit -m x 2>&1", "git commit -m x > output.log"} {
		check(c, false)
	}
	branch := git("branch", "--show-current")
	git("config", "branch."+branch+".remote", "origin")
	for _, c := range []string{"git push -q", "git push origin HEAD:main 2>&1 | tail"} {
		check(c, false)
	}
	stage(syntheticToken()[:34] + "000000")
	check("git commit -qm control", false)
	stage(syntheticToken())
	git("config", "color.ui", "always")
	for _, c := range []string{"git commit -qm x", "git commit -m x 2>&1", "git -C . commit -m x", "cd . && git commit -m x", "bash -c 'git commit -m x'", "cat <<'EOF'\nit's fine\nEOF\ngit commit -m x"} {
		check(c, true)
	}
	git("commit", "-qm", "secret fixture")
	check("git push -q origin HEAD:main 2>&1 | tail", true)
	stage("clean")
	git("commit", "-qm", "removed")
	check("git push origin HEAD:main", true)
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	check("git push -q", false)
	check("git commit -qm clean", false)
	for _, kind := range []string{"RSA PRIVATE KEY", "PRIVATE KEY", "OPENSSH PRIVATE KEY", "EC PRIVATE KEY"} {
		stage("-----BEGIN " + kind + "-----")
		check("git commit -qm key", true)
	}
	stage("github_" + "pat_" + strings.Repeat("aB7", 27) + "Z")
	check("git commit -qm fine", true)
	stage(syntheticToken())
	git("config", "core.attributesfile", "attributes")
	if err := os.WriteFile(filepath.Join(dir, "attributes"), []byte("*.txt -diff\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check("git commit -qm binary", true)
	git("commit", "-qm", "binary")
	check("git push origin HEAD:main", true)
}

func TestCIWaitHookSecretMerges(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	for _, old := range []bool{true, false} {
		t.Run(fmt.Sprint(old), func(t *testing.T) {
			dir, git, stage := secretRepo(t)
			commit := func(message string, parents ...string) string {
				args := []string{"commit-tree", git("write-tree"), "-m", message}
				for _, p := range parents {
					args = append(args, "-p", p)
				}
				return git(args...)
			}
			stage("base")
			base := commit("base", git("rev-parse", "HEAD"))
			git("update-ref", "refs/remotes/origin/main", base)
			if !old {
				stage("left")
			}
			left := commit("left", base)
			if old {
				stage(syntheticToken())
			} else {
				stage("right")
			}
			right := commit("right", base)
			if old {
				git("update-ref", "refs/remotes/origin/main", right)
			} else {
				stage(syntheticToken())
			}
			merged := commit("resolution", left, right)
			git("update-ref", "HEAD", merged)
			out := runCIWaitHook(t, secretInput(dir, "git push origin HEAD:main"))
			if strings.Contains(out, `"permissionDecision":"deny"`) == old {
				t.Fatal("wrong merge decision")
			}
			if strings.Contains(out, syntheticToken()) {
				t.Fatal("matched text leaked")
			}
		})
	}
}

func TestCIWaitHookSecretUnavailable(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	for _, command := range []string{"git commit -qm x", "git push unknown HEAD"} {
		out := runCIWaitHook(t, secretInput(t.TempDir(), command))
		if !strings.Contains(out, "scan unavailable") {
			t.Fatal("scan failure was silent")
		}
	}
}

// RC-841 review 8111494407: exercise the actual CLI-hook boundary before
// broadening command parsing, including the data each option would commit.
func TestCIWaitHookSecretReviewDelta(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	dir, git, stage := secretRepo(t)
	check := func(command string, deny bool) {
		t.Helper()
		out := runCIWaitHook(t, secretInput(dir, command))
		if strings.Contains(out, `"permissionDecision":"deny"`) != deny {
			t.Errorf("unexpected decision for %q", command)
		}
		if strings.Contains(out, syntheticToken()) {
			t.Fatal("matched text leaked")
		}
		if deny && !strings.Contains(out, "rule=") {
			t.Errorf("no finding for %q", command)
		}
	}
	commits := []string{"git commit --no-edit", "git commit --amend --no-edit", "git commit --amend -m x"}
	pushes := []string{"git push -f origin HEAD:main", "git push --force-with-lease=main:abcd origin HEAD:main", "git push --no-verify origin HEAD:main", "git push --tags origin"}
	shells := []string{"bash -lc 'git commit -m x'", "bash -cl 'git commit -m x'", "sh -ec 'git commit -m x'", "bash -l -c 'git commit -m x'"}
	branch := git("branch", "--show-current")
	git("config", "branch."+branch+".remote", "origin")
	for _, c := range append(append(commits, pushes...), shells...) {
		check(c, false)
	}
	for _, c := range []string{"git commit -am x", "git commit -qam x", "git commit --all --no-edit", "git push --delete origin main", "git push -d origin main"} {
		check(c, false)
	}
	stage(syntheticToken())
	for _, c := range append(commits, shells...) {
		check(c, true)
	}
	// No HEAD push: --tags must scan a commit reachable only from an annotated tag.
	git("commit", "-qm", "secret fixture")
	git("tag", "-a", "fixture-secret", "-m", "fixture tag")
	for _, c := range pushes {
		check(c, true)
	}
	secret := git("rev-parse", "HEAD")
	git("update-ref", "HEAD", "HEAD^")
	git("read-tree", "HEAD")
	check("git push --tags origin", true)
	check("git push -f origin HEAD:main", false)
	check("git push --delete origin fixture-secret", false)
	git("update-ref", "refs/remotes/origin/main", secret)
	check("git push --tags origin", false)
	// -a reads tracked worktree content rather than the staged version.
	stage("clean")
	git("commit", "-qm", "tracked")
	git("checkout-index", "-f", "-a")
	key := "-----BEGIN " + "PRIVATE KEY-----"
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte(key), 0600); err != nil {
		t.Fatal(err)
	}
	check("git commit --no-edit", false)
	for _, c := range []string{"git commit -am x", "git commit -qam x", "git commit --all --no-edit"} {
		check(c, true)
	}
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte("clean again"), 0600); err != nil {
		t.Fatal(err)
	}
	stage(syntheticToken()) // -a replaces this staged value with the clean tracked file.
	check("git commit -am x", false)
	// Added text beginning '++ ' must not be mistaken for a +++ patch header.
	stage("++ " + key)
	check("git commit -m plus", true)
}

func followupCheck(t *testing.T, dir, command string, deny bool) {
	t.Helper()
	out := runCIWaitHook(t, secretInput(dir, command))
	if strings.Contains(out, `"permissionDecision":"deny"`) != deny || (deny && !strings.Contains(out, "rule=")) {
		t.Errorf("unexpected guard decision for %q", command)
	}
	if strings.Contains(out, syntheticToken()) || strings.Contains(out, "-----BEGIN "+"PRIVATE KEY-----") {
		t.Fatal("matched text leaked")
	}
}

// RC-841 review 8112547883: moving published content adds no new secret.
func TestCIWaitHookSecretRename(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	for _, kind := range []string{"key", "token"} {
		for _, added := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/added=%t", kind, added), func(t *testing.T) {
				dir, git, stage := secretRepo(t)
				secret := syntheticToken()
				if kind == "key" {
					secret = "-----BEGIN " + "PRIVATE KEY-----"
				}
				content := secret + "\n" + strings.Repeat("unchanged fixture content\n", 20)
				stage(content)
				git("commit", "-qm", "published fixture")
				git("update-ref", "refs/remotes/origin/main", "HEAD")
				git("checkout-index", "-f", "-a")
				git("mv", "sample.txt", "moved.txt")
				if added {
					if err := os.WriteFile(filepath.Join(dir, "moved.txt"), []byte(content+syntheticToken()+"\n"), 0600); err != nil {
						t.Fatal(err)
					}
					git("add", "moved.txt")
				}
				followupCheck(t, dir, "git commit -m move", added)
				git("commit", "-qm", "move fixture")
				followupCheck(t, dir, "git push origin HEAD:main", added)
			})
		}
	}
}

// Producto follow-up to review 8111856256: actual pre-tool boundary controls.
func TestCIWaitHookFollowupOptions(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	dir, _, stage := secretRepo(t)
	commands := []string{"git commit --no-verify -m x", "git commit -n -m x", "git commit -S -m x", "git commit -qSfixture -m x", "git commit --gpg-sign=fixture -m x", "bash -c -l 'git commit -m x'", "bash -c -e 'git commit -m x'", "bash -c -- 'git commit -m x'"}
	for _, c := range commands {
		followupCheck(t, dir, c, false)
	}
	stage(syntheticToken())
	for _, c := range commands {
		followupCheck(t, dir, c, true)
	}
}

func TestCIWaitHookFollowupMergeCommit(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	dir, git, stage := secretRepo(t)
	commit := func(message string, parents ...string) string {
		args := []string{"commit-tree", git("write-tree"), "-m", message}
		for _, parent := range parents {
			args = append(args, "-p", parent)
		}
		return git(args...)
	}
	stage("base")
	base := commit("base", git("rev-parse", "HEAD"))
	stage("left")
	left := commit("left", base)
	key := "-----BEGIN " + "PRIVATE KEY-----"
	stage(key)
	right := commit("right", base)
	git("update-ref", "refs/remotes/origin/main", right)
	git("reset", "--hard", left)
	c := exec.Command("git", "-C", dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "merge", "--no-commit", right)
	// A real unresolved merge leaves MERGE_HEAD; never print conflict contents.
	if c.Run() == nil {
		t.Fatal("expected fixture conflict")
	}
	git("rev-parse", "--verify", "MERGE_HEAD")
	git("read-tree", right)
	followupCheck(t, dir, "git commit --no-edit", false)
	stage("new resolution\n" + syntheticToken() + "\n")
	followupCheck(t, dir, "git commit --no-edit", true)
	// Same rule and line in another file must not suppress a new finding.
	git("read-tree", right)
	git("update-index", "--add", "--cacheinfo", "100644", git("rev-parse", ":sample.txt"), "other.txt")
	followupCheck(t, dir, "git commit --no-edit", true)
}

func TestCIWaitHookFollowupTagBatch(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	dir, git, stage := secretRepo(t)
	var refs strings.Builder
	head := gitHead(t, dir)
	for i := range 1000 {
		fmt.Fprintf(&refs, "create refs/tags/fixture-%04d %s\n", i, head)
	}
	c := exec.Command("git", "-C", dir, "update-ref", "--stdin")
	c.Stdin = strings.NewReader(refs.String())
	if c.Run() != nil {
		t.Fatal("fixture refs failed")
	}
	followupCheck(t, dir, "git push --tags origin", false) // 1000 commit tags alone must fit the scan budget.
	stage("clean")
	tree := git("write-tree")
	blob := git("rev-parse", ":sample.txt")
	git("tag", "clean-tree", tree)
	git("tag", "clean-blob", blob)
	followupCheck(t, dir, "git push --tags origin", false)
	stage(syntheticToken())
	git("tag", "secret-tree", git("write-tree"))
	followupCheck(t, dir, "git push --tags origin", true)
	git("tag", "-d", "secret-tree")
	git("tag", "secret-blob", git("rev-parse", ":sample.txt"))
	followupCheck(t, dir, "git push --tags origin", true)
	// A blob already reachable from the remote is unchanged published history.
	old := git("commit-tree", git("write-tree"), "-p", gitHead(t, dir), "-m", "published")
	git("update-ref", "refs/remotes/origin/main", old)
	followupCheck(t, dir, "git push --tags origin", false)
}

func gitHead(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal("fixture HEAD failed")
	}
	return strings.TrimSpace(string(out))
}
