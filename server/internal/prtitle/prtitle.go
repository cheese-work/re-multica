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
	placement = regexp.MustCompile(`^(\[(?:squash|merge)\]) +[^ ]|^.+ +(\[(?:squash|merge)\])$`)
	// Lookalikes count too, so "[Squash] x [merge]" is ambiguous, not valid.
	marker = regexp.MustCompile(`(?i)\[ *(?:squash|merge|rebase) *\]`)
	// A strategy word with no letter or digit beside it (`_` separates).
	strategyWord = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(squash|merge|rebase)(?:[^a-z0-9]|$)`)
)

// Check returns a one-line fix hint when title does not name exactly one
// merge strategy in a valid position.
func Check(title string) error {
	if strings.TrimSpace(title) == "" || strings.IndexFunc(title, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return errors.New("PR title is empty or holds a line break or control character: " + hint)
	}
	switch n := len(marker.FindAllString(title, -1)); {
	case n == 0:
		return fmt.Errorf("PR title names no merge strategy: %s", hint)
	case n > 1:
		return fmt.Errorf("PR title names %d merge strategies: %s", n, hint)
	}
	m := placement.FindStringSubmatchIndex(title)
	if m == nil {
		return fmt.Errorf("PR title merge strategy is misplaced or not lowercase: %s", hint)
	}
	// The rest must not hold a broken marker such as `[squash_merge]` or
	// `merge]`, or a bracket left open around the marker as in `fix [ [merge]`.
	atStart := m[2] >= 0
	rest := title[:max(m[4], 0)]
	if atStart {
		rest = title[m[3]:]
	}
	for _, w := range strategyWord.FindAllStringSubmatchIndex(rest, -1) {
		before, after := strings.LastIndexAny(rest[:w[2]], "[]"), strings.IndexAny(rest[w[3]:], "[]")
		if (before >= 0 && rest[before] == '[') || (after >= 0 && rest[w[3]+after] == ']') {
			return fmt.Errorf("PR title has a malformed strategy marker: %s", hint)
		}
	}
	first, last := strings.IndexAny(rest, "[]"), strings.LastIndexAny(rest, "[]")
	if (atStart && first >= 0 && rest[first] == ']') || (!atStart && last >= 0 && rest[last] == '[') {
		return fmt.Errorf("PR title merge strategy sits inside an unmatched bracket: %s", hint)
	}
	return nil
}

// Value flags of `gh pr create|edit` and the `-R/--repo` flag gh accepts
// before or after the subcommand, by shorthand and long name, so a value
// such as `--body "-t x"` or `--repo pr` is never read as a flag or word.
var (
	shortValueFlags = map[byte]string{'a': "assignee", 'B': "base", 'b': "body", 'F': "body-file", 'H': "head",
		'l': "label", 'm': "milestone", 'p': "project", 'r': "reviewer", 'R': "repo", 'T': "template", 't': "title"}
	longValueFlags = map[string]bool{
		"assignee": true, "base": true, "body": true, "body-file": true, "head": true,
		"label": true, "milestone": true, "project": true, "reviewer": true,
		"template": true, "title": true, "repo": true, "recover": true,
		"add-assignee": true, "remove-assignee": true, "add-label": true, "remove-label": true,
		"add-project": true, "remove-project": true, "add-reviewer": true, "remove-reviewer": true,
	}
)

// Call is a parsed gh command line (the arguments after `gh`).
type Call struct {
	// Command is "create" for `gh pr create|new`, "edit" for `gh pr edit`,
	// and "" for every other command.
	Command string
	// Help is set by -h or --help: gh prints usage and contacts nobody.
	Help  bool
	flags map[string]string
}

// Flag returns the last value of a value flag by long name, as gh keeps the
// last occurrence of a repeated flag.
func (c Call) Flag(name string) (string, bool) {
	v, ok := c.flags[name]
	return v, ok
}

// ParseGH reads flags anywhere on the line, including before `pr` and
// between `pr` and its subcommand. A value flag missing its value is an
// error only for the pull request commands the guard checks.
func ParseGH(args []string) (Call, error) {
	c := Call{flags: map[string]string{}}
	var words []string
	missing := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 >= len(args) {
				missing = a
				return ""
			}
			i++
			return args[i]
		}
		switch {
		case a == "--":
			words = append(words, args[i+1:]...)
			i = len(args)
		case a == "--help":
			c.Help = true
		case strings.HasPrefix(a, "--"):
			name, v, hasValue := strings.Cut(a[2:], "=")
			if longValueFlags[name] {
				if !hasValue {
					v = next()
				}
				c.flags[name] = v
			}
		case len(a) > 1 && a[0] == '-':
			// A shorthand cluster such as -dt: boolean letters, then at most
			// one value flag whose value is the rest of the word or the next.
			for j := 1; j < len(a); j++ {
				if a[j] == 'h' {
					c.Help = true
				}
				if name, ok := shortValueFlags[a[j]]; ok {
					v := strings.TrimPrefix(a[j+1:], "=")
					if j+1 == len(a) {
						v = next()
					}
					c.flags[name] = v
					break
				}
			}
		default:
			words = append(words, a)
		}
	}
	if len(words) >= 2 && words[0] == "pr" {
		switch words[1] {
		case "create", "new":
			c.Command = "create"
		case "edit":
			c.Command = "edit"
		}
	}
	if missing != "" && c.Command != "" {
		return c, fmt.Errorf("gh flag %s needs a value", missing)
	}
	return c, nil
}

// CheckGH checks the gh arguments. `gh pr create` must set a valid --title;
// `gh pr edit` is checked only when it sets one; help and every other
// command pass.
func CheckGH(args []string) error {
	c, err := ParseGH(args)
	if err != nil || c.Command == "" || c.Help {
		return err
	}
	title, ok := c.Flag("title")
	if !ok {
		if c.Command == "create" {
			return errors.New("gh pr create needs --title: " + hint)
		}
		return nil
	}
	return Check(title)
}
