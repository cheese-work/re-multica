// Package ciguard keeps agent task runs from spending tokens on CI: it trims
// CI logs and refuses commands that watch or sleep on CI.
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
	assignment      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	heredoc         = regexp.MustCompile(`(?:^|[^<])<<-?\s*['"]?(\w+)`)
	sleepUnits      = map[byte]float64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400}
	commandPrefixes = map[string]bool{"": true, "!": true, "{": true, "do": true, "then": true, "else": true, "time": true, "env": true, "sudo": true, "command": true, "exec": true, "nohup": true}
)

// CheckCommand returns why a shell command must not run in a task, or "" to
// allow it. It refuses `gh run watch`, `gh pr checks --watch` and a sleep of
// SleepLimitSeconds or more. Anything it cannot read is allowed.
func CheckCommand(command string) string {
	if wait := findWait(command); wait != "" {
		return fmt.Sprintf("Multica task runs must not wait on CI inside a tool call (%s). Check once with `gh pr checks <pr>` without --watch. "+
			"If checks are still running, end the turn with an event-driven wakeup: `multica issue wakeup create <issue> --until-pr checks ...` starts a new run when they finish.", wait)
	}
	return ""
}

func findWait(command string) string {
	for _, segment := range segments(command) {
		words := commandWords(segment)
		if len(words) > 2 && (words[0] == "bash" || words[0] == "sh") && strings.HasPrefix(words[1], "-") && strings.HasSuffix(words[1], "c") {
			if wait := findWait(strings.Join(words[2:], " ")); wait != "" {
				return wait
			}
			continue
		}
		if len(words) > 0 && filepath.Base(words[0]) == "sleep" {
			if s, ok := sleepSeconds(words[1:]); ok && s >= SleepLimitSeconds {
				return strings.Join(words, " ")
			}
		}
		if len(words) == 0 || filepath.Base(words[0]) != "gh" {
			continue
		}
		var sub []string // gh's subcommand words, past flags such as -R owner/repo
		for i := 1; i < len(words) && len(sub) < 2; i++ {
			if words[i] == "-R" || words[i] == "--repo" {
				i++
			} else if !strings.HasPrefix(words[i], "-") {
				sub = append(sub, words[i])
			}
		}
		switch strings.Join(sub, " ") {
		case "run watch":
			return "gh run watch"
		case "pr checks":
			if slices.Contains(words, "--watch") || slices.Contains(words, "--watch=true") {
				return "gh pr checks --watch"
			}
		}
	}
	return ""
}

// segments splits a shell command into simple commands at separators outside
// quotes. Heredoc bodies are data, not commands, and are dropped.
func segments(command string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	lines := strings.Split(command, "\n")
	for i := 0; i < len(lines); i++ {
		for _, r := range lines[i] + "\n" {
			switch {
			case quote != 0 && r == quote:
				quote = 0
			case quote == 0 && (r == '\'' || r == '"'):
				quote = r
			case quote == 0 && strings.ContainsRune(";&|\n()`", r):
				out = append(out, cur.String())
				cur.Reset()
				continue
			}
			cur.WriteRune(r)
		}
		if m := heredoc.FindStringSubmatch(lines[i]); m != nil && quote == 0 {
			for i++; i < len(lines) && strings.TrimSpace(lines[i]) != m[1]; i++ {
			}
		}
	}
	return append(out, cur.String())
}

// commandWords splits one simple command into unquoted words and drops
// leading assignments and wrappers such as `timeout 60`.
func commandWords(segment string) []string {
	words := strings.Fields(segment)
	for i := range words {
		words[i] = strings.Trim(words[i], `"'`)
	}
	for len(words) > 0 {
		switch w := words[0]; {
		case commandPrefixes[w] || assignment.MatchString(w):
			words = words[1:]
		case w == "timeout" && len(words) > 1:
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
