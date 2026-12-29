package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/cli"
)

func TestBootstrapRegistered(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"bootstrap"})
	if err != nil || cmd.Name() != "bootstrap" {
		t.Fatalf("root command did not resolve bootstrap: %v", err)
	}
}

func TestBootstrapLocalPlugin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture is a Unix shell plugin")
	}
	t.Chdir(t.TempDir())
	t.Setenv("MULTICA_AGENT_ID", "")
	t.Setenv("MULTICA_TASK_ID", "")
	t.Setenv("MULTICA_TOKEN", "")
	t.Setenv(cli.TaskConfigRootEnv, "")
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	script := "#!/bin/sh\nprintf '<%s>' \"$@\"\ncase \"$1\" in --check) exit 1;; --undo) exit 2;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "multica-agent-bootstrap"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		args   []string
		output string
		code   int
	}{
		{name: "apply", output: "<>"},
		{name: "check", args: []string{"--check"}, output: "<--check>", code: 1},
		{name: "undo", args: []string{"--force", "--undo"}, output: "<--undo><--force>", code: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			cmd := newBootstrapCommand()
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			cmd.SetArgs(append([]string{}, tc.args...))
			cmd.SetOut(&output)
			err := cmd.Execute()
			var exit *childExitError
			if (tc.code == 0 && err != nil) || (tc.code != 0 && (!errors.As(err, &exit) || exit.code != tc.code)) {
				t.Fatalf("got %v, want exit %d", err, tc.code)
			}
			if output.String() != tc.output {
				t.Fatalf("got output %q, want %q", output.String(), tc.output)
			}
		})
	}
	for _, tc := range []struct {
		name, task, want string
		args             []string
	}{
		{name: "task", task: "task-identity", want: "daemon-managed task"},
		{name: "check and apply flags", args: []string{"--check", "--force"}, want: "check"},
		{name: "conflicting actions", args: []string{"--check", "--undo"}, want: "undo"},
		{name: "missing plugin", want: "put it on PATH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MULTICA_TASK_ID", tc.task)
			if tc.name == "missing plugin" {
				t.Setenv("PATH", t.TempDir())
			}
			var output bytes.Buffer
			cmd := newBootstrapCommand()
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			cmd.SetOut(&output)
			cmd.SetArgs(append([]string{}, tc.args...))
			if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), tc.want) || output.Len() != 0 {
				t.Fatalf("err = %v, output = %q; want %q and no plugin call", err, output.String(), tc.want)
			}
		})
	}
}
