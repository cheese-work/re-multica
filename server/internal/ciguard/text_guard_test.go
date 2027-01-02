package ciguard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

func TestGitHubTextGuardCommandForms(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("Python policy fixture requires python3")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.py")
	policy := `import json
import sys
command = json.load(sys.stdin)["tool_input"]["command"]
if "tevo-studio/example" in command and "SAMPLE-42" in command:
    sys.exit(2)
`
	if err := os.WriteFile(path, []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_HOST", "")
	t.Setenv("GH_REPO", "")
	const edit = `pr edit 1 -R tevo-studio/example --title SAMPLE-42`
	for _, command := range []string{
		"env -u X gh " + edit,
		"nice -n 5 gh " + edit,
		"sudo -E gh " + edit,
		"stdbuf -oL gh " + edit,
		`echo 1 | xargs -I{} gh pr comment {} -R tevo-studio/example --body SAMPLE-42`,
		"$GH " + edit,
		"$(which gh) " + edit,
		`GH="$MULTICA_GH_PATH"; "$GH" ` + edit,
		"gh pr -R tevo-studio/example edit 1 --title SAMPLE-42",
		`echo "$(gh ` + edit + `)"`,
	} {
		t.Run(command, func(t *testing.T) {
			t.Setenv(GitHubTextGuardPathEnv, path)
			if got := CheckGitHubText(command, dir); !strings.Contains(got, "refused this write") {
				t.Errorf("configured policy returned %q, want refusal", got)
			}
			t.Setenv(GitHubTextGuardPathEnv, filepath.Join(dir, "missing.py"))
			if got := CheckGitHubText(command, dir); got != textGuardUnavailable {
				t.Errorf("missing policy returned %q, want unavailable refusal", got)
			}
			control := strings.ReplaceAll(command, "tevo-studio/example", "other-org/example")
			for _, guard := range []string{path, ""} {
				t.Setenv(GitHubTextGuardPathEnv, guard)
				if got := CheckGitHubText(control, dir); got != "" {
					t.Errorf("other-owner control returned %q, want allow", got)
				}
			}
		})
	}
}
