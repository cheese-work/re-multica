package agent

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

func claudeSettingsValues(argLists ...[]string) []string {
	var values []string
	for _, args := range argLists {
		for i := 0; i < len(args); i++ {
			if value, ok := strings.CutPrefix(args[i], "--settings="); ok {
				values = append(values, value)
			} else if args[i] == "--settings" && i+1 < len(args) {
				i++
				values = append(values, args[i])
			}
		}
	}
	return values
}

// mergeAgentClaudeSettings folds the agent's own --settings values (a file
// path, relative to the task cwd, or inline JSON) into the daemon-owned
// settings file, which buildClaudeArgs then passes as the only --settings.
// The agent's permissions, env and hooks survive beside the managed ones; on a
// conflicting scalar the managed value wins. Running it again is a no-op.
func mergeAgentClaudeSettings(managedPath, cwd string, argLists ...[]string) error {
	values := claudeSettingsValues(argLists...)
	if len(values) == 0 {
		return nil
	}
	var merged any
	for _, value := range append(values, managedPath) {
		data := []byte(value)
		if !strings.HasPrefix(strings.TrimSpace(value), "{") {
			if !filepath.IsAbs(value) && cwd != "" {
				value = filepath.Join(cwd, value)
			}
			var err error
			if data, err = os.ReadFile(value); err != nil {
				return err
			}
		}
		var settings map[string]any
		if err := json.Unmarshal(data, &settings); err != nil {
			// Inline values may hold secrets, so the error never quotes them.
			return errors.New("a --settings value is not a JSON object")
		}
		merged = mergeClaudeSettingsValue(merged, settings)
	}
	data, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	return os.WriteFile(managedPath, data, 0o600)
}

// mergeClaudeSettingsValue merges objects key by key, appends overlay array
// items that base lacks, and otherwise returns overlay.
func mergeClaudeSettingsValue(base, overlay any) any {
	switch over := overlay.(type) {
	case map[string]any:
		baseMap, ok := base.(map[string]any)
		if !ok {
			return over
		}
		out := maps.Clone(baseMap)
		for key, value := range over {
			out[key] = mergeClaudeSettingsValue(baseMap[key], value)
		}
		return out
	case []any:
		baseList, _ := base.([]any)
		out := slices.Clone(baseList)
		for _, item := range over {
			if !slices.ContainsFunc(out, func(have any) bool { return reflect.DeepEqual(have, item) }) {
				out = append(out, item)
			}
		}
		return out
	}
	return overlay
}
