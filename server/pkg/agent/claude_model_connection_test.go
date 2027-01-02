package agent

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestManagedClaudePreservesDaemonToolEnvironment(t *testing.T) {
	t.Setenv("GH_TOKEN", "host-fixture")
	t.Setenv("GH_CONFIG_DIR", "/host-gh")
	t.Setenv(CommentLintScriptEnv, "/host-lint.py")
	t.Setenv("ANTHROPIC_API_KEY", "host-model-fixture")
	t.Setenv("GIT_CONFIG_PARAMETERS", "host-git-fixture")
	daemon := map[string]string{
		CommentLintScriptEnv:             "/fixture/task-lint.py",
		ManagedGHAuthEnv:                 "1",
		IsolateHostGHEnv:                 "1",
		ManagedGHProxyEnv:                "1",
		ManagedGHRealBinEnv:              "/fixture/real-gh",
		"GH_CONFIG_DIR":                  "/fixture/task-gh",
		"GH_TOKEN":                       "daemon-fixture",
		"MULTICA_ISOLATED_GH_CONFIG_DIR": "/fixture/task-gh",
		"GIT_CONFIG_COUNT":               "1",
		"GIT_CONFIG_KEY_0":               "user.name",
		"GIT_CONFIG_VALUE_0":             "Fixture Bot",
		"MULTICA_AUTOPILOT_RUN_ID":       "fixture-run",
		"MULTICA_QUICK_CREATE_TASK_ID":   "fixture-task",
		"ANTHROPIC_BASE_URL":             "http://model-override.invalid",
		"ANTHROPIC_API_KEY":              "agent-model-fixture",
	}
	connection := ManagedClaudeConnection{ConfigDir: "/fixture/claude", Endpoint: "http://127.0.0.1:1337", Token: "model-lease-fixture"}
	env := connection.environment(daemon)
	for key, value := range daemon {
		if !strings.HasPrefix(key, "ANTHROPIC_") && !slices.Contains(env, key+"="+value) {
			t.Errorf("daemon setting %s did not reach Claude", key)
		}
	}
	for _, entry := range env {
		if strings.Contains(entry, "host-") || strings.Contains(entry, "agent-model-fixture") || strings.Contains(entry, "model-override.invalid") {
			t.Error("host or agent override reached Claude")
		}
	}
	for _, entry := range []string{"ANTHROPIC_AUTH_TOKEN=" + connection.Token, "ANTHROPIC_BASE_URL=" + connection.Endpoint} {
		if !slices.Contains(env, entry) {
			t.Error("managed model setting did not reach Claude")
		}
	}
}

func TestManagedClaudeUses200KContext(t *testing.T) {
	const setting = "CLAUDE_CODE_DISABLE_1M_CONTEXT"
	t.Setenv(setting, "0")
	connection := ManagedClaudeConnection{}
	env := connection.environment(map[string]string{setting: "0"})
	if !slices.Contains(env, setting+"=1") || slices.Contains(env, setting+"=0") {
		t.Fatal("managed Claude must use the 200K context even when the host requests 1M")
	}
}

func TestManagedClaudeCustomOptionsAllowlist(t *testing.T) {
	custom := map[string]string{"LANG": "fr_FR.UTF-8", "NO_COLOR": "1", "PATH": "/override",
		"GH_TOKEN": "custom-fixture", "GIT_CONFIG_KEY_0": "custom-git", "ANTHROPIC_API_KEY": "custom-model",
		CommentLintScriptEnv: "/agent-lint.py"}
	want := map[string]string{"LANG": "fr_FR.UTF-8", "NO_COLOR": "1"}
	if got := ManagedClaudeCustomEnv(custom); !maps.Equal(got, want) {
		t.Fatal("managed custom environment did not match the presentation allowlist")
	}
	if got := managedClaudeMaxTurns([]string{"--settings", "/fixture/bad", "--max-turns=3", "--max-turns", "5"}, 2); got != 5 {
		t.Fatalf("managed max turns = %d, want 5", got)
	}
	if got := managedClaudeMaxTurns([]string{"--max-turns", "--model", "wrong", "--max-turns=-1"}, 2); got != 2 {
		t.Fatalf("invalid max turns = %d, want fallback 2", got)
	}
}

func TestManagedClaudeCompaction(t *testing.T) {
	if got := managedClaudeCompaction([]string{"--settings", "ignored", "--autocompact", "150000"}); !slices.Equal(got, []string{"--autocompact", "150000"}) {
		t.Fatal(got)
	}
	if got := managedClaudeCompaction([]string{"--autocompact", "--settings"}); got != nil {
		t.Fatal(got)
	}
}
