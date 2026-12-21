package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/prtitle"
)

// ghGuardCmd backs the `gh` shim the daemon puts first on a task's PATH when
// MULTICA_PR_TITLE_STRATEGY=required: it refuses a pull request title without
// exactly one [squash] or [merge] before gh contacts GitHub, then runs the
// real gh with the same arguments.
var ghGuardCmd = &cobra.Command{
	Use:                "gh-guard -- [gh arguments]",
	Short:              "Check pull request titles, then run gh",
	Hidden:             true,
	DisableFlagParsing: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		code, err := ghGuard(args, os.Getenv("PATH"), os.Getenv("MULTICA_GH_GUARD_DIR"), os.Stdin, os.Stdout, os.Stderr)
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

// ghGuard checks args, then runs the first gh on pathList outside guardDir
// and returns its exit code.
func ghGuard(args []string, pathList, guardDir string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if err := prtitle.CheckGH(args); err != nil {
		return 0, fmt.Errorf("multica stopped gh before it contacted GitHub: %w", err)
	}
	gh, err := findRealGH(pathList, guardDir)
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
