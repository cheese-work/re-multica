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
	if c, _ := prtitle.ParseGH(args); c.Command == "create" && !c.Help {
		changes, err := workflowChanges(c)
		if err == nil {
			err = repoleak.Check(changes)
		}
		if err != nil {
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

// workflowChanges lists the workflow and action files the PR head adds or
// modifies since it left the PR base, read from the repository root. Head is
// --head (a local or origin branch) or HEAD; base is --base or origin/HEAD.
func workflowChanges(c prtitle.Call) ([]repoleak.Change, error) {
	root, err := gitOutput("", "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, errors.New("run gh pr create inside the repository checkout so Multica can check its workflows")
	}
	root = strings.TrimSpace(root)
	head := "HEAD"
	if h, ok := c.Flag("head"); ok {
		branch := h[strings.LastIndex(h, ":")+1:]
		if head = resolveRef(root, "refs/heads/"+branch, "refs/remotes/origin/"+branch); head == "" {
			return nil, fmt.Errorf("--head %s is not a local or origin branch: fetch it so Multica can check its workflows", h)
		}
	}
	base := resolveRef(root, "refs/remotes/origin/HEAD")
	if b, ok := c.Flag("base"); ok {
		base = resolveRef(root, "refs/remotes/origin/"+b, "refs/heads/"+b)
	}
	if base == "" {
		return nil, errors.New("cannot tell the PR base branch: pass --base <branch> (fetched from origin) or run `git remote set-head origin --auto`")
	}
	span := base + "..." + head
	names, err := gitOutput(root, "diff", "-z", "--name-status", "--no-renames", span, "--", ".github/workflows", ".github/actions")
	if err != nil {
		return nil, fmt.Errorf("git diff %s: %w", span, err)
	}
	var changes []repoleak.Change
	fields := strings.Split(strings.TrimSuffix(names, "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		status, file := fields[i], fields[i+1]
		if status == "D" || !repoleak.Guarded(file) {
			continue
		}
		diff, err := gitOutput(root, "diff", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", span, "--", ":(literal)"+file)
		if err != nil {
			return nil, fmt.Errorf("git diff %s: %w", file, err)
		}
		content, err := gitOutput(root, "show", head+":"+file)
		if err != nil {
			return nil, fmt.Errorf("git show %s: %w", file, err)
		}
		change := repoleak.Change{Path: file, New: status == "A", Content: content}
		if _, hunks, ok := strings.Cut(diff, "\n@@"); ok {
			for _, line := range strings.Split(hunks, "\n") {
				if strings.HasPrefix(line, "+") {
					change.Added = append(change.Added, line[1:])
				}
			}
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func resolveRef(root string, refs ...string) string {
	for _, ref := range refs {
		if sha, err := gitOutput(root, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			return strings.TrimSpace(sha)
		}
	}
	return ""
}

func gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return string(out), err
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
