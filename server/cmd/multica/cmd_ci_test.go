package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func ciTestLog() string {
	return strings.Repeat("step ok\n", 20_000) + "--- FAIL: TestX (0.00s)\n" + strings.Repeat("step ok\n", 100)
}

func assertCISummary(t *testing.T, out string, limit int) {
	t.Helper()
	if n := utf8.RuneCountInString(strings.TrimSuffix(out, "\n")); n > limit || !strings.Contains(out, "--- FAIL: TestX") {
		t.Fatalf("summary of %d chars lost the failure or the %d cap:\n%s", n, limit, out)
	}
}

func TestCITrimLogCapsStdin(t *testing.T) {
	var out bytes.Buffer
	ciTrimLogCmd.SetIn(strings.NewReader(ciTestLog()))
	ciTrimLogCmd.SetOut(&out)
	t.Cleanup(func() { ciTrimLogCmd.SetIn(nil); ciTrimLogCmd.SetOut(nil) })
	if err := ciTrimLogCmd.RunE(ciTrimLogCmd, nil); err != nil {
		t.Fatal(err)
	}
	assertCISummary(t, out.String(), 3000)
}

// Build the CLI and pipe a log through `multica ci trim-log --max-chars 1500`.
func TestCITrimLogBuiltBinary(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "multica")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	// Build from this package's directory: other tests here change the working directory.
	_, file, _, _ := runtime.Caller(0)
	args := append([]string{"build"}, cliFixtureBuildFlags...)
	build := cliFixtureGoCommand(append(args, "-o", bin, ".")...)
	build.Dir = filepath.Dir(file)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	assertCLIFixtureBuildMode(t, bin)
	cmd := exec.Command(bin, "ci", "trim-log", "--max-chars", "1500")
	cmd.Stdin = strings.NewReader(ciTestLog())
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("multica ci trim-log: %v", err)
	}
	assertCISummary(t, string(out), 1500)
}
