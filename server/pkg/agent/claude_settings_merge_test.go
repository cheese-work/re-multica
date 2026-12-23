package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const managedCIWaitHook = `"$MULTICA_CLI_PATH" ci-wait-hook`

type claudeSettingsForTest struct {
	Permissions struct {
		Deny []string `json:"deny"`
	} `json:"permissions"`
	Env   map[string]string `json:"env"`
	Hooks struct {
		PreToolUse []struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"PreToolUse"`
	} `json:"hooks"`
	SkillOverrides map[string]string `json:"skillOverrides"`
}

func (s claudeSettingsForTest) hookCommands() []string {
	var out []string
	for _, entry := range s.Hooks.PreToolUse {
		for _, hook := range entry.Hooks {
			out = append(out, hook.Command)
		}
	}
	return out
}

// runClaudeWithSettings runs Execute against a fake claude that copies the
// file named by the last --settings flag, and returns that file's content.
func runClaudeWithSettings(t *testing.T, opts ExecOptions) (claudeSettingsForTest, []byte) {
	t.Helper()
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen-settings.json")
	fakePath := filepath.Join(dir, "claude")
	script := "#!/bin/sh\n" +
		"prev=''\n" +
		"for a in \"$@\"; do if [ \"$prev\" = '--settings' ]; then cp \"$a\" '" + seen + "'; fi; prev=\"$a\"; done\n" +
		"IFS= read -r _\n" +
		"printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"session_id\":\"sess-settings\",\"result\":\"done\"}'\n"
	writeTestExecutable(t, fakePath, []byte(script))
	backend, err := New("claude", Config{ExecutablePath: fakePath, Env: map[string]string{"IS_SANDBOX": "1"}, Logger: slog.Default()})
	if err != nil {
		t.Fatalf("new claude backend: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	opts.Timeout = 5 * time.Second
	session, err := backend.Execute(ctx, "prompt-ignored", opts)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	go func() {
		for range session.Messages {
		}
	}()
	select {
	case <-session.Result:
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for result")
	}
	data, err := os.ReadFile(seen)
	if err != nil {
		t.Fatalf("fake claude got no --settings file: %v", err)
	}
	var got claudeSettingsForTest
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("settings seen by claude are not JSON: %v\n%s", err, data)
	}
	return got, data
}

func writeManagedClaudeSettings(t *testing.T) (string, []byte) {
	t.Helper()
	data := []byte(`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"\"$MULTICA_CLI_PATH\" ci-wait-hook"}]}]},` +
		`"skillOverrides":{"hidden-skill":"off"},"permissions":{"deny":["Skill(hidden-skill)"]}}`)
	path := filepath.Join(t.TempDir(), "claude-runtime-skill-settings.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, data
}

func TestClaudeKeepsAgentSettingsBesideManagedHook(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fixture is POSIX-only")
	}
	agentSettings := `{"permissions":{"deny":["Read(.env)"]},"env":{"AGENT_FLAG":"kept"},` +
		`"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"agent-audit-hook"}]}]}}`
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "agent.json"), []byte(agentSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		extraArgs  []string
		customArgs []string
	}{
		{name: "separate value", customArgs: []string{"--settings", filepath.Join(cwd, "agent.json")}},
		{name: "equals value", customArgs: []string{"--settings=" + filepath.Join(cwd, "agent.json")}},
		{name: "relative path from the task cwd", customArgs: []string{"--settings", "agent.json"}},
		{name: "inline JSON", customArgs: []string{"--settings", agentSettings}},
		{name: "daemon default args", extraArgs: []string{"--settings=agent.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			managed, _ := writeManagedClaudeSettings(t)
			got, data := runClaudeWithSettings(t, ExecOptions{Cwd: cwd, ClaudeSettingsPath: managed, ExtraArgs: tc.extraArgs, CustomArgs: tc.customArgs})
			if !slices.Contains(got.Permissions.Deny, "Read(.env)") || !slices.Contains(got.Permissions.Deny, "Skill(hidden-skill)") {
				t.Fatalf("deny rules = %v, want the agent's Read(.env) and the managed skill rule\n%s", got.Permissions.Deny, data)
			}
			if got.Env["AGENT_FLAG"] != "kept" {
				t.Fatalf("agent env lost: %v", got.Env)
			}
			if hooks := got.hookCommands(); !slices.Contains(hooks, "agent-audit-hook") || !slices.Contains(hooks, managedCIWaitHook) {
				t.Fatalf("PreToolUse hooks = %v, want the agent hook and the managed CI wait hook", hooks)
			}
			if got.SkillOverrides["hidden-skill"] != "off" {
				t.Fatalf("managed skill override lost: %v", got.SkillOverrides)
			}
		})
	}
}

