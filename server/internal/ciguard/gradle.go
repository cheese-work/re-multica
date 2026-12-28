package ciguard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const gradlePropertiesName = "gradle.properties"
const gradlePropertiesRefusal = "Reading Gradle user-home gradle.properties is blocked. Use grep -c with a property key to check whether the key exists."

const propertyKey = `\^?[A-Za-z_][A-Za-z0-9_-]*=?`
const pathPrefix = `(?:\$\{(?:HOME|GRADLE_USER_HOME)\}|\$(?:HOME|GRADLE_USER_HOME)|~)?`

const countKey = `(?:` + propertyKey + `|'` + propertyKey + `'|"` + propertyKey + `")`
const countFile = `(?:` + pathPrefix + `[[:alnum:]_./-]+|'` + pathPrefix + `[[:alnum:]_./ -]+'|"` + pathPrefix + `[[:alnum:]_./ -]+")`

var gradleCount = regexp.MustCompile(`^[\t ]*grep[\t ]+-c[\t ]+(?:--[\t ]+)?` + countKey + `[\t ]+` + countFile + `[\t ]*$`)
var gradleKey = regexp.MustCompile(`^` + propertyKey + `$`)
var pathWords = regexp.MustCompile(`(?:\\ |[^\s"'<>|;&()\x60=])+`)
var quotedPathWords = regexp.MustCompile(`"[^"\r\n]+"|'[^'\r\n]+'`)

var gradleCD = regexp.MustCompile(`^cd(?:[\t ]+(?:--[\t ]+)?([^()<>|;&\x60]+))?$`)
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
		if dir := gradleCD.FindStringSubmatch(segment); dir != nil {
			target := strings.TrimSpace(dir[1])
			if target == "" {
				target = "~"
			}
			current = gradlePath(gradleWord(target), current, home, custom)
			continue
		}

		args, _ := commandWords(segment)
		recursive := gradleRecursiveSearch(args)
		words := append(pathWords.FindAllString(segment, -1), quotedPathWords.FindAllString(segment, -1)...)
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
