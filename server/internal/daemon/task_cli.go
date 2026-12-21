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
	ghGuardDirEnv      = "MULTICA_GH_GUARD_DIR"
)

// configurePRTitleGuard puts a `gh` shim first on the task PATH when the
// daemon runs with MULTICA_PR_TITLE_STRATEGY=required. The shim runs
// `multica gh-guard`, which refuses `gh pr create` and `gh pr edit --title`
// without exactly one [squash] or [merge] before gh contacts GitHub, so the
// rule covers every repository without a workflow file in any of them.
// It guides agents; it is not a security boundary.
func configurePRTitleGuard(env map[string]string, dir string) error {
	if !strings.EqualFold(strings.TrimSpace(os.Getenv(prTitleStrategyEnv)), "required") {
		return nil
	}
	cli := env["MULTICA_CLI_PATH"]
	if cli == "" {
		return fmt.Errorf("%s=required: the task Multica CLI is not set", prTitleStrategyEnv)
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
	env[ghGuardDirEnv] = dir
	env["PATH"] = dir + string(os.PathListSeparator) + env["PATH"]
	return nil
}
