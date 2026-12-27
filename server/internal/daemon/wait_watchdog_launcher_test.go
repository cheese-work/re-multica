package daemon

import (
	"os"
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
	command, err := os.ReadFile("testdata/quoted-heredoc.command")
	if err != nil {
		t.Fatal(err)
	}
	if reason := PollingCommand(string(command)); reason != "" {
		t.Fatalf("recorded heredoc data refused: %s", reason)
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
