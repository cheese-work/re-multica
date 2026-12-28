package runpreset

import (
	"regexp"
	"strings"
)

var destructive = regexp.MustCompile(`(?i)\b(drop|delete|wipe|destroy)\b.*\b(data|table|volume|backup|database)\b`)
var codePath = regexp.MustCompile(`(?i)\.(go|ts|tsx|js|py|rs|sql|java|kt)\b`)

// Difficulty classifies the current request, never the agent's instructions.
// Explicit presets win. Destructive work and a failed try use the protected tier.
func Difficulty(text, specialty string, pin Tier, failed bool) (Work, string) {
	if w, ok := StepWork(pin); ok {
		return w, "explicit_preset"
	}
	text = strings.ToLower(text)
	if destructive.MatchString(text) {
		return Protected, "irreversible"
	}
	for _, word := range []string{"delete data", "drop table", "delete volume", "irreversible", "data deletion"} {
		if strings.Contains(text, word) {
			return Protected, "irreversible"
		}
	}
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
