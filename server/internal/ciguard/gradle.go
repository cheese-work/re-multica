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

// CheckGradleBashRead blocks explicit file references at the command boundary.
// Gradle itself reads its user properties without passing the file to the shell.
func CheckGradleBashRead(command, cwd string) string {
	if !strings.Contains(command, gradlePropertiesName) || gradleCount.MatchString(command) {
		return ""
	}
	home, _ := os.UserHomeDir()
	custom := os.Getenv("GRADLE_USER_HOME")
	code := Code(command)
	atGradleHome, bareProperties := false, false
	words := append(pathWords.FindAllString(code, -1), quotedPathWords.FindAllString(code, -1)...)
	for _, word := range words {
		word = strings.ReplaceAll(strings.Trim(word, "'\""), `\ `, " ")
		path := gradlePath(word, cwd, home, custom)
		if filepath.Base(path) == gradlePropertiesName && isGradleHome(filepath.Dir(path), cwd, home, custom) {
			return gradlePropertiesRefusal
		}
		atGradleHome = atGradleHome || isGradleHome(path, cwd, home, custom)
		bareProperties = bareProperties || filepath.Clean(word) == gradlePropertiesName
	}
	// A compound command can enter the Gradle directory before reading the file.
	if atGradleHome && bareProperties {
		return gradlePropertiesRefusal
	}
	return ""
}

// CheckGradleFileRead covers Claude's direct file tools and grep in the Gradle
// user-home directory. The count exception reports matches without their text.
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
	protected := filepath.Base(path) == gradlePropertiesName && isGradleHome(filepath.Dir(path), cwd, home, custom)
	if !protected && !(grep && isGradleHome(path, cwd, home, custom)) {
		return ""
	}
	if grep && outputMode == "count" && gradleKey.MatchString(pattern) {
		return ""
	}
	return gradlePropertiesRefusal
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

func isGradleHome(path, cwd, home, custom string) bool {
	return home != "" && path == filepath.Join(home, ".gradle") ||
		custom != "" && path == gradlePath(custom, cwd, home, "")
}
