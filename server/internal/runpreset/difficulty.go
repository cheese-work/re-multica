package runpreset

import (
	"regexp"
	"strings"
)

// Any short target name may sit between the verb and the noun, within one
// sentence. A false hit only proposes a stronger model, so prefer it to a miss.
var destructive = regexp.MustCompile(`(?i)\b(?:irreversible|data\s+deletion|(?:drop|delete|wipe|destroy)\s+` +
	`(?:(?:[^\s.!?;]|\.[^\s.!?;])+\s+){0,6}?(?:data|tables?|volumes?|backups?|databases?))\b`)
var codePath = regexp.MustCompile(`(?i)\.(go|ts|tsx|js|py|rs|sql|java|kt)\b`)

// Difficulty classifies a title and checks additional request text for irreversible work.
func Difficulty(title, specialty string, pin Tier, failed bool, request ...string) (Work, string) {
	if w, ok := StepWork(pin); ok {
		return w, "explicit_preset"
	}
	for _, part := range append([]string{title}, request...) {
		if destructive.MatchString(part) {
			return Protected, "irreversible"
		}
	}
	text := strings.ToLower(title)
	if failed {
		return Protected, "failed_attempt"
	}
	for _, word := range []string{"migration", "security", "cve", "concurrency", "race", "deadlock", "architecture", "redesign"} {
		if regexp.MustCompile(`\b` + word + `\b`).MatchString(text) {
			return Protected, "hard_keyword"
		}
	}
	for _, word := range []string{"readme", "changelog", "typo", "wording", "markdown-only", "docs"} {
		if strings.Contains(text, word) && !codePath.MatchString(text) {
			return Routine, "easy_keyword"
		}
	}
	switch strings.ToLower(specialty) {
	case "doc", "triage":
		return Routine, "specialty"
	case "architect", "security", "lead":
		return Protected, "specialty"
	}
	return Standard, "default"
}

// ClaudeDifficultyTier is the catalog fallback for a single-runtime Claude agent.
func ClaudeDifficultyTier(work Work, rule string) Tier {
	if rule == "irreversible" || rule == "failed_attempt" || rule == "explicit_preset" && work == Protected {
		return Deep
	}
	return Balanced
}
