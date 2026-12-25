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

// TimeoutLimitSeconds is the shortest `timeout` CheckCommand refuses around a
// wait: it only bounds how long the run holds its concurrency slot.
const TimeoutLimitSeconds = 60

var (
	assignment      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	heredoc         = regexp.MustCompile(`(?:^|[^<])<<-?\s*['"]?(\w+)`)
	shells          = map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true}
	waitWords       = map[string]bool{"wait": true, "--wait": true, "--watch": true, "--follow": true}
	sleepUnits      = map[byte]float64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400}
	commandPrefixes = map[string]bool{"": true, "!": true, "{": true, "do": true, "then": true, "else": true, "time": true, "env": true, "sudo": true, "command": true, "exec": true, "nohup": true}
)

// WaitInstead tells a run how to wait without holding its slot. A checks wakeup
// can miss the result on a head that already had a red check when the rule was
// created, so it always carries a timeout that wakes the agent.
const WaitInstead = "register a wakeup and end the turn. For PR checks, including ones started by hand on the PR head: " +
	"`multica issue wakeup create <issue> --until-pr checks --expires-in 1h --on-timeout wake --instruction 'Report the PR check result or the timeout'`. " +
	"For anything but PR checks: `--until-pr merged|conflicts`, `--until-children-done` or `--kind at --after 30m`, each with `--instruction` (in a chat, `multica chat wakeup create`)"

// CheckCommand returns why a shell command must not run in a task, or "" to
// allow it. It refuses `gh run watch`, `gh pr checks --watch`, `watch`, a
// sleep of SleepLimitSeconds or more, a while, until or for loop that sleeps
// between checks, and a timeout of TimeoutLimitSeconds or more around a wait
// or a while or until loop. Anything it cannot read is allowed.
func CheckCommand(command string) string {
	return refusal(findWait(command, 0))
}

// CheckArgs is CheckCommand for a PATH shim's argv; it splits only a timeout's.
func CheckArgs(argv []string) string {
	if len(argv) > 0 && filepath.Base(argv[0]) == "timeout" {
		return refusal(findWait(strings.Join(argv, " "), 0))
	}
	return refusal(waitIn(argv))
}

func refusal(wait string) string {
	if wait == "" {
		return ""
	}
	return fmt.Sprintf("Multica task runs must not poll or wait inside a tool call (%s). Take one snapshot instead, for example `gh pr checks <pr>` without --watch. "+
		"If the work is not finished, %s. The wakeup starts a new run when the event happens.", wait, WaitInstead)
}

// findWait names the first wait in command inside `timeout` seconds.
func findWait(command string, timeout float64) string {
	loops := 0
	for _, segment := range segments(command) {
		words, limit := commandWords(segment)
		limit = max(limit, timeout)
		if script, ok := handedScript(segment); ok {
			// segments adds an empty last piece; an unquoted script goes on in the next.
			pieces := segments(script)
			if len(pieces) > 2 {
				if wait := findWait(script, limit); wait != "" {
					return wait
				}
				continue
			}
			words, _ = commandWords(pieces[0])
		}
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
		if wait := waitIn(words); wait != "" {
			return wait
		}
		if long && len(words) > 0 && isWait(words) {
			return "a long timeout around " + strings.Join(words, " ")
		}
	}
	return ""
}

// Scripts returns command and every script it hands to another shell: sh -c,
// eval, pwsh -Command, ssh and docker or kubectl exec.
//
// ponytail: a script fed to a shell on stdin (a heredoc or a pipe) is read as
// data, and so is one behind another launcher such as xargs, find -exec or
// docker run.
func Scripts(command string) []string {
	out := []string{command}
	for _, segment := range segments(command) {
		if script, ok := handedScript(segment); ok {
			out = append(out, Scripts(script)...)
		}
	}
	return out
}

// handedScript returns the script one simple command hands to a shell, with
// its newlines. A quoted script is one word; an unquoted one is the rest of the
// command.
func handedScript(segment string) (string, bool) {
	all := shellWords(segment)
	text := make([]string, len(all))
	for i, w := range all {
		text[i] = w.text
	}
	rest, _ := stripWrappers(text)
	if len(rest) < 2 {
		return "", false
	}
	words := all[len(all)-len(rest):]
	from := func(i int) (string, bool) {
		if words[i].quoted {
			return words[i].text, true
		}
		return strings.Join(rest[i:], " "), true
	}
	head, remote := programName(rest[0]), false
	switch head {
	case "eval":
		return from(1)
	case "pwsh", "powershell":
		for i := 1; i < len(rest)-1; i++ {
			if flag := strings.ToLower(rest[i]); flag == "-c" || flag == "-command" {
				return from(i + 1)
			}
		}
		return "", false
	case "ssh":
		remote = true
	case "docker", "podman", "kubectl":
		if !slices.Contains(rest, "exec") {
			return "", false
		}
		remote = true
	default:
		if !shells[head] {
			return "", false
		}
	}
	for i := range rest {
		switch name := programName(rest[i]); {
		case shells[name]:
			for j := i + 1; j < len(rest)-1 && strings.HasPrefix(rest[j], "-"); j++ {
				if !strings.HasPrefix(rest[j], "--") && strings.HasSuffix(rest[j], "c") {
					return from(j + 1)
				}
			}
		case remote && name == "sleep":
			return strings.Join(rest[i:], " "), true
		}
	}
	// ssh runs its last argument on the other host.
	if last := len(rest) - 1; head == "ssh" && last > 1 && words[last].quoted {
		return rest[last], true
	}
	return "", false
}

