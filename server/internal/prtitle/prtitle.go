// Package prtitle checks that a PR title has exactly one lowercase [squash] or
// [merge] as its first or last word, before the daemon's gh shim lets gh
// reach GitHub, so no target repository needs a workflow file for it.
package prtitle

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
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

// Check returns a one-line fix hint unless title names one valid strategy.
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
	// No broken marker (`[squash_merge]`, `merge]`) or open bracket (`fix [ [merge]`).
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

// gh 2.108 `pr create|edit` flags plus -R/--repo and --help. Value flags take
// an argument (`--attach -hero.png`); other flags on create/edit are refused.
var (
	shortFlags = map[byte]string{'a': "assignee", 'B': "base", 'b': "body", 'F': "body-file", 'H': "head", 'l': "label",
		'm': "milestone", 'p': "project", 'r': "reviewer", 'R': "repo", 'T': "template", 't': "title",
		'd': "draft", 'e': "editor", 'f': "fill", 'w': "web", 'h': "help"}
	valueFlags = strings.Fields(`assignee attach base body body-file head label milestone project recover reviewer
		template title repo add-assignee add-label add-project add-reviewer remove-assignee remove-label remove-project remove-reviewer`)
	boolFlags = strings.Fields("draft dry-run editor fill fill-first fill-verbose no-maintainer-edit web remove-milestone help")
)

// Call is a parsed gh command line (the arguments after `gh`).
type Call struct {
	Command string // "create" (gh pr create|new), "edit" (gh pr edit) or ""
	Help    bool   // last -h/--help value; waives only the missing-title rule
	flags   map[string]string
}

// Flag returns the last value of a flag by long name, as gh keeps the last.
func (c Call) Flag(name string) (string, bool) {
	v, ok := c.flags[name]
	return v, ok
}

// ParseGH reads flags anywhere, also before or between `pr` and its
// subcommand; missing values and unknown flags fail only pr create/edit.
func ParseGH(args []string) (Call, error) {
	c := Call{flags: map[string]string{}}
	var words []string
	var bad error
	set := func(name, v string, hasValue bool, next func() string) {
		switch {
		case slices.Contains(valueFlags, name):
			if !hasValue {
				v = next()
			}
		case slices.Contains(boolFlags, name):
			if !hasValue {
				v = "true"
			}
		default:
			bad = fmt.Errorf("gh flag %q is unknown to Multica's guard for gh pr create/edit: drop it; %s", name, hint)
		}
		c.flags[name] = v
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 >= len(args) {
				bad = fmt.Errorf("gh flag %s needs a value; %s", a, hint)
				return ""
			}
			i++
			return args[i]
		}
		switch {
		case a == "--":
			words = append(words, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "--"):
			name, v, hasValue := strings.Cut(a[2:], "=")
			set(name, v, hasValue, next)
		case len(a) > 1 && a[0] == '-':
			// A cluster such as -dt: bools, then one value flag (rest or next).
			for j := 1; j < len(a); j++ {
				name, ok := shortFlags[a[j]]
				if !ok {
					name = a[j : j+1]
				}
				rest, hasValue := a[j+1:], j+1 < len(a) && a[j+1] == '='
				if hasValue || (j+1 < len(a) && slices.Contains(valueFlags, name)) {
					set(name, strings.TrimPrefix(rest, "="), true, next)
					break
				}
				set(name, "", false, next)
			}
		default:
			words = append(words, a)
		}
	}
	c.Help = c.flags["help"] != "" && !strings.EqualFold(c.flags["help"], "false")
	if len(words) >= 2 && words[0] == "pr" {
		switch words[1] {
		case "create", "new":
			c.Command = "create"
		case "edit":
			c.Command = "edit"
		}
	}
	if c.Command == "" {
		bad = nil
	}
	return c, bad
}

// CheckGH requires a valid --title on pr create (help aside) and refuses
// titles set by --editor, --web or --recover; a set title is always checked.
func CheckGH(args []string) error {
	c, err := ParseGH(args)
	if err != nil || c.Command == "" {
		return err
	}
	for _, f := range []string{"editor", "web", "recover"} {
		if v, ok := c.Flag(f); ok && c.Command == "create" && !strings.EqualFold(v, "false") {
			return fmt.Errorf("gh pr create --%s sets the title outside --title: %s", f, hint)
		}
	}
	title, ok := c.Flag("title")
	if !ok {
		if c.Command == "create" && !c.Help {
			return errors.New("gh pr create needs --title: " + hint)
		}
		return nil
	}
	return Check(title)
}
