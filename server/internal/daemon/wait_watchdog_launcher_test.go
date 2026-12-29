package daemon

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// RC-561: runtimes quote an entire script, including heredoc test data.
func TestPollingCommandQuotedLauncherHeredoc(t *testing.T) {
	script := "python3 - <<'PY'\ncases = [\"docker exec c sh -c 'while false; do sleep 1; done'\"]\n# for testing only\nPY\necho complete"
	single := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	double := func(s string) string {
		return "\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "$", "\\$", "`", "\\`").Replace(s) + "\""
	}
	for _, quote := range []struct {
		name string
		wrap func(string) string
	}{{"single", single}, {"double", double}} {
		t.Run(quote.name, func(t *testing.T) {
			if reason := PollingCommand("/bin/bash -lc " + quote.wrap(script)); reason != "" {
				t.Fatalf("heredoc data refused: %s", reason)
			}
			for _, real := range []string{
				"while false; do echo 'checking'; sleep 1; done",
				"bash <<'EOF'\nwhile false; do sleep 1; done\nEOF",
				"sleep 60",
			} {
				if reason := PollingCommand("/bin/bash -lc " + quote.wrap(real)); reason == "" {
					t.Fatalf("real wait allowed: %s", real)
				}
			}
		})
	}
}

func TestPollingCommandRecordedHeredocLauncher(t *testing.T) {
	for _, fixture := range []string{"quoted-heredoc.command", "rc921-heredoc.command"} {
		t.Run(fixture, func(t *testing.T) {
			command, err := os.ReadFile("testdata/" + fixture)
			if err != nil {
				t.Fatal(err)
			}
			if reason := PollingCommand(string(command)); reason != "" {
				t.Fatalf("recorded heredoc data refused: %s", reason)
			}
		})
	}
}

func TestPollingCommandLauncherRetainsTrailingWait(t *testing.T) {
	for _, command := range []string{
		"/bin/bash -lc 'echo complete'; sleep 60",
		"/bin/bash -lc 'echo complete' && sleep 60",
		"/bin/bash -lc 'echo complete' | bash -c 'sleep 60'",
	} {
		if reason := PollingCommand(command); reason == "" {
			t.Fatalf("trailing wait allowed: %s", command)
		}
	}
}

// Compare against the script argument Bash really passes, without executing it.
func TestPollingCommandLauncherBashEscapes(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("Bash is required for the argument oracle")
	}
	for _, tt := range []struct {
		name, argument string
		denied         bool
	}{
		{"escaped_hash", `"echo \#; while true; do sleep 30; done"`, true},
		{"escaped_heredoc", `"echo \<\<EOF; sleep 60"`, true},
		{"literal_backslash_n", `"printf a\nsleep 60"`, false},
		{"literal_backslash_t", `"printf a\tsleep 60"`, false},
		{"continued_sleep", "\"sl\\\neep 60\"", true},
		{"continued_argument", "\"printf a\\\nsleep 60\"", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			actual, err := exec.Command(bash, "--noprofile", "--norc", "-c", "printf '%s' "+tt.argument).Output()
			if err != nil {
				t.Fatal(err)
			}
			if got := launchedScript("/bin/bash -lc " + tt.argument); got != string(actual) {
				t.Fatalf("decoded script %q differs from Bash argument %q", got, actual)
			}
			if reason := PollingCommand(string(actual)); (reason != "") != tt.denied {
				t.Fatalf("Bash control %q = %q, want denied=%v", actual, reason, tt.denied)
			}
			if reason := PollingCommand("/bin/bash -lc " + tt.argument); (reason != "") != tt.denied {
				t.Fatalf("launcher %s = %q, want denied=%v (Bash passes %q)", tt.argument, reason, tt.denied, actual)
			}
		})
	}
}
