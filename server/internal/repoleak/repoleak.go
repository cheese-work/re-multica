// Package repoleak keeps agent pull request rules out of target repositories.
// Rules about how Multica agents title or merge pull requests live in Multica
// (the gh guard), so `gh pr create` refuses a branch whose workflow or action
// files add one, for example a [squash]/[merge] title check.
package repoleak

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

var (
	// ruleName matches agent PR rule workflows and actions by name.
	ruleName = regexp.MustCompile(`(?i)pr-title-strategy|merge-admission`)
	// titleMarker matches a complete strategy marker, also escaped or as a
	// regex alternation: [squash], \[merge\], \[(squash|merge)\],
	// \\[ *(?:squash|merge|rebase) *\\]. A list such as [merge, rebase] does not.
	titleMarker = regexp.MustCompile(`(?i)\\*\[[ *]*\(?(?:\?:)?\s*(?:squash|merge|rebase)(?:\s*\|\s*(?:squash|merge|rebase))*\s*\)?[ *]*\\*\]`)
	// titleRef matches a file reading a pull request title.
	titleRef = regexp.MustCompile(`(?i)pull_request\.title|pr[_-]?title|inputs\.title|\.title\b|[{,]\s*title\s*[},]|\btitle\s*[:=]`)
)

// File is a workflow or action file as the PR base and head hold it.
type File struct {
	Path   string // repository-relative, slash-separated
	InBase bool   // the file exists at the merge base
	Base   string // content at the merge base
	Head   string // content at the PR head
}

// Guarded reports whether path is a GitHub workflow or action file.
func Guarded(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	return (ext == ".yml" || ext == ".yaml") &&
		(strings.HasPrefix(p, ".github/workflows/") || strings.HasPrefix(p, ".github/actions/"))
}

// Check refuses a file that holds an agent PR rule at the head but not at
// the base: a name such as pr-title-strategy, or a strategy marker in a file
// that reads a PR title. Comparing whole files catches a rule switched on
// by an unrelated line, and lets removals and pre-existing rules pass.
func Check(files []File) error {
	for _, f := range files {
		if !Guarded(f.Path) {
			continue
		}
		if found := rule(f.Path, f.Head); found != "" && (!f.InBase || rule(f.Path, f.Base) == "") {
			return fmt.Errorf("%s adds an agent pull request rule (%q); agent rules belong in Multica's gh guard (server/internal/prtitle), not in a target repository's workflows: drop the change", f.Path, found)
		}
	}
	return nil
}

func rule(file, content string) string {
	if m := ruleName.FindString(path.Base(file)); m != "" {
		return m
	}
	if m := ruleName.FindString(content); m != "" {
		return m
	}
	if titleRef.MatchString(content) {
		return titleMarker.FindString(content)
	}
	return ""
}
