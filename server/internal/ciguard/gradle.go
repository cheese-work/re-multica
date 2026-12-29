package ciguard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/mattn/go-shellwords"
)

const gradlePropertiesName = "gradle.properties"
const gradlePropertiesRefusal = "Reading Gradle user-home gradle.properties is blocked. Use grep -c with a property key to check whether the key exists."

const propertyKey = `\^?[A-Za-z_][A-Za-z0-9_-]*=?`
const pathPrefix = `(?:\$\{(?:HOME|GRADLE_USER_HOME)\}|\$(?:HOME|GRADLE_USER_HOME)|~)?`

const countKey = `(?:` + propertyKey + `|'` + propertyKey + `'|"` + propertyKey + `")`
const countFile = `(?:` + pathPrefix + `[[:alnum:]_./-]+|'` + pathPrefix + `[[:alnum:]_./ -]+'|"` + pathPrefix + `[[:alnum:]_./ -]*")+`

var gradleCount = regexp.MustCompile(`^[\t ]*grep[\t ]+-c[\t ]+(?:--[\t ]+)?` + countKey + `[\t ]+` + countFile + `[\t ]*$`)
var gradleKey = regexp.MustCompile(`^` + propertyKey + `$`)
var pathWords = regexp.MustCompile(`(?:\\ |[^\s"'<>|;&()\x60=])+`)
var quotedPathWords = regexp.MustCompile(`"[^"\r\n]+"|'[^'\r\n]+'`)

var gradleCommitMessage = regexp.MustCompile(`^git[\t ]+commit[\t ]+(?:-m|--message)[\t ]+(?:'[^']*'|"[^"$\\\x60]*")$`)

// CheckGradleBashRead checks explicit file and search arguments before the shell runs.
func CheckGradleBashRead(command, cwd string) string {
	home, _ := os.UserHomeDir()
	custom := os.Getenv("GRADLE_USER_HOME")
	current := cwd
	for _, segment := range segments(command) {
		segment = strings.TrimSpace(segment)
		if segment == "" || gradleCount.MatchString(segment) || gradleCommitMessage.MatchString(segment) {
			continue
		}
		parsed, beforeRedirect := gradleShellWords(segment)
		args, _ := unwrapCommandWords(beforeRedirect)
		if script := gradleNestedScript(args); script != "" {
			if refusal := CheckGradleBashRead(script, current); refusal != "" {
				return refusal
			}
		}
		if len(args) > 0 && (args[0] == "cd" || args[0] == "pushd") {
			current = gradlePath(gradleChangeDirTarget(args[1:]), current, home, custom)
			continue
		}

		recursive := gradleRecursiveSearch(args)
		// The regexps also see paths nested in a quoted script; the parsed
		// words join the quoted and unquoted parts of one path.
		words := append(pathWords.FindAllString(segment, -1), quotedPathWords.FindAllString(segment, -1)...)
		words = append(words, parsed...)
		if recursive && !gradleHasSearchPath(args[1:], current, home, custom) &&
			targetsGradleProperties(current, gradlePropertiesPaths(current, home, custom), true) {
			return gradlePropertiesRefusal
		}
		for _, dir := range []string{current, cwd} {
			paths := gradlePropertiesPaths(dir, home, custom)
			for _, word := range words {
				path := gradlePath(gradleWord(word), dir, home, custom)
				if targetsGradleProperties(path, paths, recursive) {
					return gradlePropertiesRefusal
				}
			}
			if cwd == current {
				break
			}
		}
	}
	return ""
}

// CheckGradleFileRead covers Claude's Read and directory Grep. A count check
// with a simple property key returns a number without the property value.
func CheckGradleFileRead(path, cwd, pattern, outputMode string, grep bool) string {
	if path == "" {
		if !grep {
			return ""
		}
		path = "."
	}
	home, _ := os.UserHomeDir()
	custom := os.Getenv("GRADLE_USER_HOME")
	path = gradlePath(path, cwd, home, custom)
	if !targetsGradleProperties(path, gradlePropertiesPaths(cwd, home, custom), grep) ||
		grep && outputMode == "count" && gradleKey.MatchString(pattern) {
		return ""
	}
	return gradlePropertiesRefusal
}

