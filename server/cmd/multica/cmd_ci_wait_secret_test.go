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