func TestClaudeManagedSettingsUnchangedWithoutAgentSettings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fixture is POSIX-only")
	}
	managed, want := writeManagedClaudeSettings(t)
	_, data := runClaudeWithSettings(t, ExecOptions{Cwd: t.TempDir(), ClaudeSettingsPath: managed, CustomArgs: []string{"--max-turns", "7"}})
	if string(data) != string(want) {
		t.Fatalf("managed settings changed without agent settings:\ngot  %s\nwant %s", data, want)
	}
}

func TestMergeAgentClaudeSettingsIsRepeatableAndKeepsManagedFileOnError(t *testing.T) {
	managed, _ := writeManagedClaudeSettings(t)
	agentArgs := []string{"--settings", `{"permissions":{"deny":["Read(.env)"]}}`}
	if err := mergeAgentClaudeSettings(managed, "", agentArgs); err != nil {
		t.Fatal(err)
	}
	once, _ := os.ReadFile(managed)
	if err := mergeAgentClaudeSettings(managed, "", agentArgs); err != nil {
		t.Fatal(err)
	}
	if twice, _ := os.ReadFile(managed); string(twice) != string(once) {
		t.Fatalf("second merge changed the file:\nonce  %s\ntwice %s", once, twice)
	}
	for _, bad := range []string{"--settings=missing.json", `--settings={"env":"secret-value"`} {
		err := mergeAgentClaudeSettings(managed, t.TempDir(), []string{bad})
		if err == nil || strings.Contains(err.Error(), "secret-value") {
			t.Fatalf("merge(%q) error = %v, want an error that does not quote the value", bad, err)
		}
		if after, _ := os.ReadFile(managed); string(after) != string(once) {
			t.Fatalf("failed merge rewrote the managed file: %s", after)
		}
	}
}

func TestClaudeRefusesLaunchWhenAgentSettingsCannotMerge(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fixture is POSIX-only")
	}
	for _, tc := range []struct {
		name       string
		customArgs []string
		readOnly   bool
	}{
		{name: "unreadable path", customArgs: []string{"--settings", "missing-agent.json"}},
		{name: "invalid inline JSON", customArgs: []string{`--settings={"permissions":`}},
		{name: "managed file not writable", customArgs: []string{"--settings", `{"env":{"AGENT_FLAG":"kept"}}`}, readOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.readOnly && os.Geteuid() == 0 {
				t.Skip("root can write a read-only file")
			}
			dir := t.TempDir()
			started := filepath.Join(dir, "started")
			fakePath := filepath.Join(dir, "claude")
			writeTestExecutable(t, fakePath, []byte("#!/bin/sh\ntouch '"+started+"'\nIFS= read -r _\n"+
				"printf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"session_id\":\"s\",\"result\":\"done\"}'\n"))
			backend, err := New("claude", Config{ExecutablePath: fakePath, Env: map[string]string{"IS_SANDBOX": "1"}, Logger: slog.Default()})
			if err != nil {
				t.Fatal(err)
			}
			managed, want := writeManagedClaudeSettings(t)
			if tc.readOnly {
				if err := os.Chmod(managed, 0o400); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			session, err := backend.Execute(ctx, "prompt-ignored", ExecOptions{Cwd: dir, Timeout: 5 * time.Second, ClaudeSettingsPath: managed, CustomArgs: tc.customArgs})
			if err == nil {
				for range session.Messages {
				}
				<-session.Result
				t.Fatal("Execute launched claude although the agent's --settings could not be merged")
			}
			if _, statErr := os.Stat(started); statErr == nil {
				t.Fatal("fake claude started")
			}
			if got, _ := os.ReadFile(managed); string(got) != string(want) {
				t.Fatalf("managed settings changed: %s", got)
			}
		})
	}
}
