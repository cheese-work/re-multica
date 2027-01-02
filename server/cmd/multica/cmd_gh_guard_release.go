package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/multica-ai/multica/server/internal/prtitle"
)

const tevoRepoPrefix = "https://github.com/tevo-studio/"
const tevoBaseHelp = "choose --base release/X.Y.Z or a branch with an open pull request into a release branch; only CI-only changes may target the default branch"

var tevoReleaseBranch = regexp.MustCompile(`^release/[0-9]+\.[0-9]+\.[0-9]+$`)

// Sync PRs use the actual default branch as their unqualified head. The
// static tracking-key check defers this case to the authenticated repo read.
func tevoSyncHeadCandidate(head, base string) bool {
	return head != "" && !strings.Contains(head, ":") &&
		!tevoTrackingKey.MatchString(head) && tevoReleaseBranch.MatchString(base)
}

type tevoPRBranches struct {
	BaseRefName       string
	HeadRefName       string
	HeadRefOid        string
	IsCrossRepository bool
}

func checkGHRemoteRules(args []string, getenv func(string) string, read func([]string) ([]byte, error)) error {
	if err := checkTevoReleaseBase(args, getenv, read); err != nil {
		return err
	}
	return checkGHReady(args, getenv, read)
}

func checkManagedGHRemoteRules(args []string, prefix ...string) error {
	if os.Getenv("MULTICA_GH_GUARD_DIR") == "" {
		return nil
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	executable, err := os.Executable()
	read := ghReadyReader(executable, nil, prefix)
	if err := checkTevoReleaseBase(args, os.Getenv, func(readArgs []string) ([]byte, error) {
		if err != nil {
			return nil, err
		}
		return read(readArgs)
	}); err != nil {
		return err
	}
	return checkManagedGHReady(args, prefix...)
}

func tevoDefaultBranch(repo string, read func([]string) ([]byte, error)) string {
	var data struct {
		NameWithOwner    string
		DefaultBranchRef struct{ Name string }
	}
	raw, err := read([]string{"repo", "view", repo, "--json", "nameWithOwner,defaultBranchRef"})
	if err != nil || json.Unmarshal(raw, &data) != nil || !strings.EqualFold(data.NameWithOwner, repo) {
		return ""
	}
	return data.DefaultBranchRef.Name
}

func checkTevoReleaseBase(args []string, getenv func(string) string, read func([]string) ([]byte, error)) error {
	call, err := prtitle.ParseGH(args)
	base, explicitBase := call.Flag("base")
	if call.Help || (call.Command != "create" && call.Command != "merge" && !(call.Command == "edit" && explicitBase)) {
		return nil
	}

	spec := ghPRRepoSpec(call, getenv)
	if call.Command != "create" && len(call.Args) == 1 && ghPRURLPattern.MatchString(call.Args[0]) {
		urlSpec := normalizeGHRepoSpec(call.Args[0])
		if _, explicitRepo := call.Flag("repo"); explicitRepo && spec != urlSpec &&
			(strings.HasPrefix(spec, tevoRepoPrefix) || strings.HasPrefix(urlSpec, tevoRepoPrefix)) {
			return errors.New("use either the pull request URL or --repo and a PR number to identify the pull request")
		}
		spec = urlSpec
	}
	if !strings.HasPrefix(spec, tevoRepoPrefix) {
		return nil
	}
	if err != nil {
		return err
	}

	repo := strings.TrimPrefix(spec, "https://github.com/")
	var head, comparisonHead string
	if call.Command == "create" {
		head, _ = call.Flag("head")
		comparisonHead = head
		if tevoSyncHeadCandidate(head, base) && tevoDefaultBranch(repo, read) != head {
			return errors.New("the PR head branch needs the tracking key unless it is the repository's default branch syncing into a release branch")
		}
	} else if call.Command == "merge" || !tevoReleaseBranch.MatchString(base) {
		view := append([]string{"pr", "view"}, call.Args...)
		_, explicitRepo := call.Flag("repo")
		if explicitRepo || (len(call.Args) == 1 && !ghPRURLPattern.MatchString(call.Args[0])) {
			view = append(view, "-R", repo)
		}
		view = append(view, "--json", "baseRefName,headRefName,headRefOid,isCrossRepository")
		raw, err := read(view)
		var pr tevoPRBranches
		if err != nil || json.Unmarshal(raw, &pr) != nil || pr.BaseRefName == "" || pr.HeadRefName == "" {
			return errors.New("could not verify the pull request's branches on GitHub")
		}
		head, comparisonHead = pr.HeadRefName, pr.HeadRefOid
		if call.Command == "merge" {
			base = pr.BaseRefName
		}
	}

	if tevoReleaseBranch.MatchString(base) {
		if call.Command == "create" && tevoReleaseBranch.MatchString(head) {
			return errors.New("the PR head branch must contain one matching RC tracking key")
		}
		return nil
	}
	if base != "" || tevoReleaseBranch.MatchString(head) {
		defaultBranch := tevoDefaultBranch(repo, read)
		if tevoReleaseBranch.MatchString(head) && (base == "" || base == defaultBranch) {
			return tevoBaseRefusal(repo, "a person must handle a release pull request into the default branch", read)
		}
		if base == defaultBranch && comparisonHead != "" {
			if tevoCIOnly(repo, base, comparisonHead, read) {
				return nil
			}
		}
		if defaultBranch == "" || base == defaultBranch || base == head ||
			(call.Command == "create" && tevoReleaseBranch.MatchString(head)) {
			return tevoBaseRefusal(repo, tevoBaseHelp, read)
		}
		var lower []tevoPRBranches
		raw, err := read([]string{"pr", "list", "-R", repo, "--state", "open", "--head", base, "--limit", "100",
			"--json", "baseRefName,headRefName,isCrossRepository"})
		if err == nil && json.Unmarshal(raw, &lower) == nil {
			for _, pr := range lower {
				if !pr.IsCrossRepository && pr.HeadRefName == base && tevoReleaseBranch.MatchString(pr.BaseRefName) {
					return nil
				}
			}
		}
	}
	return tevoBaseRefusal(repo, tevoBaseHelp, read)
}

// Compare the actual PR head against the requested base. In particular, the
// files listed on an existing PR still describe its old base before a retarget.
func tevoCIOnly(repo, base, head string, read func([]string) ([]byte, error)) bool {
	endpoint := "repos/" + repo + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head) + "?per_page=1"
	raw, err := read([]string{"api", "--hostname", "github.com", endpoint})
	var comparison struct {
		Files []struct {
			Filename         string
			PreviousFilename string `json:"previous_filename"`
			Status           string
		}
	}
	// GitHub returns at most 300 changed files, all on the first page.
	if err != nil || json.Unmarshal(raw, &comparison) != nil || len(comparison.Files) >= 300 {
		return false
	}
	hasCI := false
	for _, file := range comparison.Files {
		if !tevoCICompanion(file.Filename) ||
			(file.Status == "renamed" && file.PreviousFilename == "") ||
			(file.PreviousFilename != "" && !tevoCICompanion(file.PreviousFilename)) {
			return false
		}
		hasCI = hasCI || strings.HasPrefix(file.Filename, ".github/") || strings.HasPrefix(file.PreviousFilename, ".github/")
	}
	return hasCI
}

