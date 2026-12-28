package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/pkg/agent"
)

func stubTaskCLI(t *testing.T, path string) {
	t.Helper()
	original := resolveSelfExecutable
	t.Cleanup(func() { resolveSelfExecutable = original })
	resolveSelfExecutable = func() (string, error) { return path, nil }
}

func TestConfigureTaskCLIEnvironment(t *testing.T) {
	cliPath := filepath.Join(t.TempDir(), "Desktop App", "multica")
	stubTaskCLI(t, cliPath)
	inheritedPath := filepath.Join(t.TempDir(), "old-cli")
	t.Setenv("PATH", inheritedPath)
	env := map[string]string{"MULTICA_TOKEN": "mat_fixture"}
	if err := configureTaskCLIEnvironment(env); err != nil {
		t.Fatal(err)
	}
	if env["MULTICA_CLI_PATH"] != cliPath {
		t.Fatalf("CLI path = %q, want daemon executable %q", env["MULTICA_CLI_PATH"], cliPath)
	}
	wantPath := filepath.Dir(cliPath) + string(os.PathListSeparator) + inheritedPath
	if env["PATH"] != wantPath {
		t.Fatalf("PATH = %q, want %q", env["PATH"], wantPath)
	}
	layerCustomEnvAndHermesHome(env, map[string]string{
		"MULTICA_CLI_PATH": "other-cli",
		"multica_cli_path": "other-cli",
		"PATH":             "other-path",
	}, "", nil)
	if env["MULTICA_CLI_PATH"] != cliPath || env["PATH"] != wantPath || env["MULTICA_TOKEN"] != "mat_fixture" {
		t.Fatal("custom environment replaced the daemon CLI or task credential")
	}
	if _, ok := env["multica_cli_path"]; ok {
		t.Fatal("custom environment introduced a case alias for the daemon CLI")
	}
}

func TestConfigureTaskCLIEnvironmentResolutionFailure(t *testing.T) {
	original := resolveSelfExecutable
	t.Cleanup(func() { resolveSelfExecutable = original })
	wantErr := errors.New("executable unavailable")
	resolveSelfExecutable = func() (string, error) { return "", wantErr }
	env := map[string]string{}
	if err := configureTaskCLIEnvironment(env); !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want executable resolution failure", err)
	}
	if len(env) != 0 {
		t.Fatalf("failed resolution changed the environment: %v", env)
	}
}

