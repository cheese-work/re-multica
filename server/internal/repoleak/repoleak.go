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
	title       = regexp.MustCompile(`(?i)title`)
)

// Change is one file a branch adds or modifies.
type Change struct {
	Path    string   // repository-relative, slash-separated
	New     bool     // absent from the base
	Added   []string // lines the branch adds
	Content string   // the file at the branch head
}

// Guarded reports whether path is a GitHub workflow or action file.
func Guarded(p string) bool {
	ext := strings.ToLower(path.Ext(p))
	return (ext == ".yml" || ext == ".yaml") &&
		(strings.HasPrefix(p, ".github/workflows/") || strings.HasPrefix(p, ".github/actions/"))
}

// Check refuses changes that add an agent PR rule to a workflow or action
// file: a new file named like one, or an added line naming one or holding a
// title marker in a file that reads a title. Removing or replacing a leaked
// rule passes, and so does editing other lines of a file that still has one.
func Check(changes []Change) error {
	for _, c := range changes {
		if !Guarded(c.Path) {
			continue
		}
		if c.New && ruleName.MatchString(path.Base(c.Path)) {
			return refusal(c.Path, path.Base(c.Path))
		}
		for _, line := range c.Added {
			if m := ruleName.FindString(line); m != "" {
				return refusal(c.Path, m)
			}
			if m := titleMarker.FindString(line); m != "" && title.MatchString(c.Content) {
				return refusal(c.Path, m)
			}
		}
	}
	return nil
}

func refusal(file, found string) error {
	return fmt.Errorf("%s adds an agent pull request rule (%q); agent rules belong in Multica's gh guard (server/internal/prtitle), not in a target repository's workflows: drop the change", file, found)
}
