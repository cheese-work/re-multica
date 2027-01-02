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
const tevoBaseHelp = "choose --base release/X.Y.Z or a stack of open pull requests ending in a release branch; only CI-only changes may target the default branch"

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
	var defaultBranch string
	if base != "" || tevoReleaseBranch.MatchString(head) {
		defaultBranch = tevoDefaultBranch(repo, read)
		if tevoReleaseBranch.MatchString(head) && (base == "" || base == defaultBranch) {
			return tevoBaseRefusal(repo, defaultBranch, "a person must handle a release pull request into the default branch", read)
		}
		if base == defaultBranch && comparisonHead != "" {
			if tevoCIOnly(repo, base, comparisonHead, read) {
				return nil
			}
		}
		if defaultBranch == "" || base == defaultBranch || base == head ||
			(call.Command == "create" && tevoReleaseBranch.MatchString(head)) {
			return tevoBaseRefusal(repo, defaultBranch, tevoBaseHelp, read)
		}
		if tevoStackTargetsRelease(repo, head, base, defaultBranch, read) {
			return nil
		}
	}
	return tevoBaseRefusal(repo, defaultBranch, tevoBaseHelp, read)
}

// Each branch is queried once, even when GitHub returns a cycle or multiple PRs
// from the same head. A sync PR out of the default branch is not a stack layer.
func tevoStackTargetsRelease(repo, head, base, defaultBranch string, read func([]string) ([]byte, error)) bool {
	visited := map[string]bool{"": true, head: true, defaultBranch: true}
	pending := []string{base}
	for len(pending) > 0 {
		branch := pending[0]
		pending = pending[1:]
		if visited[branch] {
			continue
		}
		visited[branch] = true

		raw, err := read([]string{"pr", "list", "-R", repo, "--state", "open", "--head", branch, "--limit", "100",
			"--json", "baseRefName,headRefName,isCrossRepository"})
		var lower []tevoPRBranches
		if err != nil || json.Unmarshal(raw, &lower) != nil {
			continue
		}
		for _, pr := range lower {
			if pr.IsCrossRepository || pr.HeadRefName != branch {
				continue
			}
			if tevoReleaseBranch.MatchString(pr.BaseRefName) {
				return true
			}
			pending = append(pending, pr.BaseRefName)
		}
	}
	return false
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

func tevoBaseRefusal(repo, defaultBranch, reason string, read func([]string) ([]byte, error)) error {
	branches, err := tevoRefNames(repo, "branches", read)
	if err != nil {
		return fmt.Errorf("%s: %s. Could not list release branches on GitHub", repo, reason)
	}
	var releases []string
	for _, branch := range branches {
		if tevoReleaseBranch.MatchString(branch) {
			releases = append(releases, branch)
		}
	}
	if len(releases) == 0 {
		return fmt.Errorf("%s: %s. The repository has no release/X.Y.Z branch", repo, reason)
	}
	tags, err := tevoRefNames(repo, "tags", read)
	if defaultBranch == "" {
		defaultBranch = tevoDefaultBranch(repo, read)
	}
	if err != nil || defaultBranch == "" {
		return fmt.Errorf("%s: %s. Could not verify which release branches are available on GitHub", repo, reason)
	}

	slices.Sort(releases)
	var available []string
	for _, branch := range slices.Compact(releases) {
		version := strings.TrimPrefix(branch, "release/")
		if slices.Contains(tags, version) || slices.Contains(tags, "v"+version) {
			continue
		}
		raw, err := read([]string{"pr", "list", "-R", repo, "--state", "merged", "--base", defaultBranch, "--head", branch,
			"--limit", "100", "--json", "headRefName,isCrossRepository"})
		var prs []tevoPRBranches
		if err != nil || json.Unmarshal(raw, &prs) != nil || prs == nil {
			return fmt.Errorf("%s: %s. Could not verify which release branches are available on GitHub", repo, reason)
		}
		merged := slices.ContainsFunc(prs, func(pr tevoPRBranches) bool {
			return !pr.IsCrossRepository && pr.HeadRefName == branch
		})
		if !merged {
			available = append(available, branch)
		}
	}
	if len(available) == 0 {
		return fmt.Errorf("%s: %s. All release branches are tagged or merged", repo, reason)
	}
	return fmt.Errorf("%s: %s. Available release branches: %s", repo, reason, strings.Join(available, ", "))
}

func tevoRefNames(repo, kind string, read func([]string) ([]byte, error)) ([]string, error) {
	endpoint := "repos/" + repo + "/" + kind + "?per_page=100"
	raw, err := read([]string{"api", "--hostname", "github.com", "--paginate", "--slurp", endpoint})
	var pages [][]struct{ Name string }
	if err != nil || json.Unmarshal(raw, &pages) != nil || len(pages) == 0 {
		return nil, fmt.Errorf("could not list %s", kind)
	}
	var names []string
	for _, page := range pages {
		for _, ref := range page {
			names = append(names, ref.Name)
		}
	}
	return names, nil
}
