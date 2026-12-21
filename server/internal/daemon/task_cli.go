package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func configureTaskCLIEnvironment(env map[string]string) error {
	selfBin, err := resolveSelfExecutable()
	if err != nil {
		return fmt.Errorf("resolve task Multica CLI: %w", err)
	}
	// Login shell startup files can reorder PATH after the provider starts.
	// Keep an explicit executable for the commands in the runtime brief.
	env["MULTICA_CLI_PATH"] = selfBin
	env["PATH"] = filepath.Dir(selfBin) + string(os.PathListSeparator) + os.Getenv("PATH")
	return nil
}

const (
	prTitleStrategyEnv = "MULTICA_PR_TITLE_STRATEGY"
	ghGuardEnv         = "MULTICA_GH_GUARD"
	ghGuardDirEnv      = "MULTICA_GH_GUARD_DIR"
	ghGuardTitlesEnv   = "MULTICA_GH_GUARD_TITLES"
)

// configureGHGuard puts a `gh` shim first on the task PATH unless the daemon
// runs with MULTICA_GH_GUARD=off. The shim runs `multica gh-guard`, which
// refuses `gh pr create` on a branch that adds an agent PR rule to the
// repository's workflows and, with MULTICA_PR_TITLE_STRATEGY=required, a PR
// title without exactly one [squash] or [merge], before gh contacts GitHub.
// Agent rules are kept in Multica instead of in every target repository.
// It guides agents; it is not a security boundary.
func configureGHGuard(env map[string]string, dir string) error {
	if strings.EqualFold(strings.TrimSpace(os.Getenv(ghGuardEnv)), "off") {
		return nil
	}
	cli := env["MULTICA_CLI_PATH"]
	if cli == "" {
		return fmt.Errorf("gh guard: the task Multica CLI is not set (set %s=off to run without it)", ghGuardEnv)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create gh guard: %w", err)
	}
	// A POSIX script for shells, Git Bash included; gh.cmd for Windows shells.
	shims := map[string]string{
		"gh": "#!/bin/sh\nexec '" + strings.ReplaceAll(cli, "'", `'\''`) + "' gh-guard -- \"$@\"\n",
	}
	if runtime.GOOS == "windows" {
		shims["gh.cmd"] = "@\"" + strings.ReplaceAll(cli, "%", "%%") + "\" gh-guard -- %*\r\n"
	}
	for name, body := range shims {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
			return fmt.Errorf("write gh guard: %w", err)
		}
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv(prTitleStrategyEnv)), "required") {
		env[ghGuardTitlesEnv] = "required"
	}
	env[ghGuardDirEnv] = dir
	env["PATH"] = dir + string(os.PathListSeparator) + env["PATH"]
	return nil
}