func tevoCICompanion(name string) bool {
	switch path.Base(name) {
	case "gradlew", "gradlew.bat", "gradle.properties", "gradle-wrapper.properties", "libs.versions.toml":
		return false
	}
	if strings.HasSuffix(name, ".gradle") || strings.HasSuffix(name, ".gradle.kts") {
		return false
	}
	if name == "GITHUB_WORKFLOWS_README.md" {
		return true
	}
	for _, dir := range []string{".github/", "tests/", "tools/", "evidence/", "scripts/", "docs/ci/"} {
		if strings.HasPrefix(name, dir) {
			return true
		}
	}
	return false
}

func tevoBaseRefusal(repo, reason string, read func([]string) ([]byte, error)) error {
	raw, err := read([]string{"api", "--hostname", "github.com", "--paginate", "--slurp", "repos/" + repo + "/branches?per_page=100"})
	var pages [][]struct{ Name string }
	if err != nil || json.Unmarshal(raw, &pages) != nil || len(pages) == 0 {
		return fmt.Errorf("%s: %s. Could not list release branches on GitHub", repo, reason)
	}
	var releases []string
	for _, page := range pages {
		for _, branch := range page {
			if tevoReleaseBranch.MatchString(branch.Name) {
				releases = append(releases, branch.Name)
			}
		}
	}
	if len(releases) == 0 {
		return fmt.Errorf("%s: %s. The repository has no release/X.Y.Z branch", repo, reason)
	}
	slices.Sort(releases)
	return fmt.Errorf("%s: %s. Available release branches: %s", repo, reason, strings.Join(slices.Compact(releases), ", "))
}