func TestTaskCLICommandSurvivesShellPathOverride(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell regression; PowerShell command syntax is covered by runtime brief tests")
	}
	root := t.TempDir()
	binDir := filepath.Join(root, "Desktop App ' $ ` ;")
	staleDir := filepath.Join(root, "homebrew")
	for _, dir := range []string{binDir, staleDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cliPath := filepath.Join(binDir, "multica")
	writeTestExecutable(t, cliPath, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"))
	writeTestExecutable(t, filepath.Join(staleDir, "multica"), []byte("#!/bin/sh\nprintf '%s\\n' 'unknown flag: --assignee-picker' >&2\nexit 2\n"))
	stubTaskCLI(t, cliPath)
	env := map[string]string{}
	if err := configureTaskCLIEnvironment(env); err != nil {
		t.Fatal(err)
	}
	// A shell startup file can put a stale installation ahead of the PATH
	// that the daemon supplied to the provider process.
	profile := filepath.Join(root, "profile")
	if err := os.WriteFile(profile, []byte("PATH=\"$TASK_TEST_STALE_BIN\"\nexport PATH\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, command, want string
		wantErr             bool
	}{
		{"PATH lookup uses stale CLI", `multica`, "unknown flag: --assignee-picker\n", true},
		{"explicit CLI supports picker", `"$MULTICA_CLI_PATH"`, "issue\ncreate\n--title\nA quoted title\n--assignee-picker\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", ". \"$TASK_TEST_PROFILE\"\n"+tc.command+` issue create --title "A quoted title" --assignee-picker`)
			cmd.Env = append(os.Environ(), "TASK_TEST_PROFILE="+profile, "TASK_TEST_STALE_BIN="+staleDir)
			for key, value := range env {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.wantErr || string(out) != tc.want {
				t.Fatalf("command error = %v, output = %q; want error=%v, output=%q", err, out, tc.wantErr, tc.want)
			}
		})
	}
}

func TestConfigureGHGuardOptOut(t *testing.T) {
	t.Setenv(ghGuardEnv, "off")
	t.Setenv(prTitleStrategyEnv, "required")
	env := map[string]string{"MULTICA_CLI_PATH": "/opt/multica/multica", "PATH": "/opt/multica"}
	dir := filepath.Join(t.TempDir(), "gh-guard")
	if err := configureGHGuard(env, dir, ""); err != nil {
		t.Fatal(err)
	}
	if env["PATH"] != "/opt/multica" || env[ghGuardDirEnv] != "" || env[ghGuardTitlesEnv] != "" {
		t.Fatalf("guard changed the environment while off: %v", env)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("guard wrote %s while off (stat err=%v)", dir, err)
	}
}

func TestConfigureGHGuardRoutesGHThroughTheCLIByDefault(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell regression")
	}
	root := t.TempDir()
	binDir := filepath.Join(root, "Desktop App ' $ ` ;")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cliPath := filepath.Join(binDir, "multica")
	writeTestExecutable(t, cliPath, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"))
	inherited := "/usr/bin" + string(os.PathListSeparator) + "/bin"
	// The title rule is on unless the daemon turns it off.
	for _, tc := range []struct{ titles, want string }{{"", "required"}, {"required", "required"}, {"off", ""}} {
		t.Setenv(ghGuardEnv, "")
		t.Setenv(prTitleStrategyEnv, tc.titles)
		env := map[string]string{"MULTICA_CLI_PATH": cliPath, "PATH": inherited}
		dir := filepath.Join(root, "gh-guard"+tc.titles)
		if err := configureGHGuard(env, dir, ""); err != nil {
			t.Fatal(err)
		}
		if env[ghGuardDirEnv] != dir || env["PATH"] != dir+string(os.PathListSeparator)+inherited || env[ghGuardTitlesEnv] != tc.want {
			t.Fatalf("%s=%q: guard env = %v; want %s first on PATH and title rule %q", prTitleStrategyEnv, tc.titles, env, dir, tc.want)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `gh pr create --title "fix(x): y [squash]"`)
		cmd.Env = []string{"PATH=" + env["PATH"]}
		out, err := cmd.CombinedOutput()
		cancel()
		if want := "gh-guard\n--\npr\ncreate\n--title\nfix(x): y [squash]\n"; err != nil || string(out) != want {
			t.Fatalf("gh through the shim: err=%v output=%q, want %q", err, out, want)
		}
	}
}

// The guard refuses PRs into an upstream by its -fork sibling among the
// task's workspace repos and project github_repo resources.
func TestConfigureGHGuardPassesTaskReposToTheGuard(t *testing.T) {
	t.Setenv(ghGuardEnv, "")
	repos := []RepoData{{URL: "https://github.com/acme/app-fork"}, {URL: ""}}
	resources := []ProjectResourceData{
		{ResourceType: "github_repo", ResourceRef: []byte(`{"url":"https://github.com/acme/tool"}`)},
		{ResourceType: "doc", ResourceRef: []byte(`{"url":"https://example.com/x"}`)},
		{ResourceType: "github_repo", ResourceRef: []byte(`not json`)},
	}
	env := map[string]string{"MULTICA_CLI_PATH": "/opt/multica/multica", "PATH": "/usr/bin"}
	if err := configureGHGuard(env, filepath.Join(t.TempDir(), "gh-guard"), ghGuardRepos(repos, resources)); err != nil {
		t.Fatal(err)
	}
	if want := "https://github.com/acme/app-fork\nhttps://github.com/acme/tool"; env[ghGuardReposEnv] != want {
		t.Fatalf("%s = %q, want %q", ghGuardReposEnv, env[ghGuardReposEnv], want)
	}
}

// RC-330: the guard directory also routes sleep and watch through the CLI, so
// every runtime's shell meets the wait guard before a poll starts.
func TestConfigureGHGuardRoutesWaitsThroughTheCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shims only")
	}
	t.Setenv(ghGuardEnv, "")
	root := t.TempDir()
	cliPath := filepath.Join(root, "multica")
	writeTestExecutable(t, cliPath, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"))
	env := map[string]string{"MULTICA_CLI_PATH": cliPath, "PATH": "/usr/bin" + string(os.PathListSeparator) + "/bin"}
	if err := configureGHGuard(env, filepath.Join(root, "gh-guard"), ""); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ command, want string }{
		{"sleep 30", "wait-guard\n--\nsleep\n30\n"},
		{"watch -n 5 date", "wait-guard\n--\nwatch\n-n\n5\ndate\n"},
		{"timeout 120 kubectl wait pod/web", "wait-guard\n--\ntimeout\n120\nkubectl\nwait\npod/web\n"},
	} {
		command, want := tc.command, tc.want
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
		cmd.Env = []string{"PATH=" + env["PATH"]}
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil || string(out) != want {
			t.Errorf("%s through the shim: err=%v output=%q, want %q", command, err, out, want)
		}
	}
}

