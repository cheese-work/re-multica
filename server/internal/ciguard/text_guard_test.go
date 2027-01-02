package ciguard

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestGitHubTextGuardUnavailable(t *testing.T) {
	t.Setenv(GitHubTextGuardPathEnv, filepath.Join(t.TempDir(), "missing.py"))
	t.Setenv("GH_REPO", "")
	t.Setenv("GH_HOST", "")
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"remote", "add", "origin", "https://github.com/tevo-studio/example.git"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git fixture: %v: %s", err, out)
		}
	}
	for _, tc := range []struct {
		command string
		refuse  bool
	}{
		{`git commit -m "Improve search"`, true},
		{`git -C . commit -m "Improve search"`, true},
		{`gh pr edit 1 --title "Improve search"`, true},
		{`gh -R tevo-studio/example issue comment 1 --body "Thanks"`, true},
		{`GH_REPO=tevo-studio/example gh release edit v1 --notes "Fix search"`, true},
		{`gh api repos/tevo-studio/example/pulls/1 -X PATCH -f title="Improve search"`, true},
		{`gh api repos/{owner}/{repo}/issues/1 -X PATCH -f title="Improve search"`, true},
		{`bash -c 'gh pr create -R tevo-studio/example --title "Improve search"'`, true},
		{`gh pr edit 1 --title "https://github.com/other-org/example/pull/2"`, true},
		{`gh pr create -R other-org/example --title "Improve search"`, false},
		{`gh api repos/other-org/example/issues/1 -X PATCH -f title="Improve search"`, false},
		{`gh api repos/tevo-studio/example/issues/1 --method GET`, false},
		{`gh pr view -R tevo-studio/example 1`, false},
		{`echo 'gh pr create -R tevo-studio/example'`, false},
	} {
		t.Run(tc.command, func(t *testing.T) {
			if got := CheckGitHubText(tc.command, dir); (got == textGuardUnavailable) != tc.refuse {
				t.Fatalf("got %q, want unavailable refusal %v", got, tc.refuse)
			}
		})
	}
}
