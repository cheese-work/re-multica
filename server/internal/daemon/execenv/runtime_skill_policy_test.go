package execenv

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPrepareClaudeSkillSettings(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	path, err := prepareClaudeSkillSettings(root, []RuntimeSkillRefForEnv{
		{Root: "provider", Key: "review-dir", Name: "review"},
		{Root: "plugin", Key: "paper:design-to-code", Plugin: "paper@market"},
	}, nil)
	if err != nil {
		t.Fatalf("prepareClaudeSkillSettings: %v", err)
	}
	if path == "" {
		t.Fatal("expected task-local settings path")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	var got struct {
		SkillOverrides map[string]string `json:"skillOverrides"`
		Permissions    struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if got.SkillOverrides["review"] != "off" {
		t.Fatalf("ordinary skill override = %q, want off", got.SkillOverrides["review"])
	}
	if _, exists := got.SkillOverrides["paper:design-to-code"]; exists {
		t.Fatal("plugin skills must not use Claude's unsupported skillOverrides path")
	}
	for _, want := range []string{
		"Skill(review)",
		"Skill(review *)",
		"Skill(paper:design-to-code)",
		"Skill(paper:design-to-code *)",
	} {
		found := false
		for _, rule := range got.Permissions.Deny {
			found = found || rule == want
		}
		if !found {
			t.Errorf("missing deny rule %q in %v", want, got.Permissions.Deny)
		}
	}

	cleared, err := prepareClaudeSkillSettings(root, nil, nil)
	if err != nil {
		t.Fatalf("clear settings: %v", err)
	}
	if data, err := os.ReadFile(cleared); err != nil || cleared != path || strings.Contains(string(data), "skillOverrides") || strings.Contains(string(data), "Skill(") {
		t.Fatalf("cleared settings %q = %s (%v), want the same file without skill policy", cleared, data, err)
	}
}

// Every Claude task gets the CI wait hook, with or without skill policy and
// whatever the CLI version or supplement support.
func TestClaudeSettingsAlwaysCarryCIWaitHook(t *testing.T) {
	t.Parallel()
	for _, disabled := range [][]RuntimeSkillRefForEnv{nil, {{Root: "provider", Key: "review", Name: "review"}}} {
		path, err := prepareClaudeSkillSettings(t.TempDir(), disabled, nil)
		if err != nil || path == "" {
			t.Fatalf("prepareClaudeSkillSettings: %q, %v", path, err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Hooks struct {
				PreToolUse []struct {
					Matcher string `json:"matcher"`
					Hooks   []struct {
						Type    string `json:"type"`
						Command string `json:"command"`
					} `json:"hooks"`
				} `json:"PreToolUse"`
			} `json:"hooks"`
		}
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		pre := got.Hooks.PreToolUse
		if len(pre) != 1 || pre[0].Matcher != "Bash|Read|Grep" || len(pre[0].Hooks) != 1 || pre[0].Hooks[0].Type != "command" || pre[0].Hooks[0].Command != `"$MULTICA_CLI_PATH" ci-wait-hook` {
			t.Fatalf("settings %s lack the CI wait hook", data)
		}
	}
}

// Every Claude task also gets the hook that keeps large tool output out of the
// model context. Read is left out: its output is what an edit matches against.
func TestClaudeSettingsCarryToolSpoolHook(t *testing.T) {
	t.Parallel()
	path, err := prepareClaudeSkillSettings(t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	post := got.Hooks["PostToolUse"]
	if len(post) != 1 || post[0].Matcher != "Bash|Grep|WebFetch|TaskOutput|mcp__.*" || len(post[0].Hooks) != 1 || post[0].Hooks[0].Command != `"$MULTICA_CLI_PATH" tool-spool-hook` {
		t.Fatalf("settings %s lack the tool spool hook", data)
	}
	if !slices.Contains(HermesTaskEnvPassthroughNames(), "MULTICA_TOOL_OUTPUT_DIR") {
		t.Fatal("Hermes tool subprocesses cannot reach the spool directory")
	}
}

func TestEnsureCodexDisabledSkillsConfig(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	configPath := filepath.Join(root, "config.toml")
	if err := os.WriteFile(configPath, []byte("model = \"gpt-5\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureCodexDisabledSkillsConfig(configPath, root, []RuntimeSkillRefForEnv{
		{Root: "provider", Key: "review"},
		{Root: "universal", Key: "shared/release"},
		{Root: "provider", Key: "../escape"},
	}, nil); err != nil {
		t.Fatalf("ensureCodexDisabledSkillsConfig: %v", err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if strings.Count(content, "[[skills.config]]") != 2 {
		t.Fatalf("disabled entry count mismatch:\n%s", content)
	}
	wantProvider := filepath.ToSlash(filepath.Join(root, "skills", "review", "SKILL.md"))
	if !strings.Contains(content, wantProvider) {
		t.Fatalf("missing provider skill path %q:\n%s", wantProvider, content)
	}
	if strings.Contains(content, "escape") {
		t.Fatalf("unsafe key leaked into config:\n%s", content)
	}
}

func TestRuntimeSkillPoliciesYieldToWorkspaceSkills(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	workspaceSkills := []SkillContextForEnv{{Name: "Review"}}
	settingsPath, err := prepareClaudeSkillSettings(root, []RuntimeSkillRefForEnv{
		{Root: "provider", Key: "review-dir", Name: "review"},
	}, workspaceSkills)
	if err != nil {
		t.Fatalf("prepareClaudeSkillSettings: %v", err)
	}
	if data, _ := os.ReadFile(settingsPath); strings.Contains(string(data), "Skill(") || strings.Contains(string(data), `"review"`) {
		t.Fatalf("workspace-owned Claude skill was disabled via %s", data)
	}

	configPath := filepath.Join(root, "config.toml")
	if err := ensureCodexDisabledSkillsConfig(configPath, root, []RuntimeSkillRefForEnv{
		{Root: "provider", Key: "review"},
	}, workspaceSkills); err != nil {
		t.Fatalf("ensureCodexDisabledSkillsConfig: %v", err)
	}
	if data, err := os.ReadFile(configPath); err == nil && strings.Contains(string(data), "[[skills.config]]") {
		t.Fatalf("workspace-owned Codex skill was disabled:\n%s", data)
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