// RC-330 review: Windows tasks get the POSIX wait shims too, so Git Bash (the
// shell Claude Code and other runtimes use there) meets the wait guard.
func TestGuardShimsCoverWaitsOnEveryOS(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		shims := guardShims("/opt/multica", goos)
		for _, name := range []string{"sleep", "watch", "timeout"} {
			if want := "#!/bin/sh\nexec '/opt/multica' wait-guard -- " + name + " \"$@\"\n"; shims[name] != want {
				t.Errorf("%s: %s shim = %q, want %q", goos, name, shims[name], want)
			}
		}
		if _, ok := shims["gh.cmd"]; ok != (goos == "windows") {
			t.Errorf("%s: gh.cmd present = %v", goos, ok)
		}
		for _, name := range ciguard.SimboxBinaries {
			if _, ok := shims[name]; ok != (goos == "linux") {
				t.Errorf("%s: %s shim present = %v", goos, name, ok)
			}
		}
	}
}

// RC-491: lookups of real tools recognise shims by content, so every shim the
// daemon writes must be recognised, and no other wrapper.
func TestEveryGuardShimIsRecognised(t *testing.T) {
	dir := t.TempDir()
	recognised := func(name, body string) bool {
		t.Helper()
		path := filepath.Join(dir, name)
		writeTestExecutable(t, path, []byte(body))
		return agent.IsGuardShim(path)
	}
	for _, goos := range []string{"linux", "darwin", "windows"} {
		for name, body := range guardShims("/opt/Desktop App ' $ %/multica", goos) {
			if !recognised(goos+"-"+name, body) {
				t.Errorf("%s: %s shim not recognised: %q", goos, name, body)
			}
		}
	}
	for name, body := range map[string]string{
		"gh-proxy":     "#!/bin/sh\nexec \"$MULTICA_CLI_PATH\" repo gh-proxy -- \"$@\"\n",
		"gh-proxy.cmd": "@echo off\r\n\"%MULTICA_CLI_PATH%\" repo gh-proxy -- %*\r\n",
		"wrapper":      "#!/bin/sh\nexec /usr/bin/timeout \"$@\"\n",
		"binary":       "\x7fELF' wait-guard -- ",
	} {
		if recognised(name, body) {
			t.Errorf("%s taken for a guard shim", name)
		}
	}
	if agent.IsGuardShim(dir) || agent.IsGuardShim(filepath.Join(dir, "missing")) {
		t.Error("a directory or a missing file taken for a guard shim")
	}
}