// programName is a command word's base name, for a Windows path too.
func programName(word string) string {
	return strings.TrimSuffix(strings.ToLower(word[strings.LastIndexAny(word, `/\`)+1:]), ".exe")
}

type shellWord struct {
	text   string
	quoted bool
}

// shellWords splits one simple command as a POSIX shell does: quotes group and
// are removed, and newlines inside them stay. A backslash escapes only what a
// shell would otherwise read, so a Windows path keeps its separators.
func shellWords(segment string) []shellWord {
	var out []shellWord
	var cur strings.Builder
	var quote rune
	var started, quoted bool
	flush := func() {
		if started {
			out = append(out, shellWord{cur.String(), quoted})
		}
		cur.Reset()
		started, quoted = false, false
	}
	runes := []rune(segment)
	for i := 0; i < len(runes); i++ {
		switch r := runes[i]; {
		case quote == '\'' && r != quote:
			cur.WriteRune(r)
		case quote != '\'' && r == '\\' && i+1 < len(runes) && strings.ContainsRune("\"\\$`\n'", runes[i+1]) && (quote == 0 || runes[i+1] != '\''):
			if i++; runes[i] != '\n' {
				cur.WriteRune(runes[i])
				started = true
			}
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(r)
		case r == '\'' || r == '"':
			quote, started, quoted = r, true, true
		case r == ' ' || r == '\t' || r == '\n':
			flush()
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	flush()
	return out
}

// isWait reports whether a command blocks until something else happens.
func isWait(words []string) bool {
	base := filepath.Base(words[0])
	return base == "sleep" || base == "watch" || base == "tail" && (slices.Contains(words, "-f") || slices.Contains(words, "-F")) ||
		slices.Contains(words, "rollout") && slices.Contains(words, "status") || slices.ContainsFunc(words[1:], func(w string) bool { return waitWords[w] })
}

// waitIn matches one simple command's words.
func waitIn(words []string) string {
	if len(words) == 0 {
		return ""
	}
	switch filepath.Base(words[0]) {
	case "sleep":
		if s, ok := sleepSeconds(words[1:]); ok && s >= SleepLimitSeconds {
			return strings.Join(words, " ")
		}
	case "watch":
		return "watch"
	case "gh":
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

// separators end a simple command when they are not quoted.
const separators = ";&|\n()`"

// segments splits a shell command into simple commands at separators outside
// quotes.
func segments(command string) []string {
	var out []string
	var cur strings.Builder
	scan(command, func(r rune, quoted bool) {
		if !quoted && strings.ContainsRune(separators, r) {
			out = append(out, cur.String())
			cur.Reset()
			return
		}
		cur.WriteRune(r)
	})
	return append(out, cur.String())
}

// Code is command with its data made inert, for matching with patterns:
// heredoc bodies and comments are gone, and quoted text holds no separator or
// brace, so nothing in it reads as the start of a command.
func Code(command string) string {
	var out strings.Builder
	scan(command, func(r rune, quoted bool) {
		if quoted && strings.ContainsRune(separators+"{}", r) {
			r = ' '
		}
		out.WriteRune(r)
	})
	return out.String()
}

// scan visits command's runes, a newline ending each line, and marks those
// inside quotes. Heredoc bodies and comments are data and are not visited.
func scan(command string, visit func(r rune, quoted bool)) {
	var quote, prev rune
	lines := strings.Split(command, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		prev = ' '
		for j, r := range line {
			if quote == 0 && r == '#' && strings.ContainsRune(" \t;", prev) {
				line = line[:j]
				break
			}
			switch {
			case quote != 0 && r == quote:
				quote = 0
				visit(r, false)
			case quote == 0 && (r == '\'' || r == '"') && prev != '\\': // \' is a literal quote
				quote = r
				visit(r, false)
			default:
				visit(r, quote != 0)
			}
			prev = r
		}
		visit('\n', quote != 0)
		if m := heredoc.FindStringSubmatch(line); m != nil && quote == 0 {
			for i++; i < len(lines) && strings.TrimSpace(lines[i]) != m[1]; i++ {
			}
		}
	}
}

// commandWords splits one simple command into unquoted words and drops
// leading assignments and wrappers such as `timeout 60`.
func commandWords(segment string) (words []string, timeout float64) {
	words = strings.Fields(segment)
	for i := range words {
		words[i] = strings.Trim(words[i], `"'`)
	}
	return stripWrappers(words)
}

// stripWrappers is commandWords on words already split; it returns a suffix.
func stripWrappers(words []string) (rest []string, timeout float64) {
	for len(words) > 0 {
		switch w := words[0]; {
		case commandPrefixes[w] || assignment.MatchString(w):
			words = words[1:]
		case filepath.Base(w) == "timeout" && len(words) > 1:
			// timeout [-k DURATION] [-s SIGNAL] [--flags] DURATION COMMAND
			for words = words[1:]; len(words) > 1 && strings.HasPrefix(words[0], "-"); words = words[1:] {
				if words[0] == "-k" || words[0] == "-s" || words[0] == "--kill-after" || words[0] == "--signal" {
					words = words[1:]
				}
			}
			if len(words) == 0 {
				return nil, timeout
			}
			if s, ok := sleepSeconds(words[:1]); ok {
				timeout = max(timeout, s)
			}
			words = words[1:]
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
