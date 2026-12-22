package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	ghGuardReposEnv    = "MULTICA_GH_GUARD_REPOS"
)

// ghGuardRepos lists the task's workspace repo URLs and project github_repo
// URLs, one per line, so the guard can refuse PRs into an upstream whose
// <repo>-fork is among them.
func ghGuardRepos(repos []RepoData, resources []ProjectResourceData) string {
	var urls []string
	for _, r := range repos {
		urls = append(urls, r.URL)
	}
	for _, r := range resources {
		var ref struct {
			URL string `json:"url"`
		}
		if r.ResourceType == "github_repo" && json.Unmarshal(r.ResourceRef, &ref) == nil {
			urls = append(urls, ref.URL)
		}
	}
	urls = slices.DeleteFunc(urls, func(u string) bool { return strings.TrimSpace(u) == "" })
	return strings.Join(urls, "\n")
}

// configureGHGuard puts a `gh` shim running `multica gh-guard` first on the
// task PATH unless MULTICA_GH_GUARD=off. Before gh contacts GitHub, the guard
// refuses a PR into an upstream whose <repo>-fork is one of repos (newline
// separated), `gh pr create` on a branch that adds an agent PR rule to the
// repository's workflows and, unless MULTICA_PR_TITLE_STRATEGY=off, a PR
// title without exactly one [squash] or [merge]. Agent rules live in Multica,
// not in every target repository.
func configureGHGuard(env map[string]string, dir, repos string) error {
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
	if !strings.EqualFold(strings.TrimSpace(os.Getenv(prTitleStrategyEnv)), "off") {
		env[ghGuardTitlesEnv] = "required"
	}
	env[ghGuardDirEnv] = dir
	if repos != "" {
		env[ghGuardReposEnv] = repos
	}
	env["PATH"] = dir + string(os.PathListSeparator) + env["PATH"]
	return nil
}
