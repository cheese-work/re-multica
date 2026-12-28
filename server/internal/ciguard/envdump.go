package ciguard

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/mattn/go-shellwords"
)

// envNamesFormat prints one variable name per environment entry. It splits each
// entry, not each line, so no line of a multiline value is left over.
const envNamesFormat = `{{range .Config.Env}}{{index (split . "=") 0}}{{println}}{{end}}`

const envDumpRefusal = "This container inspect prints environment values. A multiline value such as a PEM key " +
	"survives a later line filter (awk, cut, sed, grep). For names only use --format '" + envNamesFormat +
	"'. For anything else, name the fields in --format, for example '{{.State.Status}}'."

var (
	envNamesRange = regexp.MustCompile(`\{\{-?\s*range\s+\.Config\.Env\s*-?\}\}` +
		`\s*\{\{-?\s*index\s+\(split\s+\.\s+"="\)\s+0\s*-?\}\}` +
		`(?:\s|\\n|\{\{-?\s*(?:println|"\\n")\s*-?\}\})*\{\{-?\s*end\s*-?\}\}`)
	// The environment, or an object that holds it: the whole result or .Config.
	envWhole = regexp.MustCompile(`\.Env\b|\.Config\s+"Env"|^\s*json\s*$|\.Config\s*(?:\}\}|\)|\|)|(?:\{\{-?|\bjson)\s*[.$]\s*(?:-?\}\}|\)|\|)`)

	// Global docker and podman flags that take the next word as their value.
	containerValueFlags = []string{"-H", "--host", "-c", "--context", "--connection", "--url", "--identity", "--log-level", "--config"}
)

// CheckEnvDump refuses a docker or podman container inspect that would print
// environment values into the tool output. It covers the command as
// written, not every way to read a container's environment.
func CheckEnvDump(command string) string {
	for _, segment := range segments(command) {
		words, err := shellwords.Parse(segment)
		if err != nil {
			continue
		}
		words, _ = unwrapCommandWords(words)
		if len(words) == 0 {
			continue
		}
		if shells[filepath.Base(words[0])] || filepath.Base(words[0]) == "ssh" {
			// The script of `sh -c` or ssh is one quoted word with spaces.
			for _, word := range words[1:] {
				if strings.Contains(word, " ") && CheckEnvDump(word) != "" {
					return envDumpRefusal
				}
			}
		}
		if inspectPrintsEnv(words) {
			return envDumpRefusal
		}
	}
	return ""
}

func inspectPrintsEnv(words []string) bool {
	if name := filepath.Base(words[0]); name != "docker" && name != "podman" {
		return false
	}
	args := words[1:]
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if slices.Contains(containerValueFlags, args[0]) && len(args) > 1 {
			args = args[1:]
		}
		args = args[1:]
	}
	if len(args) > 0 && args[0] == "container" {
		args = args[1:]
	}
	if len(args) == 0 || args[0] != "inspect" {
		return false
	}
	format, kind, target := "", "", false
	for i := 1; i < len(args); i++ {
		flag, value, joined := strings.Cut(args[i], "=")
		switch {
		case flag == "-f" || flag == "--format" || flag == "--type" || flag == "-t":
			if !joined && i+1 < len(args) {
				i++
				value = args[i]
			}
			if flag == "--type" || flag == "-t" {
				kind = value
			} else {
				format = value
			}
		case strings.HasPrefix(args[i], "-f"):
			format = args[i][2:]
		case args[i] == "--help":
			return false
		case !strings.HasPrefix(args[i], "-"):
			target = true
		}
	}
	// Only containers carry runtime secrets.
	if kind != "" && kind != "container" && kind != "all" {
		return false
	}
	if format == "" {
		return target || slices.Contains(args, "-l") || slices.Contains(args, "--latest")
	}
	return envWhole.MatchString(envNamesRange.ReplaceAllString(format, ""))
}
