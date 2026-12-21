// Package prtitle checks that a pull request title names its merge strategy:
// exactly one lowercase [squash] or [merge] as the first or last word. The
// daemon's gh shim runs it before `gh pr create` and `gh pr edit --title`
// reach GitHub, so the rule needs no workflow file in any target repository.
package prtitle

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const hint = `put exactly one [squash] or [merge] as the first or last word of the PR title, e.g. --title "fix(x): handle y (RC-1) [squash]"`

var (
	placement = regexp.MustCompile(`^\[(?:squash|merge)\] +[^ ]|^.+ +\[(?:squash|merge)\]$`)
	// Lookalikes count too, so "[Squash] x [merge]" is ambiguous, not valid.
	marker = regexp.MustCompile(`(?i)\[ *(?:squash|merge|rebase) *\]`)
)

// Check returns a one-line fix hint when title does not name exactly one
// merge strategy in a valid position.
func Check(title string) error {
	switch n := len(marker.FindAllString(title, -1)); {
	case n == 0:
		return fmt.Errorf("PR title names no merge strategy: %s", hint)
	case n > 1:
		return fmt.Errorf("PR title names %d merge strategies: %s", n, hint)
	}
	if !placement.MatchString(title) {
		return fmt.Errorf("PR title merge strategy is misplaced or not lowercase: %s", hint)
	}
	return nil
}

// Flags of `gh pr create` and `gh pr edit` that take a value, so a value such
// as `--body "-t x"` is never read as another flag.
var (
	shortValueFlags = "aBbFHlmprRTt"
	longValueFlags  = map[string]bool{
		"assignee": true, "base": true, "body": true, "body-file": true, "head": true,
		"label": true, "milestone": true, "project": true, "reviewer": true,
		"template": true, "title": true, "repo": true, "recover": true,
		"add-assignee": true, "remove-assignee": true, "add-label": true, "remove-label": true,
		"add-project": true, "remove-project": true, "add-reviewer": true, "remove-reviewer": true,
	}
)

// PRCommand returns "create" or "edit" when the gh arguments (everything
// after `gh`) create or edit a pull request, and "" otherwise.
func PRCommand(args []string) string {
	if len(args) < 2 || args[0] != "pr" {
		return ""
	}
	switch args[1] {
	case "create", "new":
		return "create"
	case "edit":
		return "edit"
	}
	return ""
}

// CheckGH checks the gh arguments. `gh pr create` must set a valid --title;
// `gh pr edit` is checked only when it sets one. Every other command passes.
func CheckGH(args []string) error {
	command := PRCommand(args)
	if command == "" {
		return nil
	}
	title, hasTitle, err := Flag(args, "title", 't')
	if err != nil {
		return err
	}
	if !hasTitle {
		if command == "create" {
			return errors.New("gh pr create needs --title: " + hint)
		}
		return nil
	}
	return Check(title)
}

// Flag returns the last value of a value-taking `gh pr create|edit` flag
// (long name and shorthand), matching how gh keeps the last occurrence of a
// repeated flag. args are the gh arguments starting with "pr".
func Flag(args []string, long string, short byte) (value string, found bool, err error) {
	if len(args) < 2 {
		return "", false, nil
	}
	args = args[2:]
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("gh flag %s needs a value", a)
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "--":
			return value, found, nil
		case strings.HasPrefix(a, "--"):
			name, v, hasValue := strings.Cut(a[2:], "=")
			if !longValueFlags[name] {
				continue
			}
			if !hasValue {
				if v, err = next(); err != nil {
					return "", false, err
				}
			}
			if name == long {
				value, found = v, true
			}
		case len(a) > 1 && a[0] == '-':
			// A shorthand cluster such as -dt: boolean letters, then at most
			// one value flag whose value is the rest of the word or the next.
			for j := 1; j < len(a); j++ {
				if !strings.ContainsRune(shortValueFlags, rune(a[j])) {
					continue
				}
				v := strings.TrimPrefix(a[j+1:], "=")
				if j+1 == len(a) {
					if v, err = next(); err != nil {
						return "", false, err
					}
				}
				if a[j] == short {
					value, found = v, true
				}
				break
			}
		}
	}
	return value, found, nil
}
