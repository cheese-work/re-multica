package ciguard

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// SimboxRefusal is why a task run must not install or start simbox or x86sim on
// Linux, and what to do instead (RC-971).
const SimboxRefusal = "Do not install or start simbox or x86sim on Linux. They run the Apple simulator runtime outside Apple hardware, which breaks the Apple licence and puts the Apple developer account at risk. Build and test iOS with xcodebuild on a Mac instead. Reading the repository or naming it is fine."

var (
	// SimboxBinaries are the command names a task PATH shim refuses on Linux.
	SimboxBinaries = []string{"simbox", "simbox-v2", "x86sim"}

	// A requirement, crate or directory name, a wheel or sdist, or a repository.
	simboxPackage = regexp.MustCompile(`(?:^|/)(?:simbox(?:-cli|-v2)?|x86sim)(?:\[[^\]]*\])?(?:[=<>!~@;].*)?/?$` +
		`|(?:^|/)(?:simbox|x86sim)-\d[^/]*\.(?:whl|tar\.gz|zip)$` +
		`|(?:anshpay/simbox|x86sim/x86sim)(?:\.git)?(?:$|[@#?])`)
	simboxRepo      = regexp.MustCompile(`(?:anshpay/simbox|x86sim/x86sim)`)
	simboxAsset     = regexp.MustCompile(`(?:anshpay/simbox|x86sim/x86sim)/releases/(?:latest/)?download/`)
	simboxScript    = regexp.MustCompile(`(?:anshpay/simbox|x86sim/x86sim)/[^\s"']*\.sh\b`)
	simboxCheckout  = regexp.MustCompile(`(?:^|/)(?:simbox|x86sim)(?:/|$)`)
	simboxInstaller = regexp.MustCompile(`(?:^|/)(?:simbox|x86sim)/(?:[^\s]*/)?[^/\s]*install[^/\s]*\.sh$`)
	pythonCommand   = regexp.MustCompile(`^python[0-9.]*$`)
	packageManager  = regexp.MustCompile(`^(?:uvx?|pipx|pip[0-9.]*|cargo)$`)

	installVerbs = map[string]bool{"install": true, "run": true, "add": true, "inject": true, "upgrade": true, "reinstall": true}
	// The uv subcommands that sync the project, and the two that share their names.
	uvCommands = map[string]bool{"sync": true, "run": true, "add": true, "remove": true, "pip": true, "tool": true}
	// Flags whose next word is their value, not the command `run` starts.
	runValueFlags = map[string]bool{"--with": true, "--from": true, "--spec": true, "--python": true, "-p": true, "--package": true, "--bin": true, "--directory": true, "--project": true, "--index-url": true, "--manifest-path": true}
)

// CheckSimbox returns SimboxRefusal when command, run from cwd on goos, would
// install or start simbox or x86sim on Linux. Like CheckCommand it steers
// agents and is not a sandbox: anything it cannot read is allowed.
func CheckSimbox(command, cwd, goos string) string {
	if goos == "linux" && usesSimbox(command, cwd, shellWord.MatchString(Code(command)), 0) {
		return SimboxRefusal
	}
	return ""
}

// usesSimbox reads each simple command. hasShell says the whole command runs a
// shell, which turns a fetched install script into an install.
func usesSimbox(command, dir string, hasShell bool, depth int) bool {
	for _, segment := range segments(command) {
		words, _ := commandWords(segment)
		if len(words) == 0 {
			continue
		}
		name, args := path.Base(words[0]), words[1:]
		if pythonCommand.MatchString(name) && len(args) > 1 && args[0] == "-m" {
			name, args = args[1], args[2:]
		}
		script := words[0]
		if shells[name] {
			if len(args) > 0 && strings.HasPrefix(args[0], "-") && strings.HasSuffix(args[0], "c") {
				if depth < 3 && usesSimbox(scriptAfter(segment, args[0]), dir, hasShell, depth+1) {
					return true
				}
				continue
			}
			if i := slices.IndexFunc(args, func(a string) bool { return !strings.HasPrefix(a, "-") }); i >= 0 {
				script = args[i]
			}
		}
		switch {
		case name == "eval":
			if depth < 3 && usesSimbox(strings.Join(args, " "), dir, hasShell, depth+1) {
				return true
			}
		case name == "cd" || name == "pushd":
			if len(args) > 0 {
				dir = resolveDir(dir, args[len(args)-1])
			}
		case slices.Contains(SimboxBinaries, name) || strings.HasPrefix(name, "x86sim-") && strings.HasSuffix(name, ".AppImage"):
			return true
		case packageManager.MatchString(name):
			if installsSimbox(name, args, dir) || name == "uv" && syncsSimbox(args, dir) {
				return true
			}
		case name == "curl" || name == "wget":
			if slices.ContainsFunc(args, func(a string) bool {
				return simboxAsset.MatchString(a) || hasShell && simboxScript.MatchString(a)
			}) {
				return true
			}
		case name == "gh":
			if len(args) > 1 && args[0] == "release" && args[1] == "download" &&
				(simboxCheckout.MatchString(dir) || slices.ContainsFunc(args, simboxRepo.MatchString)) {
				return true
			}
		case shells[name] || strings.HasSuffix(name, ".sh"):
			if simboxInstaller.MatchString(resolveDir(dir, script)) {
				return true
			}
		}
	}
	return false
}

// installsSimbox reads a package manager's arguments. Removing, listing and
// searching carry no install verb.
func installsSimbox(manager string, args []string, dir string) bool {
	run := manager == "uvx"
	if !run {
		i := slices.IndexFunc(args, func(a string) bool { return installVerbs[a] })
		if i < 0 {
			return false
		}
		run, args = args[i] == "run", args[i+1:]
	}
	for i, arg := range args {
		flag := strings.HasPrefix(arg, "-")
		value := arg
		if _, joined, ok := strings.Cut(arg, "="); ok && flag {
			value = joined
		}
		if simboxPackage.MatchString(value) {
			return true
		}
		if !run && simboxCheckout.MatchString(dir) && (arg == "." || strings.HasPrefix(arg, "./") || strings.HasPrefix(arg, ".[")) {
			return true
		}
		// What follows the command that `run` starts belongs to that command.
		if run && !flag && (i == 0 || !runValueFlags[args[i-1]]) {
			return false
		}
	}
	return false
}

// syncsSimbox reports a uv project command that installs the checkout it runs
// in: sync, add, remove, and run unless told not to sync.
func syncsSimbox(args []string, dir string) bool {
	i := slices.IndexFunc(args, func(a string) bool { return uvCommands[a] })
	if i < 0 || args[i] == "pip" || args[i] == "tool" {
		return false
	}
	run := args[i] == "run"
	for j := 0; j < len(args); j++ {
		flag, value, joined := strings.Cut(args[j], "=")
		switch {
		case flag == "--directory" || flag == "--project":
			if !joined && j+1 < len(args) {
				value = args[j+1]
			}
			dir = resolveDir(dir, value)
		case flag == "--no-sync" || flag == "--no-project" || flag == "--no-install-project":
			return false
		}
		if runValueFlags[args[j]] {
			j++ // its value is not the command `run` starts
		} else if run && j > i && !strings.HasPrefix(args[j], "-") {
			break // the rest belongs to that command
		}
	}
	return simboxCheckout.MatchString(dir)
}

func resolveDir(dir, target string) string {
	if path.IsAbs(target) || strings.HasPrefix(target, "~") {
		return path.Clean(target)
	}
	return path.Join(dir, target)
}
