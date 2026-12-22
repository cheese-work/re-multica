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

// TimeoutLimitSeconds is the shortest `timeout` CheckCommand refuses around a
// wait: it only bounds how long the run holds its concurrency slot.
const TimeoutLimitSeconds = 60

var (
	commandSeparator = regexp.MustCompile("[;&|\n()`]")
	assignment       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	inlineCode       = regexp.MustCompile("`([^`]+)`")
	negation         = regexp.MustCompile(`(?i)\b(never|not|no|don't|avoid)\b`)
	shells           = map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true}
	waitWords        = map[string]bool{"wait": true, "--wait": true, "--watch": true, "--follow": true}
	sleepUnits       = map[byte]float64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400}
	commandPrefixes  = map[string]bool{"": true, "!": true, "{": true, "do": true, "then": true, "else": true, "time": true, "env": true, "sudo": true, "command": true, "exec": true, "nohup": true, "eval": true}
)

// CheckCommand returns why a shell command must not run in a task, or "" to
// allow it. It refuses `gh run watch`, `gh pr checks --watch`, `watch`, a
// foreground sleep of SleepLimitSeconds or more, a while, until or for loop
// that sleeps between checks (in the background too), and a timeout of
// TimeoutLimitSeconds or more around a wait or a while or until loop.
// Anything it cannot read is allowed.
func CheckCommand(command string, background bool) string {
	return refusal(findWait(command, background))
}

// CheckArgs is CheckCommand for one command already split into argv, such as
// the arguments a PATH shim receives. It does no shell splitting, except of
// the command a `timeout` runs, which is usually a shell script.
func CheckArgs(argv []string) string {
	if len(argv) > 0 && filepath.Base(argv[0]) == "timeout" {
		return refusal(findWait(strings.Join(argv, " "), false))
	}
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
		words, limit := commandWords(segment)
		if len(words) == 0 {
			continue
		}
		long := limit >= TimeoutLimitSeconds
		switch words[0] {
		case "while", "until", "for", "select":
			if long && words[0] != "for" {
				return "a long timeout around a poll loop"
			}
			loops++
			words, _ = commandWords(strings.Join(words[1:], " "))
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
		if long && len(words) > 0 && isWait(words) {
			return "a long timeout around " + strings.Join(words, " ")
		}
	}
	return ""
}

// isWait reports whether a command blocks until something else happens.
func isWait(words []string) bool {
	base := filepath.Base(words[0])
	return base == "sleep" || base == "watch" || base == "tail" && (slices.Contains(words, "-f") || slices.Contains(words, "-F")) ||
		slices.Contains(words, "rollout") && slices.Contains(words, "status") || slices.ContainsFunc(words[1:], func(w string) bool { return waitWords[w] })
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
// leading assignments and wrappers such as `timeout 60` or `bash -c`. It also
// returns the longest timeout it dropped, in seconds.
func commandWords(segment string) (words []string, timeout float64) {
	words = strings.Fields(segment)
	for i := range words {
		words[i] = strings.Trim(words[i], `"'`)
	}
	for len(words) > 0 {
		switch w := words[0]; {
		case commandPrefixes[w] || assignment.MatchString(w):
			words = words[1:]
		case filepath.Base(w) == "timeout" && len(words) > 1:
			// timeout [-k DURATION] [-s SIGNAL] [--flags] DURATION COMMAND
			words = words[1:]
			for len(words) > 1 && strings.HasPrefix(words[0], "-") {
				if words[0] == "-k" || words[0] == "-s" || words[0] == "--kill-after" || words[0] == "--signal" {
					words = words[1:]
				}
				words = words[1:]
			}
			if len(words) == 0 {
				return nil, timeout
			}
			if s, ok := sleepSeconds(words[:1]); ok {
				timeout = max(timeout, s)
			}
			words = words[1:]
		case len(words) > 1 && shells[filepath.Base(w)] && strings.HasPrefix(words[1], "-") && strings.HasSuffix(words[1], "c"):
			words = words[2:]
		default:
			return words, timeout
		}
	}
	return nil, timeout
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
