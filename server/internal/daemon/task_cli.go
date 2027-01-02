package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/pkg/agent"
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
	if path, ok := os.LookupEnv(ciguard.GitHubTextGuardPathEnv); ok {
		env[ciguard.GitHubTextGuardPathEnv] = path
	}
	return nil
}

const (
	prTitleStrategyEnv = "MULTICA_PR_TITLE_STRATEGY"
	ghGuardEnv         = "MULTICA_GH_GUARD"
	ghGuardDirEnv      = agent.GHGuardDirEnv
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
// task PATH unless MULTICA_GH_GUARD=off. dir may be shared by every task of
// the daemon: a constant PATH keeps warm-pooled sessions reusable, and the
// shim is published atomically so concurrent tasks never run a partial file.
// Before gh contacts GitHub, the guard refuses a PR into an upstream whose
// <repo>-fork is one of repos (newline separated), `gh pr create` on a branch that adds an agent PR rule to the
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
	shims := guardShims(cli, runtime.GOOS)
	for name, body := range shims {
		if err := writeGHGuardShim(filepath.Join(dir, name), body); err != nil {
			return err
		}
	}
	if !strings.EqualFold(strings.TrimSpace(os.Getenv(prTitleStrategyEnv)), "off") {
		env[ghGuardTitlesEnv] = "required"
	}
	env[ghGuardDirEnv] = dir
	if value, ok := os.LookupEnv(ciguard.AppScopeOrgEnv); ok {
		env[ciguard.AppScopeOrgEnv] = value
	}
	if repos != "" {
		env[ghGuardReposEnv] = repos
	}
	env["PATH"] = dir + string(os.PathListSeparator) + env["PATH"]
	return nil
}

// guardShims returns POSIX shims (Git Bash included; RC-330 adds the wait
// guard) and gh.cmd for Windows shells.
func guardShims(cli, goos string) map[string]string {
	posix := "#!/bin/sh\nexec '" + strings.ReplaceAll(cli, "'", `'\''`) + "' "
	shims := map[string]string{"gh": posix + "gh-guard -- \"$@\"\n"}
	for _, name := range []string{"sleep", "watch", "timeout"} {
		shims[name] = posix + "wait-guard -- " + name + " \"$@\"\n"
	}
	if goos == "windows" {
		shims["gh.cmd"] = "@\"" + strings.ReplaceAll(cli, "%", "%%") + "\" gh-guard -- %*\r\n"
	}
	return shims
}

// writeGHGuardShim publishes one shim through a rename, and leaves an
// identical shim untouched so running tasks keep executing the same file.
func writeGHGuardShim(path, body string) error {
	if existing, err := os.ReadFile(path); err == nil && string(existing) == body {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write gh guard: %w", err)
	}
	_, writeErr := tmp.WriteString(body)
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, closeErr, os.Chmod(tmp.Name(), 0o700)); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write gh guard: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("publish gh guard: %w", err)
	}
	return nil
}

// ghGuardDir is the daemon-wide gh guard directory, beside the upstream gh
// proxy shims; without a workspaces root it falls back to the task temp dir.
func (d *Daemon) ghGuardDir(taskTempDir string) string {
	if root := strings.TrimSpace(d.cfg.WorkspacesRoot); root != "" {
		return filepath.Join(root, ".multica-gh-guard")
	}
	return filepath.Join(taskTempDir, "gh-guard")
}
