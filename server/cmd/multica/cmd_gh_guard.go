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

	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/internal/prtitle"
	"github.com/multica-ai/multica/server/internal/repoleak"
	"github.com/multica-ai/multica/server/pkg/agent"
)

// ghGuardCmd backs the daemon's `gh` shim. Before gh contacts GitHub it
// refuses `gh pr create` on a branch that adds an agent PR rule to the
// repository's workflows and, with MULTICA_GH_GUARD_TITLES=required (the
// daemon default), a PR title that is not a conventional type(scope): subject
// header with exactly one [squash] or [merge].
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
	if err := checkGHRules(args, getenv); err != nil {
		return 0, err
	}
	gh, err := findRealGH(getenv("PATH"), getenv("MULTICA_GH_GUARD_DIR"))
	if err != nil {
		return 0, err
	}
	c := exec.Command(gh, args...)
	c.Stdin, c.Stdout, c.Stderr = stdin, stdout, stderr
	return runExitCode(c)
}

// checkGHRules applies the agent PR rules to gh arguments before gh contacts
// GitHub: with MULTICA_GH_GUARD_TITLES=required, exactly one [squash] or
// [merge] in a PR title, and on `gh pr create`, no agent PR rule added to the
// repository's workflows.
func checkGHRules(args []string, getenv func(string) string) error {
	refuse := func(err error) error {
		return fmt.Errorf("multica stopped gh before it contacted GitHub: %w", err)
	}
	if reason := ciguard.CheckArgs(append([]string{"gh"}, args...)); reason != "" {
		return refuse(errors.New(reason))
	}
	if strings.EqualFold(getenv("MULTICA_GH_GUARD_TITLES"), "required") {
		if err := prtitle.CheckGH(args); err != nil {
			return refuse(err)
		}
	}
	// Help does not skip this: a misread help flag must not open a PR.
	if c, _ := prtitle.ParseGH(args); c.Command == "create" {
		if err := checkWorkflows(c); err != nil {
			return refuse(err)
		}
	}
	return nil
}

// checkManagedGH applies the same rules on the managed gh entry points
// (`multica gh`, `multica repo gh-proxy` behind MULTICA_GH_PATH, and the warm
// gh relay), which run gh without the PATH shim. The daemon marks a task whose
// gh guard is on with MULTICA_GH_GUARD_DIR; without it (MULTICA_GH_GUARD=off on
// the daemon, or no task) the entry points behave as before.
func checkManagedGH(args []string, getenv func(string) string) error {
	if strings.TrimSpace(getenv("MULTICA_GH_GUARD_DIR")) == "" {
		return nil
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	return checkGHRules(args, getenv)
}

// runGHRelayHelper is the warm gh relay (`multica __multica-gh-relay <gh>
// args...`) with the agent PR rules checked before the token is read.
func runGHRelayHelper(args []string, stderr io.Writer) int {
	if len(args) > 1 {
		if err := checkManagedGH(args[1:], os.Getenv); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	return agent.RunGHRelay(args)
}

// checkWorkflows compares the workflow and action files of every head gh may
// use (the local and origin branch named by --head, else HEAD and its
// upstream) with their merge base against the PR base: --base, else gh's
// branch.<head>.gh-merge-base, else origin/HEAD. Git runs from the repo root.
func checkWorkflows(c prtitle.Call) error {
	root, err := gitOutput("", "rev-parse", "--show-toplevel")
	if err != nil {
		return errors.New("run gh pr create inside the repository checkout so Multica can check its workflows")
	}
	root = strings.TrimSpace(root)
	branch, _ := gitOutput(root, "symbolic-ref", "--short", "-q", "HEAD")
	heads := []string{resolveRef(root, "HEAD"), resolveRef(root, "HEAD@{upstream}")}
	if h, ok := c.Flag("head"); ok {
		branch = h[strings.LastIndex(h, ":")+1:]
		heads = []string{resolveRef(root, "refs/heads/"+branch), resolveRef(root, "refs/remotes/origin/"+branch)}
		if heads[0] == "" && heads[1] == "" {
			return fmt.Errorf("--head %s is not a local or origin branch: fetch it so Multica can check its workflows", h)
		}
	}
	b, ok := c.Flag("base")
	if !ok {
		b, _ = gitOutput(root, "config", "--get", "branch."+strings.TrimSpace(branch)+".gh-merge-base")
		b, ok = strings.TrimSpace(b), strings.TrimSpace(b) != ""
	}
	base := resolveRef(root, "refs/remotes/origin/HEAD")
	if ok {
		base = resolveRef(root, "refs/remotes/origin/"+b, "refs/heads/"+b)
	}
	if base == "" {
		return errors.New("cannot tell the PR base branch: pass --base <branch> (fetched from origin) or run `git remote set-head origin --auto`")
	}
	for _, head := range heads {
		if head == "" {
			continue
		}
		files, err := workflowFiles(root, base, head)
		if err == nil {
			err = repoleak.Check(files)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// workflowFiles reads each workflow and action file head adds or modifies
// since its merge base with base, at both ends. Paths are NUL-delimited.
func workflowFiles(root, base, head string) ([]repoleak.File, error) {
	mb, err := gitOutput(root, "merge-base", base, head)
	if err != nil {
		return nil, fmt.Errorf("no merge base between the PR base and head: %w", err)
	}
	mb = strings.TrimSpace(mb)
	names, err := gitOutput(root, "diff", "-z", "--name-status", "--no-renames", mb, head, "--", ".github/workflows", ".github/actions")
	if err != nil {
		return nil, fmt.Errorf("git diff: %w", err)
	}
	var files []repoleak.File
	fields := strings.Split(strings.TrimSuffix(names, "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		status, file := fields[i], fields[i+1]
		if status == "D" || !repoleak.Guarded(file) {
			continue
		}
		f := repoleak.File{Path: file, InBase: status != "A"}
		if f.Head, err = gitOutput(root, "show", head+":"+file); err == nil && f.InBase {
			f.Base, err = gitOutput(root, "show", mb+":"+file)
		}
		if err != nil {
			return nil, fmt.Errorf("git show %s: %w", file, err)
		}
		files = append(files, f)
	}
	return files, nil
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
	return findRealTool("gh", pathList, guardDir)
}

// findRealTool returns the first executable name on PATH outside the guard
// directory, so a shim never runs itself again.
func findRealTool(name, pathList, guardDir string) (string, error) {
	if runtime.GOOS == "windows" {
		name += ".exe"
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
	return "", fmt.Errorf("%s not found on PATH outside the Multica gh guard", name)
}
