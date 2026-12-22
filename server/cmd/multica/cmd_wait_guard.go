package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/ciguard"
)

// waitGuardCmd backs the daemon's sleep, watch and timeout shims, which sit
// beside the gh shim on every task PATH whatever the agent runtime. In a task
// it refuses `watch`, a sleep of ciguard.SleepLimitSeconds or more, a timeout
// of ciguard.TimeoutLimitSeconds or more around a wait, and a sleep inside a
// poll loop of the shell that ran it. That shell is stopped too, so the loop
// cannot spin on refused sleeps. Everything else runs the real command. A
// command run by absolute path skips the shim: this steers agents to wakeups,
// it is not a sandbox.
var waitGuardCmd = &cobra.Command{
	Use:                "wait-guard -- sleep|watch|timeout [arguments]",
	Short:              "Refuse polling waits in task runs, then run the real command",
	Hidden:             true,
	DisableFlagParsing: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		parent := os.Getppid()
		code, err := waitGuard(args, os.Getenv, func() string { return processCommandLine(parent) }, func() { stopProcess(parent) }, os.Stdout, os.Stderr)
		if err != nil {
			return err
		}
		if code != 0 {
			os.Exit(code)
		}
		return nil
	},
}

func init() {
	rootCmd.AddCommand(waitGuardCmd)
}

// waitGuard returns the exit code of the real command, or 2 when it refused
// the wait. Without MULTICA_GH_GUARD_DIR (no task) it refuses nothing.
func waitGuard(args []string, getenv func(string) string, parentCommand func() string, stopParent func(), stdout, stderr io.Writer) (int, error) {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return 0, errors.New("wait-guard: missing command")
	}
	guardDir := strings.TrimSpace(getenv("MULTICA_GH_GUARD_DIR"))
	if guardDir != "" {
		reason := ciguard.CheckArgs(args)
		stop := false
		if parent := strings.TrimPrefix(parentCommand(), "-"); reason == "" && filepath.Base(args[0]) == "sleep" && isShellCommand(parent) {
			reason = ciguard.CheckCommand(parent, false)
			stop = reason != ""
		}
		if reason != "" {
			fmt.Fprintf(stderr, "multica stopped %s: %s\n", args[0], reason)
			if stop {
				stopParent()
			}
			return 2, nil
		}
	}
	tool, err := findRealTool(filepath.Base(args[0]), getenv("PATH"), guardDir)
	if err != nil {
		return 0, err
	}
	c := exec.Command(tool, args[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, stdout, stderr
	return runExitCode(c)
}

// runExitCode runs c and returns its exit code.
func runExitCode(c *exec.Cmd) (int, error) {
	if err := c.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return 0, err
	}
	return 0, nil
}

func isShellCommand(command string) bool {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	switch filepath.Base(fields[0]) {
	case "sh", "bash", "dash", "zsh", "ksh":
		return true
	}
	return false
}

// processCommandLine returns a process's arguments joined by spaces, or ""
// when they cannot be read, so the guard fails open.
func processCommandLine(pid int) string {
	if pid <= 0 {
		return ""
	}
	if data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil {
		return strings.TrimSpace(strings.ReplaceAll(string(data), "\x00", " "))
	}
	if runtime.GOOS == "windows" {
		return ""
	}
	out, err := exec.Command("ps", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func stopProcess(pid int) {
	if pid <= 1 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Signal(syscall.SIGTERM)
	}
}
