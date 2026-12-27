package daemon

import (
	"github.com/multica-ai/multica/server/pkg/agent"
	"testing"
	"time"
)

// RC-561: a zero-duration sleep does not wait between checks.
func TestPollingCommandZeroSleepLoop(t *testing.T) {
	for _, tt := range []struct {
		name, command string
		denied        bool
	}{
		{"zero", "for q in \"sample alpha\" \"sample beta\"; do echo \"$q\"; gh search prs \"$q\"; gh search issues \"$q\"; sleep 0; done", false},
		{"zero_units", "while false; do sleep 0s 0m 0h 0d; done", false},
		{"quoted_zero", "while false; do /bin/sleep \"0.0\"; done", false},
		{"wrapped_zero", "docker exec c sh -c 'while false; do sleep 0; done'", false},
		{"zero_redirect", "while false; do sleep 0 >/dev/null; done", false},
		{"nested_zero", "for a in x; do for b in y; do sleep 0; done; done", false},
		{"zero_exponent", "while false; do sleep 0e20 .0 00.00; done", false},
		{"zero_option", "while false; do sleep -- 0; done", false},
		{"zero_split_redirect", "while false; do sleep 0 > /dev/null; done", false},
		{"positive_after_redirect", "while false; do sleep 0 >/dev/null 1; done", true},
		{"tiny_positive", "while false; do sleep 1e-1000; done", true},
		{"infinite", "while false; do sleep infinity; done", true},
		{"missing", "while false; do sleep; done", true},
		{"zero_then_unknown", "while false; do sleep 0 $DELAY; done", true},
		{"nested_positive", "for a in x; do for b in y; do sleep 0; done; sleep 1; done", true},
		{"script_zero", "sh -c 'while false; do sleep 0; done'", false},
		{"shell_heredoc_zero", "bash <<'EOF'\nwhile false; do sleep 0; done\nEOF", false},
		{"positive", "while false; do sleep 0.1; done", true},
		{"mixed", "while false; do sleep 0; sleep 1; done", true},
		{"multiple_operands", "while false; do sleep 0 1; done", true},
		{"unknown", "while false; do sleep $DELAY; done", true},
		{"wrapped_positive", "docker exec c sh -c 'while false; do sleep 1; done'", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if reason := PollingCommand(tt.command); (reason != "") != tt.denied {
				t.Fatalf("PollingCommand(%q) = %q, want denied=%v", tt.command, reason, tt.denied)
			}
		})
	}
}

func TestWaitWatchdogAllowsZeroSleepPastGrace(t *testing.T) {
	f := newWaitWatchdogFixture(2*time.Hour, 30*time.Minute, 0)
	start := time.Hour
	f.pollings.observe(agent.Message{Type: agent.MessageToolUse, CallID: "zero", Input: map[string]any{"command": "for q in a b; do echo $q; sleep 0; done"}}, start)
	if f.w.tick(start+2*pollingGrace) || len(f.stopped) != 0 {
		t.Fatalf("zero-only loop was stopped after grace: %v", f.stopped)
	}
}
