// Package ciguard keeps agent task runs from spending tokens on CI: it trims
// CI logs and refuses commands that watch or sleep on CI.
package ciguard

import (
	"cmp"
	"fmt"
	"os"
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
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	heredoc    = regexp.MustCompile(`^<<-?[ \t]*(?:'([^'\n]+)'|"([^"\n]+)"|\\?([A-Za-z_][\w.-]*))`)
	// shellWord finds a command that runs text as a script, not a name like a.sh.
	shellWord       = regexp.MustCompile(`(?:^|[\s|;&(/])(?:(?:ba|z|da|k)?sh|pwsh|powershell|ssh)(?:\.exe)?(?:$|[\s|;&)<])`)
	shells          = map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true}
	waitWords       = map[string]bool{"wait": true, "--wait": true, "--watch": true, "--follow": true}
	zeroSleep       = regexp.MustCompile(`^\+?(?:0+(?:\.0*)?|\.0+)(?:[eE][+-]?[0-9]+)?[smhd]?$`)
	sleepRedirect   = regexp.MustCompile(`^\d*(?:>>?|<)`)
	sleepUnits      = map[byte]float64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400}
	commandPrefixes = map[string]bool{"": true, "!": true, "{": true, "do": true, "then": true, "else": true, "time": true, "env": true, "sudo": true, "command": true, "exec": true, "nohup": true}
	// A simple command that fetches, installs or starts simbox or x86sim (RC-971).
	appleSim = regexp.MustCompile(`(?:^|\x00)\s*(?:(?:ba|z)?sh -l?c\s+["'$(]*|(?:sudo|env|nohup|exec|timeout \S+|python[0-9.]* -m|\w+=\S*)\s+)*(?:\S*/)?` +
		`(?:(?:simbox(?:-v2)?|x86sim(?:-[^\s/]*AppImage)?)(?:[\s"'\x00]|$)|(?:uvx?|pipx?|pip3|cargo|brew|curl|wget|git(?: -C \S+)? clone|gh (?:repo clone|release download))\s[^\x00]*(?:simbox|x86sim))`)
	// A command that installs the project it runs in.
	projectSync     = regexp.MustCompile(`^(?:python[0-9.]* -m )?(?:\S*/)?(?:uv(?: -\S+(?: [^-\s]\S*)?)* (?:sync|run)|(?:uv pip|pip3?) install(?: \S+)*? \.(?:/|\[\S*\])?)(?: |$)`)
	projectFlag     = regexp.MustCompile(` --(?:project|directory)[= ](\S+)`)
	appleSimProject = regexp.MustCompile(`(?m)^name\s*=\s*["'](?:simbox|x86sim)["']`)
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
	wait := findWait(command, 0)
	// A shell behind options or a wrapper, such as docker exec or ssh.
	if code := Code(command); wait == "" && shellWord.MatchString(code) && ShellLoopSleeps(code) {
		wait = "a shell loop that sleeps between checks"
	}
	return refusal(wait)
}

// CheckAppleSim keeps a Linux run from installing simbox out of habit: it breaks the Apple licence. Not a sandbox.
func CheckAppleSim(command, cwd, goos string) string {
	command = strings.ReplaceAll(command, "\\\n", " ")
	if goos == "linux" && (appleSim.MatchString(strings.Join(segments(command), "\x00")) || syncsAppleSim(command, cwd)) {
		return "Refused on Linux: simbox and x86sim run the Apple simulator outside Apple hardware, against the Apple licence. Build iOS with xcodebuild on a Mac. Only reading or naming it? Use gh api, or put the text in a file."
	}
	return ""
}

