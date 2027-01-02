package main

import (
	"bytes"
	"encoding/json"
	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/pelletier/go-toml/v2"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/cli"
)

func runCIWaitHook(t *testing.T, stdin string) string {
	t.Helper()
	var out bytes.Buffer
	ciWaitHookCmd.SetIn(strings.NewReader(stdin))
	ciWaitHookCmd.SetOut(&out)
	t.Cleanup(func() { ciWaitHookCmd.SetIn(nil); ciWaitHookCmd.SetOut(nil) })
	if err := ciWaitHookCmd.RunE(ciWaitHookCmd, nil); err != nil {
		t.Fatalf("hook failed for %s: %v", stdin, err)
	}
	return out.String()
}

func bashHookInput(command string) string {
	data, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": command}})
	return string(data)
}

func assertHookDenies(t *testing.T, out string, deny bool) {
	t.Helper()
	var reply struct {
		Hook struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if !deny {
		if strings.TrimSpace(out) != "" {
			t.Fatalf("hook answered %q, want no output (allow)", out)
		}
		return
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil || reply.Hook.Decision != "deny" || !strings.Contains(reply.Hook.Reason, "--until-pr") {
		t.Fatalf("hook answered %q, want a deny pointing to an until-pr wakeup", out)
	}
}

func TestCIWaitHookDeniesOnlyInTaskRuns(t *testing.T) {
	dir, _, _ := secretRepo(t)
	t.Chdir(dir)
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	for _, tc := range []struct {
		stdin string
		deny  bool
	}{
		{bashHookInput("gh pr checks 66 --watch"), true},
		{bashHookInput("gh -R cheese-work/re-multica pr checks 66 --watch"), true},
		{bashHookInput("sleep 30; echo BGDONE"), true},
		// Whatever the watchdog would stop is refused here as one call.
		{bashHookInput("bash -o pipefail -c 'until ready; do sleep 2; done'"), true},
		{bashHookInput(`pwsh -Command 'while ($true) { Start-Sleep 5 }'`), true},
		{bashHookInput("gh pr checks 66"), false},
		{bashHookInput("sleep 5"), false},
		{bashHookInput(`pwsh -Command "while ($true) { Start-Sleep 5 }"`), true},
		{bashHookInput("for t in sleep watch; do command -v $t; done"), false},
		// Quoted text that nothing runs.
		{bashHookInput(`git commit -m "wait; sleep 30"`), false},
		{bashHookInput("echo 'example; gh run watch 42'"), false},
		{bashHookInput(`grep -rn 'while true; do gh pr checks 1; sleep 5; done' .`), false},
		{`{"tool_name":"Read","tool_input":{"command":"sleep 60"}}`, false},
		{`{"tool_name":"Bash","tool_input":{"command":60}}`, false},
		{`not json`, false},
	} {
		t.Run(tc.stdin, func(t *testing.T) { assertHookDenies(t, runCIWaitHook(t, tc.stdin), tc.deny) })
	}
	// An interactive session has no task config root: the hook stays out.
	t.Setenv(cli.TaskConfigRootEnv, "")
	assertHookDenies(t, runCIWaitHook(t, bashHookInput("gh run watch 1")), false)
}

// The daemon runs the hook as `"$MULTICA_CLI_PATH" ci-wait-hook`; exercise the
// built binary the same way.
func TestCIWaitHookBuiltBinary(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no login hook scripts or config
	dir, git, stage := secretRepo(t)
	stage(syntheticToken())
	bin := filepath.Join(t.TempDir(), "multica")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	args := append([]string{"build"}, cliFixtureBuildFlags...)
	build := cliFixtureGoCommand(append(args, "-o", bin, ".")...)
	build.Dir = testLaunchDir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	assertCLIFixtureBuildMode(t, bin)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell to run the hook command the way Claude Code does")
	}
	// Run the exact command string the managed settings file registers, through
	// a shell, with MULTICA_CLI_PATH pointing at the built binary.
	hookCommand := `"$MULTICA_CLI_PATH" ci-wait-hook`
	run := func(taskRoot, command string) string {
		cmd := exec.Command(sh, "-c", hookCommand)
		cmd.Env = append(os.Environ(), "MULTICA_CLI_PATH="+bin, cli.TaskConfigRootEnv+"="+taskRoot)
		cmd.Stdin = strings.NewReader(secretInput(dir, command))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("hook command exited with %v", err)
		}
		return string(out)
	}
	out := run(t.TempDir(), "git commit -qm fixture")
	if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "github-token") || strings.Contains(out, syntheticToken()) {
		t.Fatal("built hook secret decision failed")
	}
	assertHookDenies(t, run(t.TempDir(), "gh run watch 42"), true)
	assertHookDenies(t, run(t.TempDir(), "gh -R cheese-work/re-multica pr checks 66 --watch"), true)
	assertHookDenies(t, run(t.TempDir(), "gh -R cheese-work/re-multica pr checks 66"), false)
	assertHookDenies(t, run("", "gh run watch 42"), false)
	assertHookDenies(t, run(t.TempDir(), "go test ./..."), true)
	assertHookDenies(t, run(t.TempDir(), "go test ./internal/handler -run TestX"), false)
	assertHookDenies(t, run(t.TempDir(), "MULTICA_ALLOW_WHOLE_SUITE=1 bun run test"), false)
	assertHookDenies(t, run("", "bun run test"), false)
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			t.Setenv("CODEX_HOME", t.TempDir())
			env, err := execenv.Prepare(execenv.PrepareParams{WorkspacesRoot: t.TempDir(), WorkspaceID: "fixture-workspace", TaskID: "fixture-" + provider, Provider: provider}, slog.Default())
			if err != nil {
				t.Fatal(err)
			}
			path := env.ClaudeSettingsPath
			if provider == "codex" {
				path = filepath.Join(env.CodexHome, "config.toml")
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var cfg struct {
				Hooks struct {
					PreToolUse []struct{ Hooks []struct{ Command string } }
				}
			}
			if provider == "codex" {
				err = toml.Unmarshal(data, &cfg)
			} else {
				err = json.Unmarshal(data, &cfg)
			}
			if err != nil || len(cfg.Hooks.PreToolUse) == 0 {
				t.Fatal("generated guard missing")
			}
			hookCommand = cfg.Hooks.PreToolUse[0].Hooks[0].Command
			wrapped := run(t.TempDir(), "bash -c -l 'git commit --no-verify -S --no-edit'")
			if !strings.Contains(wrapped, "github-token") || strings.Contains(wrapped, syntheticToken()) {
				t.Fatal("generated payload skipped shell flag group")
			}

			if runtime.GOOS != "windows" {
				appScopeFixture(t)
				git("config", "remote.origin.pushurl", "https://github.com/acme/xy001-prod-two.git")
				if scoped := run(t.TempDir(), "git push origin HEAD"); !strings.Contains(scoped, "xy001-prod-two is outside the approved app scope") {
					t.Fatalf("generated hook did not refuse excluded app push: %s", scoped)
				}
			}

			guard := filepath.Join(t.TempDir(), "policy.py")
			if err := os.WriteFile(guard, []byte(`import json
import sys

event = json.load(sys.stdin)
command = event["tool_input"]["command"]
if "tevo-studio/example" not in command:
    sys.exit(0)
if "Fixture error" in command:
    raise RuntimeError("private policy diagnostics")
sys.exit(2 if "SAMPLE-42" in command else 0)
`), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("MULTICA_GITHUB_TEXT_GUARD_PATH", guard)
			for _, tc := range []struct {
				name, repo, title string
				unavailable, deny bool
			}{
				{"tracking key", "tevo-studio/example", "SAMPLE-42", false, true},
				{"clean title", "tevo-studio/example", "Improve search", false, false},
				{"product wording", "tevo-studio/example", "Improve AI agent search", false, false},
				{"other owner", "example-org/example", "SAMPLE-42", false, false},
				{"missing policy", "tevo-studio/example", "Improve search", true, true},
				{"failed policy", "tevo-studio/example", "Fixture error", false, true},
				{"other owner missing policy", "example-org/example", "SAMPLE-42", true, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if tc.unavailable {
						t.Setenv("MULTICA_GITHUB_TEXT_GUARD_PATH", "")
					}
					command := `"$MULTICA_GH_PATH" pr create -R ` + tc.repo + ` --title "` + tc.title + `" --body "Example"`
					out := run(t.TempDir(), command)
					if strings.Contains(out, `"permissionDecision":"deny"`) != tc.deny {
						t.Fatalf("hook returned %q, want deny %v", out, tc.deny)
					}
				})
			}

			out := run(t.TempDir(), "git commit -qm generated")
			if !strings.Contains(out, "github-token") || strings.Contains(out, syntheticToken()) {
				t.Fatal("generated payload did not invoke embedded scanner")
			}
		})
	}

}

