package agent

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/multica-ai/multica/server/internal/util"
)

//go:embed opencode_gradle_guard.mjs
var openCodeGradleHook []byte

func openCodeGradleGuard(taskRoot, config string) (string, error) {
	settings := map[string]json.RawMessage{}
	if strings.TrimSpace(config) != "" {
		data, err := util.StripJSONC([]byte(config))
		if err != nil || json.Unmarshal(data, &settings) != nil || settings == nil {
			return "", errors.New("expected OpenCode inline config to be a JSON object")
		}
	}

	var plugins []json.RawMessage
	if raw := settings["plugin"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &plugins); err != nil {
			return "", errors.New("expected OpenCode inline plugin config to be an array")
		}
	}

	// Keep executable config outside the checkout. OpenCode treats file URLs
	// as local plugins and merges this entry with plugins in other scopes.
	name, err := writeTaskGradleHook(taskRoot, "opencode-gradle-guard-*.mjs", openCodeGradleHook)
	if err != nil {
		return "", err
	}
	path := filepath.ToSlash(name)
	if runtime.GOOS == "windows" {
		path = "/" + path
	}
	localPlugin := (&url.URL{Scheme: "file", Path: path}).String()
	spec, err := json.Marshal(localPlugin)
	if err != nil {
		return "", err
	}
	settings["plugin"], err = json.Marshal(append(plugins, spec))
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(settings)
	return string(data), err
}

func museGradleGuard(env []string, taskRoot string) ([]string, error) {
	configDir, _ := lastAgentEnvValue(env, "XDG_CONFIG_HOME")
	if configDir == "" {
		homeKey := "HOME"
		if runtime.GOOS == "windows" {
			homeKey = "USERPROFILE"
		}
		home, _ := lastAgentEnvValue(env, homeKey)
		configDir = filepath.Join(home, ".config")
	}
	configDir = filepath.Join(configDir, "muse")
	var settings struct {
		Path string   `json:"managed_hooks_path"`
		Env  []string `json:"managed_hooks_env_vars"`
	}
	if err := readOptionalMuseSettings(filepath.Join(configDir, "settings.json"), &settings); err != nil {
		return nil, err
	}

	// Preserve the operator's managed hooks in the overlay. Muse independently
	// loads user and project hooks. Only explicitly allowed keys reach the
	// hook process, so pass paths and no tokens or provider credentials.
	var managed struct {
		SchemaVersion json.RawMessage              `json:"schema_version,omitempty"`
		Hooks         map[string][]json.RawMessage `json:"hooks"`
	}
	if settings.Path != "" {
		path := settings.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(configDir, path)
		}
		if err := readOptionalMuseSettings(path, &managed); err != nil {
			return nil, err
		}
	}
	if managed.Hooks == nil {
		managed.Hooks = make(map[string][]json.RawMessage)
	}

	handler := map[string]any{
		"type":           "command",
		"command":        `"$MULTICA_CLI_PATH" ci-wait-hook || { echo 'The Gradle guard failed.' >&2; exit 2; }`,
		"commandWindows": `"%MULTICA_CLI_PATH%" ci-wait-hook || (echo The Gradle guard failed. 1>&2 & exit /b 2)`,
	}
	// Enterprise hook documents require named handlers and millisecond
	// deadlines. Mixing the two handler formats invalidates the entire file.
	strict, err := museManagedHooksUseNames(managed.Hooks)
	if err != nil {
		return nil, err
	}
	if strict {
		handler["name"] = "multica-gradle-guard"
		handler["timeout_ms"] = 10000
		if runtime.GOOS == "windows" {
			handler["command"] = handler["commandWindows"]
		}
		delete(handler, "commandWindows")
	} else {
		handler["timeout"] = 10
	}
	hook, err := json.Marshal(map[string]any{
		"matcher": "bash|read_file|search", "hooks": []any{handler},
	})
	if err != nil {
		return nil, err
	}
	managed.Hooks["PreToolUse"] = append(managed.Hooks["PreToolUse"], hook)
	encoded, err := json.Marshal(managed)
	if err != nil {
		return nil, err
	}
	file, err := writeTaskGradleHook(taskRoot, "muse-gradle-hooks-*.json", encoded)
	if err != nil {
		return nil, err
	}

	guardEnv := []string{"MULTICA_CLI_PATH", "MULTICA_TASK_CONFIG_ROOT", "GRADLE_USER_HOME"}
	if runtime.GOOS == "windows" {
		guardEnv = append(guardEnv, "USERPROFILE")
	}
	for _, key := range guardEnv {
		if !slices.ContainsFunc(settings.Env, func(existing string) bool { return strings.EqualFold(existing, key) }) {
			settings.Env = append(settings.Env, key)
		}
	}
	keys, err := json.Marshal(settings.Env)
	if err != nil {
		return nil, err
	}
	fileArg, err := json.Marshal(file)
	if err != nil {
		return nil, err
	}
	return []string{"--config", "managed_hooks_path=" + string(fileArg), "--config", "managed_hooks_env_vars=" + string(keys)}, nil
}

func museManagedHooksUseNames(hooks map[string][]json.RawMessage) (bool, error) {
	for _, groups := range hooks {
		for _, raw := range groups {
			var group struct {
				Hooks []map[string]json.RawMessage `json:"hooks"`
			}
			if err := json.Unmarshal(raw, &group); err != nil {
				return false, errors.New("invalid Muse managed hook group")
			}
			for _, handler := range group.Hooks {
				if handler["name"] != nil || handler["timeout_ms"] != nil {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func readOptionalMuseSettings(path string, dst any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return fmt.Errorf("invalid Muse hook settings in %s", path)
	}
	return nil
}

func writeTaskGradleHook(taskRoot, pattern string, data []byte) (string, error) {
	file, err := os.CreateTemp(taskRoot, pattern)
	if err != nil {
		return "", err
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}