// syncsAppleSim reports a uv or pip command that installs a simbox checkout already on disk.
func syncsAppleSim(command, cwd string) bool {
	for _, segment := range segments(command) {
		words, _ := commandWords(segment)
		if _, args := gradleShellWords(segment); gradleNestedScript(args) != "" && syncsAppleSim(gradleNestedScript(args), cwd) {
			return true
		}
		if len(words) > 1 && words[0] == "cd" {
			cwd = gradlePath(words[1], cwd, "", "")
		}
		line, dir := strings.Join(words, " "), cwd
		if m := projectFlag.FindStringSubmatch(line); m != nil {
			dir = gradlePath(m[1], cwd, "", "")
		}
		data, err := os.ReadFile(filepath.Join(dir, "pyproject.toml"))
		for os.IsNotExist(err) && dir != filepath.Dir(dir) {
			dir = filepath.Dir(dir)
			data, err = os.ReadFile(filepath.Join(dir, "pyproject.toml"))
		}
		if projectSync.MatchString(line) && appleSimProject.Match(data) {
			return true
		}
	}
	return false
}

// ShellLoopSleeps reports a sleep command inside a do … done block, wherever
// the text is, so a quoted script counts whatever runs it.
func ShellLoopSleeps(code string) bool {
	if strings.Contains(code, "$'") {
		code = strings.ReplaceAll(code, `\n`, "\n")
	}
	depth, slept := 0, false
	for _, piece := range strings.FieldsFunc(code, func(r rune) bool { return strings.ContainsRune(";&|\n(){}`", r) }) {
		words := strings.Fields(piece)
		for i, word := range words {
			word = strings.Trim(word, `"'`)
			switch {
			case word == "do":
				depth++
				continue
			case word == "done" && depth > 0:
				if depth--; slept {
					return true
				}
			case filepath.Base(word) == "sleep" && depth > 0:
				slept = slept || sleepMayWait(words[i+1:])
			case commandPrefixes[word] || assignment.MatchString(word):
				continue
			}
			break
		}
	}
	return false
}

