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

// marker matches agent PR rule names and [squash]/[merge] title markers,
// including regex-escaped forms such as \[(squash|merge)\]. It does not match
// product terms such as merge_group.
var marker = regexp.MustCompile(`(?i)pr-title-strategy|merge-admission|\[\s*\(?(?:\?:)?\s*(?:squash|merge)\b`)

// Check refuses a unified diff (git diff --src-prefix=a/ --dst-prefix=b/)
// that adds an agent PR rule to a workflow or action file, by path or by an
// added line. Removed lines and deletions pass, so leaked rules can be removed.
func Check(diff string) error {
	file := ""
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "+++ "):
			file = strings.TrimPrefix(line[len("+++ "):], "b/")
			if guarded(file) && marker.MatchString(file) {
				return refusal(file, path.Base(file))
			}
		case strings.HasPrefix(line, "+") && guarded(file):
			if m := marker.FindString(line[1:]); m != "" {
				return refusal(file, m)
			}
		}
	}
	return nil
}

func guarded(file string) bool {
	ext := path.Ext(file)
	return (ext == ".yml" || ext == ".yaml") &&
		(strings.HasPrefix(file, ".github/workflows/") || strings.HasPrefix(file, ".github/actions/"))
}

func refusal(file, found string) error {
	return fmt.Errorf("%s adds an agent pull request rule (%q); agent rules belong in Multica's gh guard (server/internal/prtitle), not in a target repository's workflows: drop the change", file, found)
}