func gradleWord(word string) string {
	return strings.ReplaceAll(strings.Trim(word, "'\""), `\ `, " ")
}

func gradlePropertiesPaths(cwd, home, custom string) []string {
	var paths []string
	if home != "" {
		paths = append(paths, filepath.Join(home, ".gradle", gradlePropertiesName))
	}
	if custom != "" {
		paths = append(paths, filepath.Join(gradlePath(custom, cwd, home, ""), gradlePropertiesName))
	}
	return paths
}

func targetsGradleProperties(path string, properties []string, recursive bool) bool {
	for _, file := range properties {
		if path == file {
			return true
		}
		if strings.ContainsAny(path, "*?[") {
			if match, _ := filepath.Match(path, file); match {
				return true
			}
		}
		if recursive {
			if rel, err := filepath.Rel(path, file); err == nil && filepath.IsLocal(rel) {
				return true
			}
		}
	}
	return false
}

// gradleShellWords removes shell quoting. The parser stops at a redirect: all
// holds every word, first only those before it, so a redirect target such as
// /dev/null is not taken for a search path.
func gradleShellWords(segment string) (all, first []string) {
	for {
		parser := shellwords.NewParser()
		parsed, err := parser.Parse(segment)
		if all == nil {
			first = parsed
		}
		all = append(all, parsed...)
		if err != nil || parser.Position < 0 {
			return all, first
		}
		segment = segment[parser.Position+1:]
	}
}

// gradleNestedScript returns the script of a `sh -c` style call.
func gradleNestedScript(args []string) string {
	if len(args) < 3 || !strings.HasSuffix(filepath.Base(args[0]), "sh") {
		return ""
	}
	for i, arg := range args[1 : len(args)-1] {
		if strings.HasPrefix(arg, "-") && strings.HasSuffix(arg, "c") {
			return args[i+2]
		}
	}
	return ""
}

func gradleChangeDirTarget(args []string) string {
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			return arg
		}
	}
	return "~"
}

// gradleHasSearchPath reports whether a search names an existing path. Without
// one it reads the current directory. A flag value counts as the pattern, which
// can only add a check of the current directory.
func gradleHasSearchPath(args []string, current, home, custom string) bool {
	pattern := true
	for _, arg := range args {
		switch {
		case arg == "-e" || arg == "-f" || strings.HasPrefix(arg, "--regexp") || strings.HasPrefix(arg, "--file="):
			pattern = false
		case strings.HasPrefix(arg, "-"):
		case pattern:
			pattern = false
		default:
			if _, err := os.Stat(gradlePath(arg, current, home, custom)); err == nil {
				return true
			}
		}
	}
	return false
}

func gradleRecursiveSearch(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch filepath.Base(args[0]) {
	case "rg":
		return true
	case "grep", "egrep", "fgrep":
		for _, arg := range args[1:] {
			if arg == "--" {
				break
			}
			if arg == "--recursive" || arg == "--dereference-recursive" ||
				strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.ContainsAny(arg, "rR") {
				return true
			}
		}
	}
	return false
}

func gradlePath(path, cwd, home, custom string) string {
	switch path {
	case "~", "$HOME", "${HOME}", "$GRADLE_USER_HOME", "${GRADLE_USER_HOME}":
		path += "/"
	}
	for _, prefix := range []struct{ text, dir string }{
		{"~/", home}, {"$HOME/", home}, {"${HOME}/", home},
		{"$GRADLE_USER_HOME/", custom}, {"${GRADLE_USER_HOME}/", custom},
	} {
		if rest, ok := strings.CutPrefix(path, prefix.text); ok && prefix.dir != "" {
			path = filepath.Join(prefix.dir, rest)
			break
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	return filepath.Clean(path)
}