// sleepMayWait exempts only literal zero operands. Unknown durations still
// count as waits; checking the spelling avoids rounding tiny positive values
// down to zero. Redirections are not duration operands.
func sleepMayWait(args []string) bool {
	operands := 0
	for i := 0; i < len(args); i++ {
		arg := strings.Trim(args[i], `"'`)
		if redirect := sleepRedirect.FindString(arg); redirect != "" {
			if arg == redirect {
				i++ // the redirection target is the next word
			}
			continue
		}
		if i == 0 && arg == "--" {
			continue
		}
		if !zeroSleep.MatchString(arg) {
			return true
		}
		operands++
	}
	return operands == 0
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
		flag := ""
		if len(words) > 1 && words[0] == "eval" { // a quoted script, as for sh -c
			flag = "eval"
			words = append([]string{"sh", "-c"}, words[1:]...)
		}
		if len(words) > 2 && shells[filepath.Base(words[0])] && strings.HasPrefix(words[1], "-") && strings.HasSuffix(words[1], "c") {
			// segments adds an empty last piece; an unquoted script goes on in the next.
			script := scriptAfter(segment, cmp.Or(flag, words[1]))
			if len(segments(script)) > 2 {
				if wait := findWait(script, limit); wait != "" {
					return wait
				}
				continue
			}
			words, _ = commandWords(script)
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
		if loops > 0 && len(words) > 0 && filepath.Base(words[0]) == "sleep" && sleepMayWait(words[1:]) {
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

// Code returns the text of command that runs: no comments, PowerShell's <# #>
// too, and no heredoc body unless its line feeds a shell. Quoted strings stay,
// as they may hold a script.
func Code(command string) string {
	var out strings.Builder
	var quote byte
	var ends []string // delimiters of the heredocs opened on this line
	substituted := 0  // open $( parentheses, where a quoted heredoc may open
	for i := 0; i < len(command); i++ {
		c, rest := command[i], command[i:]
		open := quote == 0 || quote == '"' && substituted > 0
		switch {
		case c == '\\' && quote != '\'' && i+1 < len(command) && strings.IndexByte("\"'#\\", command[i+1]) >= 0:
			out.WriteByte(c)
			i++
			c = command[i]
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
		case quote == 0 && c == '#' && (i == 0 || strings.IndexByte(" \t\n;&|()", command[i-1]) >= 0):
			for i+1 < len(command) && command[i+1] != '\n' {
				i++
			}
			continue
		case quote == 0 && strings.HasPrefix(rest, "<#") && strings.Contains(rest, "#>"):
			i += strings.Index(rest, "#>") + 1
			continue
		case strings.HasPrefix(rest, "$((") && strings.Contains(rest, "))"):
			end := strings.Index(rest, "))") + 2 // arithmetic: << is a shift
			out.WriteString(rest[:end])
			i += end - 1
			continue
		case strings.HasPrefix(rest, "$("):
			substituted++
			out.WriteByte(c)
			i++
			c = '('
		case c == ')' && substituted > 0:
			substituted--
		case strings.HasPrefix(rest, "<<<"):
			out.WriteString("<<")
			i += 2
		case open && c == '<':
			if m := heredoc.FindStringSubmatch(rest); m != nil {
				ends = append(ends, cmp.Or(m[1], m[2], m[3]))
				out.WriteString(m[0])
				i += len(m[0]) - 1
				continue
			}
		case c == '\n' && !continued(out.String()): // bodies follow the whole line
			if len(ends) > 0 && feedsShell(out.String()) {
				ends = nil // the body is a script: keep it
			}
			for ; len(ends) > 0; ends = ends[1:] {
				for i+1 < len(command) {
					line, _, _ := strings.Cut(command[i+1:], "\n")
					i = min(i+len(line)+1, len(command)-1)
					if strings.TrimSpace(line) == ends[0] {
						break
					}
				}
			}
		}
		out.WriteByte(c)
	}
	return out.String()
}

// continued reports whether a backslash joins the line ending text to the next.
func continued(text string) bool {
	return (len(text)-len(strings.TrimRight(text, `\`)))%2 == 1
}

// joinedRedirects blanks each & and | that does not separate two commands.
var joinedRedirects = strings.NewReplacer(">&", " ", "<&", " ", "&>", " ", "|&", "|")

// feedsShell reports whether the last line of code, which opens a heredoc,
// names a shell in that command or its pipe. Continued lines are one line.
func feedsShell(code string) bool {
	start := strings.LastIndexByte(code, '\n')
	for start >= 0 && continued(code[:start]) {
		start = strings.LastIndexByte(code[:start], '\n')
	}
	line := joinedRedirects.Replace(strings.ReplaceAll(code[start+1:], "\\\n", " "))
	for _, command := range strings.FieldsFunc(line, func(r rune) bool { return r == ';' || r == '&' }) {
		if strings.Contains(command, "<<") && shellWord.MatchString(command) {
			return true
		}
	}
	return false
}

// segments splits a shell command into simple commands at separators outside
// quotes. Heredoc bodies and comments are not commands and are dropped.
func segments(command string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	for _, r := range Code(command) + "\n" {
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
	return append(out, cur.String())
}

// scriptAfter returns what follows flag in segment with its lines intact, so a
// comment in a quoted script ends at its own line. The script's quotes go.
func scriptAfter(segment, flag string) string {
	_, script, _ := strings.Cut(segment, flag)
	script = strings.TrimSpace(script)
	if script != "" && (script[0] == '\'' || script[0] == '"') {
		if end := strings.LastIndexByte(script, script[0]); end > 0 {
			return script[1:end] + script[end+1:]
		}
	}
	return script
}

// commandWords splits one simple command into unquoted words and drops
// leading assignments and wrappers such as `timeout 60`.
func commandWords(segment string) (words []string, timeout float64) {
	words = strings.Fields(segment)
	for i := range words {
		words[i] = strings.Trim(words[i], `"'`)
	}
	return unwrapCommandWords(words)
}

// unwrapCommandWords also accepts already parsed argv, preserving quoted arguments.
func unwrapCommandWords(words []string) ([]string, float64) {
	var timeout float64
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