func TestCIWaitHookWholeSuites(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	for _, tc := range []struct {
		command string
		deny    bool
	}{
		{"go test ./...", true},
		{"go test ./internal/handler", true},
		{"bun run test", true},
		{"bunx vitest run", true},
		{"go test ./internal/handler -run TestX", false},
		{"bunx vitest run tests/a.test.ts", false},
		{"pnpm --filter @multica/core test a.test.ts", false},
	} {
		t.Run(tc.command, func(t *testing.T) { assertHookDenies(t, runCIWaitHook(t, bashHookInput(tc.command)), tc.deny) })
	}
	t.Setenv(cli.TaskConfigRootEnv, "")
	assertHookDenies(t, runCIWaitHook(t, bashHookInput("go test ./...")), false)
}

func TestCIWaitHookEnvDump(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	assertEnvDump := func(command string, deny bool) {
		t.Helper()
		out := runCIWaitHook(t, bashHookInput(command))
		if strings.Contains(out, `"permissionDecision":"deny"`) != deny {
			t.Errorf("hook answered %q for %q, want deny %v", out, command, deny)
		}
	}
	assertEnvDump("podman inspect backend | cut -d= -f1", true)
	assertEnvDump("podman inspect --format '{{.State.Status}}' backend", false)
}

// The hook hands the command's working directory to the simbox guard (RC-971).
func TestCIWaitHookSimboxCheckout(t *testing.T) {
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	for name, deny := range map[string]bool{"simbox": runtime.GOOS == "linux", "unrelated": false} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "pyproject.toml"), []byte("[project]\nname = \""+name+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(map[string]any{"tool_name": "Bash", "cwd": dir, "tool_input": map[string]any{"command": "uv sync"}})
		if out := runCIWaitHook(t, string(data)); strings.Contains(out, `"permissionDecision":"deny"`) != deny {
			t.Errorf("hook answered %q in a %s checkout, want deny %v", out, name, deny)
		}
	}
}
