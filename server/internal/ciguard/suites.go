package ciguard

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/mattn/go-shellwords"
)

// WholeSuiteInstead tells an agent how to validate a change without repeating CI.
const WholeSuiteInstead = "Name a specific test or test file to run, push the draft PR so CI runs the whole suite, then register a ci_settled wakeup with `multica issue wakeup create <issue> --until-pr checks --expires-in 1h --on-timeout wake --instruction 'Report the PR check result or the timeout'` and end the run."

// CheckWholeSuite refuses broad test commands, independently of the polling
// watchdog: refusing a tool call must never terminate the task. Unreadable
// commands are allowed. MULTICA_ALLOW_WHOLE_SUITE=1 must prefix the same simple
// command, so an exception for a repository without CI tests is visible.
func CheckWholeSuite(command string) string {
	for _, segment := range segments(command) {
		words, err := shellwords.Parse(segment)
		if err != nil {
			continue
		}
		exempt := false
		for len(words) > 0 && (commandPrefixes[words[0]] || assignment.MatchString(words[0])) {
			exempt = exempt || words[0] == "MULTICA_ALLOW_WHOLE_SUITE=1"
			words = words[1:]
		}
		words, _ = unwrapCommandWords(words)
		if exempt || len(words) < 2 {
			continue
		}
		name := filepath.Base(words[0])
		args := words[1:]
		broad := false
		switch name {
		case "go":
			if args[0] != "test" {
				continue
			}
			targeted := false
			for i, arg := range args[1:] {
				if arg == "-c" || arg == "--c" {
					targeted = true
				}
				if !strings.HasPrefix(arg, "-") {
					continue
				}
				flag, value, equal := strings.Cut(strings.TrimLeft(arg, "-"), "=")
				if (flag == "run" || flag == "list") && (equal && value != "" || !equal && i+2 < len(args) && args[i+2] != "") {
					targeted = true
				}
			}
			broad = !targeted && (slices.Contains(args, "./...") || slices.Contains(args, "./internal/handler"))
		case "npm", "pnpm", "bun", "bunx", "npx", "vitest":
			if name == "bun" && args[0] != "run" {
				continue
			}
			// Package selectors precede the script; they do not select test files.
			for len(args) > 1 && (args[0] == "--filter" || args[0] == "-F" || args[0] == "--workspace" || args[0] == "-w") {
				args = args[2:]
			}
			for len(args) > 0 && (strings.HasPrefix(args[0], "--filter=") || strings.HasPrefix(args[0], "--workspace=")) {
				args = args[1:]
			}
			if name == "bunx" || name == "npx" {
				if len(args) == 0 || args[0] != "vitest" {
					continue
				}
				name, args = "vitest", args[1:]
			}
			if len(args) > 0 && (args[0] == "run" || args[0] == "exec") && name != "vitest" {
				args = args[1:]
			}
			if len(args) > 0 && args[0] == "vitest" {
				name, args = "vitest", args[1:]
			}
			if len(args) == 0 || (name == "vitest" && args[0] != "run") || (name != "vitest" && args[0] != "test") {
				continue
			}
			broad = !suiteSelection(args[1:])
		}
		if broad {
			return WholeSuiteInstead
		}
	}
	return ""
}

func suiteSelection(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if (arg == "-t" || arg == "--testNamePattern") && i+1 < len(args) && args[i+1] != "" {
			return true
		}
		if strings.HasPrefix(arg, "-t=") && len(arg) > 3 || strings.HasPrefix(arg, "--testNamePattern=") && len(arg) > len("--testNamePattern=") {
			return true
		}
		// These options consume a value, not a test path.
		if slices.Contains([]string{"--config", "-c", "--reporter", "--coverageDirectory", "--pool", "--maxWorkers", "--minWorkers", "--project", "--dir", "--root"}, arg) {
			i++
			continue
		}
		if arg != "" && arg != "--" && !strings.HasPrefix(arg, "-") {
			return true
		}
	}
	return false
}
