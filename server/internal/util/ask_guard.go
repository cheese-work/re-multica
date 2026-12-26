package util

// The ask guard keeps agents from interrupting people for things they can
// decide themselves. settings.ask_guard_mode of a workspace turns it on:
//
//   - off (default): nothing changes;
//   - warn: the agent is told, nothing is held back;
//   - block: an agent comment that is not a question card does not notify the
//     people it names, by name or through @all, and an agent question card
//     must say which decision it asks for (agentquestion.Payload.Gate).
//
// Mentions of agents and squads, and everything a member writes, are unchanged.

import (
	"encoding/json"
	"fmt"
	"slices"
)

const (
	AskGuardSettingKey = "ask_guard_mode"
	AskGuardOff        = "off"
	AskGuardWarn       = "warn"
	AskGuardBlock      = "block"
)

// AskGuardMode reads the mode from a workspace.settings value. Anything that
// is not warn or block is off: when in doubt, let the ask through.
func AskGuardMode(settings []byte) string {
	var s struct {
		Mode string `json:"ask_guard_mode"`
	}
	if json.Unmarshal(settings, &s) == nil && (s.Mode == AskGuardWarn || s.Mode == AskGuardBlock) {
		return s.Mode
	}
	return AskGuardOff
}

// ValidateAskGuardSetting checks the key in a settings object about to be saved.
func ValidateAskGuardSetting(settings map[string]any) error {
	v, present := settings[AskGuardSettingKey]
	if s, _ := v.(string); present && s != AskGuardOff && s != AskGuardWarn && s != AskGuardBlock {
		return fmt.Errorf("%s must be off, warn or block", AskGuardSettingKey)
	}
	return nil
}

// IsPersonMention reports whether a mention of this type names people.
func IsPersonMention(mentionType string) bool {
	return mentionType == "member" || mentionType == "all"
}

// MentionsPerson reports whether content mentions a member or everyone.
func MentionsPerson(content string) bool {
	return slices.ContainsFunc(ParseMentions(content), func(m Mention) bool { return IsPersonMention(m.Type) })
}
