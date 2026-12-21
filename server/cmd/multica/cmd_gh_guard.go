package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/prtitle"
	"github.com/multica-ai/multica/server/internal/repoleak"
)

// ghGuardCmd backs the `gh` shim the daemon puts first on a task's PATH. Before
// gh contacts GitHub it refuses `gh pr create` on a branch that adds an agent
// PR rule to the repository's workflows and, when the daemon runs with
// MULTICA_PR_TITLE_STRATEGY=required, a pull request title without exactly
// one [squash] or [merge]. Then it runs the real gh with the same arguments.
var ghGuardCmd = &cobra.Command{
	Use:                "gh-guard -- [gh arguments]",
	Short:              "Check pull requests against agent rules, then run gh",
	Hidden:             true,
	DisableFlagParsing: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		code, err := ghGuard(args, os.Getenv, os.Stdin, os.Stdout, os.Stderr)
		if err != nil {
			return err
		}
		if code != 0 {
			os.Exit(code)
		}
		return nil
	},
}

func init() {
	rootCmd.AddCommand(ghGuardCmd)
}

// ghGuard checks args, then runs the first gh on PATH outside the guard
// directory and returns its exit code.
func ghGuard(args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	refuse := func(err error) (int, error) {
		return 0, fmt.Errorf("multica stopped gh before it contacted GitHub: %w", err)
	}
	if strings.EqualFold(getenv("MULTICA_GH_GUARD_TITLES"), "required") {
		if err := prtitle.CheckGH(args); err != nil {
			return refuse(err)
		}
	}
	if prtitle.PRCommand(args) == "create" {
		base, _, err := prtitle.Flag(args, "base", 'B')
		if err != nil {
			return refuse(err)
		}
		diff, skipped := workflowDiff(base)
		if skipped != "" && stderr != nil {
			fmt.Fprintln(stderr, "multica: workflow rule check skipped: "+skipped)
		}
		if err := repoleak.Check(diff); err != nil {
			return refuse(err)
		}
	}
	gh, err := findRealGH(getenv("PATH"), getenv("MULTICA_GH_GUARD_DIR"))
	if err != nil {
		return 0, err
	}
	c := exec.Command(gh, args...)
	c.Stdin, c.Stdout, c.Stderr = stdin, stdout, stderr
	if err := c.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return 0, err
	}
	return 0, nil
}

// workflowDiff returns what the current branch changes in workflow and action
// files since it left base (the --base branch, else origin's default branch),
// or why it could not tell.
func workflowDiff(base string) (diff, skipped string) {
	refs := []string{"refs/remotes/origin/HEAD"}
	if base != "" {
		refs = []string{"refs/remotes/origin/" + base, base}
	}
	for _, ref := range refs {
		if exec.Command("git", "rev-parse", "--verify", "--quiet", ref+"^{commit}").Run() != nil {
			continue
		}
		out, err := exec.Command("git", "diff", "-U0", "--no-color", "--no-ext-diff", "--no-renames",
			"--src-prefix=a/", "--dst-prefix=b/", ref+"...HEAD", "--", ".github/workflows", ".github/actions").Output()
		if err != nil {
			return "", "git diff " + ref + "...HEAD: " + err.Error()
		}
		return string(out), ""
	}
	return "", "base branch not found in the current directory's git repository"
}

// findRealGH skips guardDir, which holds the shim that called us.
func findRealGH(pathList, guardDir string) (string, error) {
	name := "gh"
	if runtime.GOOS == "windows" {
		name = "gh.exe"
	}
	guard, _ := os.Stat(guardDir)
	for _, dir := range filepath.SplitList(pathList) {
		if dir == "" {
			continue
		}
		if info, err := os.Stat(dir); err != nil || (guard != nil && os.SameFile(info, guard)) {
			continue
		}
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0o111 != 0) {
			return path, nil
		}
	}
	return "", errors.New("gh not found on PATH outside the Multica gh guard")
}
