// Package ciguard keeps agent task runs from spending tokens on CI: it trims
// CI logs and refuses, or finds in skills, commands that watch or sleep on CI.
package ciguard

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// SleepLimitSeconds is the shortest sleep CheckCommand refuses.
const SleepLimitSeconds = 20

var (
	commandSeparator = regexp.MustCompile("[;&|\n()`]")
	assignment       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	inlineCode       = regexp.MustCompile("`([^`]+)`")
	negation         = regexp.MustCompile(`(?i)\b(never|not|no|don't|avoid)\b`)
	shells           = map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true}
	sleepUnits       = map[byte]float64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400}
	commandPrefixes  = map[string]bool{"": true, "!": true, "{": true, "do": true, "then": true, "else": true, "time": true, "env": true, "sudo": true, "command": true, "exec": true, "nohup": true, "eval": true}
)

// CheckCommand returns why a shell command must not run in a task, or "" to
// allow it. It refuses `gh run watch`, `gh pr checks --watch`, `watch`, a
// foreground sleep of SleepLimitSeconds or more, and a while, until or for
// loop that sleeps between checks, in the background too. Anything it cannot
// read is allowed.
func CheckCommand(command string, background bool) string {
	return refusal(findWait(command, background))
}

// CheckArgs is CheckCommand for one command already split into argv, such as
// the arguments a PATH shim receives. It does no shell splitting.
func CheckArgs(argv []string) string {
	return refusal(waitIn(argv, false))
}

func refusal(wait string) string {
	if wait == "" {
		return ""
	}
	return fmt.Sprintf("Multica task runs must not poll or wait inside a tool call (%s). Take one snapshot instead, for example `gh pr checks <pr>` without --watch. "+
		"If the work is not finished, register an event-driven wakeup and end the turn: `multica issue wakeup create <issue> --until-pr checks|merged|conflicts`, "+
		"`--until-children-done` or `--kind at --after 30m` (in a chat, `multica chat wakeup create`). The wakeup starts a new run when the event happens.", wait)
}

// Finding is one Markdown line that teaches agents to wait on CI.
type Finding struct {
	Line   int
	Reason string
}

// LintPolling returns the lines of a Markdown skill whose code waits on CI as
// CheckCommand refuses. Every line of fenced code counts. Inline code counts
// unless its line says not to run it ("never", "do not", ...).
func LintPolling(markdown string) []Finding {
	var findings []Finding
	fenced := false
	for i, line := range strings.Split(markdown, "\n") {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
			continue
		}
		code := []string{line}
		if !fenced {
			if negation.MatchString(line) {
				continue
			}
			code = nil
			for _, m := range inlineCode.FindAllStringSubmatch(line, -1) {
				code = append(code, m[1])
			}
		}
		for _, c := range code {
			if wait := findWait(c, false); wait != "" {
				findings = append(findings, Finding{i + 1, "teaches an agent to wait on CI (" + wait + "); use `multica issue wakeup create --until-pr` instead"})
				break
			}
		}
	}
	return findings
}

// findWait names the first wait in command; allowSleep skips single sleeps.
func findWait(command string, allowSleep bool) string {
	loops := 0
	for _, segment := range commandSeparator.Split(command, -1) {
		words := commandWords(segment)
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "while", "until", "for", "select":
			loops++
			words = commandWords(strings.Join(words[1:], " "))
		case "done":
			loops = max(loops-1, 0)
			continue
		}
		if loops > 0 && len(words) > 0 && filepath.Base(words[0]) == "sleep" {
			return "a shell loop that sleeps between checks"
		}
		if wait := waitIn(words, allowSleep); wait != "" {
			return wait
		}
	}
	return ""
}

// waitIn matches one simple command's words.
func waitIn(words []string, allowSleep bool) string {
	if len(words) == 0 {
		return ""
	}
	switch filepath.Base(words[0]) {
	case "sleep":
		if s, ok := sleepSeconds(words[1:]); ok && s >= SleepLimitSeconds && !allowSleep {
			return strings.Join(words, " ")
		}
	case "watch":
		return "watch"
	case "gh":
		if len(words) < 3 {
			return ""
		}
		switch sub := words[1] + " " + words[2]; {
		case sub == "run watch":
			return "gh run watch"
		case sub == "pr checks" && (slices.Contains(words[3:], "--watch") || slices.Contains(words[3:], "--watch=true")):
			return "gh pr checks --watch"
		}
	}
	return ""
}

// commandWords splits one simple command into unquoted words and drops
// leading assignments and wrappers such as `timeout 60` or `bash -c`.
func commandWords(segment string) []string {
	words := strings.Fields(segment)
	for i := range words {
		words[i] = strings.Trim(words[i], `"'`)
	}
	for len(words) > 0 {
		switch w := words[0]; {
		case commandPrefixes[w] || assignment.MatchString(w):
			words = words[1:]
		case len(words) > 1 && (w == "timeout" || shells[filepath.Base(w)] && strings.HasPrefix(words[1], "-") && strings.HasSuffix(words[1], "c")):
			words = words[2:]
		default:
			return words
		}
	}
	return nil
}

// sleepSeconds adds up sleep's operands as GNU sleep does, "infinity" too. ok
// is false when an operand is missing or unreadable, such as a shell variable.
func sleepSeconds(args []string) (total float64, ok bool) {
	for _, arg := range args {
		if arg == "" {
			return 0, false
		}
		unit := 1.0
		if u, found := sleepUnits[arg[len(arg)-1]]; found {
			unit, arg = u, arg[:len(arg)-1]
		}
		n, err := strconv.ParseFloat(arg, 64)
		if err != nil || n < 0 {
			return 0, false
		}
		total += n * unit
	}
	return total, len(args) > 0
}
