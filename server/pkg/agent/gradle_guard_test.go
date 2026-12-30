package agent

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestOpenCodeGradleGuardConfig(t *testing.T) {
	taskRoot := t.TempDir()
	cfg := Config{
		BuiltinRuntime: true, CLIVersion: "1.18.35",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Env: map[string]string{
			"MULTICA_TASK_CONFIG_ROOT": taskRoot,
			"OPENCODE_CONFIG_CONTENT": `{
				// OpenCode accepts comments and trailing commas.
				"model":"fixture/model",
				"plugin":[["user-plugin",{"option":true}],],
			}`,
		},
	}
	env, err := openCodeEnvironment(cfg, ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	content, _ := lastAgentEnvValue(env, "OPENCODE_CONFIG_CONTENT")
	var settings struct {
		Model  string
		Plugin []json.RawMessage
	}
	if err := json.Unmarshal([]byte(content), &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Model != "fixture/model" || len(settings.Plugin) != 2 ||
		string(settings.Plugin[0]) != `["user-plugin",{"option":true}]` {
		t.Fatalf("expected the original settings and one additional plugin: %s", content)
	}
	var spec string
	if err := json.Unmarshal(settings.Plugin[1], &spec); err != nil {
		t.Fatal(err)
	}
	entry, err := url.Parse(spec)
	if err != nil || entry.Scheme != "file" {
		t.Fatalf("expected a local plugin entry, got %q", spec)
	}
	name := filepath.Base(entry.Path)
	data, err := os.ReadFile(filepath.Join(taskRoot, name))
	if err != nil || !strings.Contains(string(data), "tool.execute.before") {
		t.Fatalf("expected a task-local pre-tool plugin, error: %v", err)
	}
	if _, err := openCodeEnvironment(cfg, ExecOptions{CustomArgs: []string{"--pure"}}); err == nil {
		t.Fatal("expected an error when pure mode would disable the guard")
	}
}

func TestMuseGradleGuardConfig(t *testing.T) {
	configDir, taskRoot := t.TempDir(), t.TempDir()
	museDir := filepath.Join(configDir, "muse")
	if err := os.Mkdir(museDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const settings = `{"managed_hooks_path":"existing.json","managed_hooks_env_vars":["CI_CHECK"]}`
	if err := os.WriteFile(filepath.Join(museDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	const original = `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"true"}]}]}}`
	originalPath := filepath.Join(museDir, "existing.json")
	if err := os.WriteFile(originalPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	args, err := museGradleGuard([]string{"XDG_CONFIG_HOME=" + configDir}, taskRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 4 || args[0] != "--config" || args[2] != "--config" {
		t.Fatalf("expected two process-scoped config overrides, got %v", args)
	}
	var file string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(args[1], "managed_hooks_path=")), &file); err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(file) != taskRoot {
		t.Fatalf("guard file escaped the task config directory: %s", file)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Hooks map[string][]json.RawMessage
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	hooks := config.Hooks["PreToolUse"]
	if len(hooks) != 2 || !strings.Contains(string(hooks[0]), `"command":"true"`) ||
		!strings.Contains(string(hooks[1]), "ci-wait-hook") {
		t.Fatalf("expected both pre-tool hook groups: %s", data)
	}
	var guard struct {
		Matcher string
	}
	if err := json.Unmarshal(hooks[1], &guard); err != nil {
		t.Fatal(err)
	}
	matcher, err := regexp.Compile("^(?:" + guard.Matcher + ")$")
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"bash", "monitor", "bash_input", "read_file", "search"} {
		if !matcher.MatchString(tool) {
			t.Errorf("Gradle guard hook does not match Muse tool %q", tool)
		}
	}
	var keys []string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(args[3], "managed_hooks_env_vars=")), &keys); err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"CI_CHECK", "MULTICA_CLI_PATH", "MULTICA_TASK_CONFIG_ROOT", "GRADLE_USER_HOME"}
	if runtime.GOOS == "windows" {
		wantKeys = append(wantKeys, "USERPROFILE")
	}
	if !slices.Equal(keys, wantKeys) {
		t.Fatalf("unexpected hook environment allowlist: %v", keys)
	}
	data, err = os.ReadFile(originalPath)
	if err != nil || string(data) != original {
		t.Fatalf("expected original managed hook file to be preserved: %v", err)
	}
}
