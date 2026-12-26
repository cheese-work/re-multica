package main

import (
	"debug/buildinfo"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

// Resolved before TestMain isolates HOME; used only by Go fixture builds.
var cliFixtureCacheEnv []string

func assertCLIFixtureBuildMode(t *testing.T, bin string) {
	t.Helper()
	// A race test run must not compile another non-race copy of the CLI and
	// its dependency tree. Read both binaries rather than trusting build args.
	parent, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("test binary has no build info")
	}
	child, err := buildinfo.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	raceMode := func(info *debug.BuildInfo) string {
		for _, setting := range info.Settings {
			if setting.Key == "-race" {
				return setting.Value
			}
		}
		return "false"
	}
	if raceMode(parent) != raceMode(child) {
		t.Fatalf("fixture race mode %s differs from test binary %s", raceMode(child), raceMode(parent))
	}
}

func cliFixtureGoCommand(args ...string) *exec.Cmd {
	cmd := exec.Command("go", args...)
	cmd.Env = append(os.Environ(), cliFixtureCacheEnv...)
	return cmd
}

func TestCLIFixtureCachesSurviveHomeIsolation(t *testing.T) {
	// TestMain has already replaced HOME. A fixture build must still see
	// exactly the cache paths resolved before that isolation.
	out, err := cliFixtureGoCommand("env", "-json", "GOCACHE", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	var actual map[string]string
	if err := json.Unmarshal(out, &actual); err != nil {
		t.Fatal(err)
	}
	if len(cliFixtureCacheEnv) != 2 {
		t.Fatalf("missing cache paths: %v", cliFixtureCacheEnv)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range cliFixtureCacheEnv {
		key, value, _ := strings.Cut(entry, "=")
		rel, err := filepath.Rel(home, value)
		// Absolute paths on a different Windows volume are outside HOME too.
		if !filepath.IsAbs(value) || (err == nil && (rel == "." || filepath.IsLocal(rel))) {
			t.Fatalf("%s = %q must be outside scratch HOME %q (relative %q, %v)", key, value, home, rel, err)
		}
		if value == "" || actual[key] != value {
			t.Fatalf("%s = %q, want original cache %q", key, actual[key], value)
		}
	}
}
