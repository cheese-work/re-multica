package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// RC-491: a child that lost the task's MULTICA_* variables made the timeout
// shim run itself until the daemon hit pids.max. The real CLI runs behind a
// wrapper that stops after recursionCap starts, so a regression cannot turn
// into a fork loop on the machine running the test.
func TestGuardShimsNeverRecurseWithoutTheTaskEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shims only")
	}
	t.Setenv(ghGuardEnv, "")
	t.Setenv(prTitleStrategyEnv, "off")
	const recursionCap = 4

	root := t.TempDir()
	realMultica := filepath.Join(root, "multica-real")
	build := exec.Command("go", "build", "-ldflags=-s -w", "-o", realMultica, "../../cmd/multica")
	build.Env = append(os.Environ(), testGoBuildCacheEnv...)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ../../cmd/multica: %v\n%s", err, out)
	}

	starts, calls := filepath.Join(root, "starts"), filepath.Join(root, "calls")
	// Builtins only: the wrapper must work with nothing but the shims on PATH.
	wrapper := filepath.Join(root, "multica")
	writeTestExecutable(t, wrapper, []byte(`#!/bin/sh
n=0
if [ -f '`+starts+`' ]; then while read -r _; do n=$((n+1)); done < '`+starts+`'; fi
echo start >> '`+starts+`'
if [ "$n" -ge `+strconv.Itoa(recursionCap)+` ]; then echo 'recursion cap hit' >&2; exit 97; fi
exec '`+realMultica+`' "$@"
`))

	// Two daemons' guard directories, and the real tools after them.
	guardA, guardB, realDir := filepath.Join(root, "guard-a"), filepath.Join(root, "guard-b"), filepath.Join(root, "real")
	for _, dir := range []string{guardA, guardB} {
		if err := configureGHGuard(map[string]string{"MULTICA_CLI_PATH": wrapper, "PATH": "/usr/bin"}, dir, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gh", "sleep", "watch", "timeout"} {
		writeTestExecutable(t, filepath.Join(realDir, name), []byte("#!/bin/sh\necho \""+name+" $*\" >> '"+calls+"'\n"))
	}

	list := string(os.PathListSeparator)
	paths := map[string]string{
		"one guard directory":   guardA + list + realDir,
		"two guard directories": guardA + list + guardB + list + realDir,
		"no real tool":          guardA + list + guardB,
	}
	// nil means MULTICA_GH_GUARD_DIR is unset.
	str := func(s string) *string { return &s }
	guardVars := map[string]*string{
		"unset":                 nil,
		"empty":                 str(""),
		"missing directory":     str(filepath.Join(root, "gone")),
		"unrelated directory":   str(root),
		"other guard directory": str(guardB),
		"set":                   str(guardA),
	}
	commands := []string{"timeout 1 true", "sleep 1", "watch date", "gh --version"}

	for pathName, path := range paths {
		for varName, guardVar := range guardVars {
			for _, command := range commands {
				_ = os.Remove(starts)
				_ = os.Remove(calls)
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
				cmd.Env = []string{"PATH=" + path}
				if guardVar != nil {
					cmd.Env = append(cmd.Env, ghGuardDirEnv+"="+*guardVar)
				}
				out, err := cmd.CombinedOutput()
				cancel()
				code := 0
				var exitErr *exec.ExitError
				if errors.As(err, &exitErr) {
					code = exitErr.ExitCode()
				} else if err != nil {
					t.Fatalf("%s, %s, %s: %v", pathName, varName, command, err)
				}
				started, _ := os.ReadFile(starts)
				ran, _ := os.ReadFile(calls)
				n := strings.Count(string(started), "start")
				label := pathName + ", variable " + varName + ", " + command

				// One CLI start: a shim never leads to another shim.
				if n != 1 {
					t.Errorf("%s: CLI started %d times, want once (code=%d output=%q)", label, n, code, out)
					continue
				}
				switch {
				// A task's wait guard still refuses watch.
				case command == "watch date" && guardVar != nil && *guardVar != "":
					if code != 2 || len(ran) != 0 {
						t.Errorf("%s: code=%d ran=%q; want the watch refusal", label, code, ran)
					}
				case pathName == "no real tool":
					if code == 0 || !strings.Contains(string(out), "not found on PATH outside the Multica gh guard") {
						t.Errorf("%s: code=%d output=%q; want one clear error", label, code, out)
					}
				default:
					if want := command + "\n"; code != 0 || string(ran) != want {
						t.Errorf("%s: code=%d ran=%q output=%q; want the real tool once with %q", label, code, ran, out, want)
					}
				}
			}
		}
	}
}

// The daemon resolves the host gh for its proxy from its own PATH, which holds
// a guard directory when the daemon was started from a task shell.
func TestFindRealGHPathPassesOverGuardShims(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shims only")
	}
	root := t.TempDir()
	guardDir, realDir := filepath.Join(root, "guard"), filepath.Join(root, "real")
	for _, dir := range []string{guardDir, realDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeTestExecutable(t, filepath.Join(guardDir, "gh"), []byte(guardShims("/opt/multica", runtime.GOOS)["gh"]))
	writeTestExecutable(t, filepath.Join(realDir, "gh"), []byte("#!/bin/sh\n"))
	t.Setenv("PATH", guardDir+string(os.PathListSeparator)+realDir)
	if got, want := findRealGHPath(filepath.Join(root, "shims")), filepath.Join(realDir, "gh"); got != want {
		t.Fatalf("findRealGHPath = %q, want %q", got, want)
	}
}
