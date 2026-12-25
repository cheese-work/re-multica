package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// RC-330: the daemon sees every runtime's tool command text, so it catches
// polls a PATH shim cannot: a persistent shell and PowerShell.
func TestPollingCommandSeesShellAndPowerShellPolls(t *testing.T) {
	for _, command := range []string{
		"while true; do gh pr checks 1; sleep 5; done",
		"sleep 30",
		"gh run watch 9",
		"Start-Sleep -Seconds 30",
		"Start-Sleep 45",
		"Start-Sleep -Milliseconds 25000",
		"while ($true) { gh pr checks 1; Start-Sleep 5 }",
		"do { Start-Sleep -s 2 } until (Test-Path done.txt)",
		// Inside a loop any sleep polls, whatever its duration or form.
		"while ($true) { Start-Sleep -Seconds $delay; gh pr checks 1 }",
		"while ($true) { gh pr checks 1; Start-Sleep -Milliseconds $ms }",
		"do { Start-Sleep -s $d } until (Test-Path done.txt)",
		"for ($i = 0; $i -lt 30; $i++) { Start-Sleep $n }",
		"foreach ($i in 1..30) { Start-Sleep -Seconds ($base * 2) }",
		"while (-not (Test-Path x)) { Start-Sleep -Duration (New-TimeSpan -Seconds 5) }",
		"1..30 | % { gh pr checks 1; Start-Sleep 5 }",
		"1..30 | ForEach-Object { sleep 5 }",
		"while (-not (Test-Path x)) { [System.Threading.Thread]::Sleep(500) }",
		// Outside a loop, every way to write a long sleep.
		"Start-Sleep -Seconds:30",
		"Start-Sleep -Sec 45",
		"Start-Sleep -m 25000",
		"Start-Sleep -ms 25000",
		"sleep -s 30",
		"[Threading.Thread]::Sleep(30000)",
		`Start-Sleep -Seconds "30"`,
		// A PowerShell launcher's script runs, quoted or not (codex on Windows).
		`"C:\Program Files\PowerShell\7\pwsh.exe" -Command "while ($true) { Start-Sleep 5 }"`,
		`powershell.exe -NoProfile -Command 'Start-Sleep -Seconds 30'`,
		"$list.ForEach({ Start-Sleep 5 })",
		// Codex reports `bash -lc` with the whole script as one quoted word.
		"/bin/bash -lc 'cd repo\nwhile true; do\n  gh pr checks 1\n  sleep 5\ndone'",
		"/bin/bash -lc 'git push\nsleep 60\ngh pr checks 1'",
		"/bin/bash -lc '# wait\nuntil curl -sf x; do sleep 2; done'",
		"/bin/bash -lc 'cd repo # x\ntrue; while true; do sleep 5; done'",
		`bash -c 'echo '\''a b'\''; sleep 30'`,
		// Scripts handed to a shell somewhere else.
		"ssh host 'while true; do check; sleep 5; done'",
		"ssh host sleep 60",
		"docker exec c sh -c 'until ready; do sleep 2; done'",
		"docker exec -it c sleep 60",
		`cd x && pwsh -Command "while ($true) { Start-Sleep 5 }"`,
		"pwsh -Command while ($true) { Start-Sleep 5 }",
	} {
		reason := PollingCommand(command)
		if reason == "" {
			t.Errorf("PollingCommand(%q) missed a poll", command)
			continue
		}
		if !strings.Contains(reason, "multica issue wakeup create") {
			t.Errorf("PollingCommand(%q) reason lacks the wakeup hint: %s", command, reason)
		}
	}
	for _, command := range []string{
		"", "Start-Sleep 5", "Start-Sleep -Milliseconds 500", "go test ./...", "Get-ChildItem | ForEach-Object { $_.Name }", "gh pr checks 1",
		// Like CheckCommand, a duration it cannot read is allowed outside a loop.
		"Start-Sleep -Seconds $delay", "Start-Sleep -Seconds:5", "Start-Sleep -Milliseconds 500 -Verbose", "[Threading.Thread]::Sleep(500)",
		// Text a command writes, searches for or lists is not run.
		"cat > poll.mjs <<'EOF'\nconst sleep = (ms) => new Promise((r) => setTimeout(r, ms));\nfor (const id of ids) { await sleep(1500); }\nEOF\nnode poll.mjs",
		"for t in sleep timeout watch gh; do command -v $t; done",
		`echo "retry; sleep 30 for the server"`,
		`grep -rn "]::Sleep(30000)" src`,
		"go build ./... # then; Start-Sleep 30",
		"$s = @'\nwhile ($true) { Start-Sleep 30 }\n'@",
		"/bin/bash -lc 'cat > w.sh <<EOF\ncheck; sleep 30\nEOF'",
		"/bin/bash -lc 'cat > w.sh <<EOF\ncheck; sleep 30; check\nEOF'",
		"/bin/bash -lc \"cat > w.sh <<'EOF'\ncheck; sleep 30\nEOF\"",
		`ssh host "grep -n 'retry; sleep 30' app.log"`,
		`docker exec c grep 'retry; sleep 30' app.log`,
		// Accepted: a script fed to a shell on stdin is read as data.
		"ssh host bash <<'EOF'\nwhile true; do sleep 5; done\nEOF",
		// A sleep after a finished shell loop is not inside it.
		"for f in *.go; do gofmt -l $f; done; sleep 2",
	} {
		if reason := PollingCommand(command); reason != "" {
			t.Errorf("PollingCommand(%q) = %q, want no poll", command, reason)
		}
	}
}

type waitWatchdogFixture struct {
	w        *waitWatchdog
	last     time.Duration
	tools    int32
	steers   []string
	stopped  []string
	pollings *pollingCalls
}

func newWaitWatchdogFixture(idle, tool, timeout time.Duration) *waitWatchdogFixture {
	f := &waitWatchdogFixture{pollings: &pollingCalls{}}
	f.w = &waitWatchdog{
		idle: idle, tool: tool, timeout: timeout,
		lastActivity:  func() time.Duration { return f.last },
		toolsInFlight: func() int32 { return f.tools },
		polls:         f.pollings,
		steer:         func(text string) { f.steers = append(f.steers, text) },
		stop:          func(reason string) { f.stopped = append(f.stopped, reason) },
	}
	return f
}

func TestWaitWatchdogStopsAPollStillRunningAfterGrace(t *testing.T) {
	f := newWaitWatchdogFixture(2*time.Hour, 30*time.Minute, 0)
	start := time.Hour
	f.pollings.observe(agent.Message{Type: agent.MessageToolUse, CallID: "poll", Input: map[string]any{"command": "while ! curl -sf x; do sleep 5; done"}}, start)
	f.pollings.observe(agent.Message{Type: agent.MessageToolUse, CallID: "denied", Input: map[string]any{"command": "gh run watch 1"}}, start)
	f.pollings.observe(agent.Message{Type: agent.MessageToolUse, CallID: "build", Input: map[string]any{"command": "go test ./..."}}, start)
	// A hook or shim refusal ends its call at once: it never counts.
	f.pollings.observe(agent.Message{Type: agent.MessageToolResult, CallID: "denied"}, start+time.Second)

	if f.w.tick(start+pollingGrace-time.Second) || len(f.stopped) != 0 {
		t.Fatalf("stopped before the grace ended: %v", f.stopped)
	}
	if !f.w.tick(start+pollingGrace) || len(f.stopped) != 1 {
		t.Fatalf("a poll still running after %s was not stopped: %v", pollingGrace, f.stopped)
	}
	if reason := f.stopped[0]; !strings.HasPrefix(reason, "polling_timeout: ") || !strings.Contains(reason, "multica issue wakeup create") {
		t.Fatalf("stop reason %q, want a polling_timeout prefix and the wakeup hint", reason)
	}

	f = newWaitWatchdogFixture(2*time.Hour, 30*time.Minute, 0)
	f.pollings.observe(agent.Message{Type: agent.MessageToolUse, CallID: "poll", Input: map[string]any{"command": "sleep 30"}}, start)
	f.pollings.observe(agent.Message{Type: agent.MessageToolResult, CallID: "poll"}, start+10*time.Second)
	if f.w.tick(start+time.Hour) || len(f.stopped) != 0 {
		t.Fatalf("a finished poll was stopped: %v", f.stopped)
	}
}

func TestWaitWatchdogWarnsOncePerSilenceBeforeTheStop(t *testing.T) {
	f := newWaitWatchdogFixture(2*time.Hour, 30*time.Minute, 0)
	f.last, f.tools = time.Hour, 1
	f.w.tick(f.last + 15*time.Minute - time.Second)
	if len(f.steers) != 0 {
		t.Fatalf("warned before half the tool window: %v", f.steers)
	}
	f.w.tick(f.last + 15*time.Minute)
	f.w.tick(f.last + 20*time.Minute)
	if len(f.steers) != 1 || !strings.Contains(f.steers[0], "multica issue wakeup create") || !strings.Contains(f.steers[0], "30m0s") {
		t.Fatalf("steers %q, want one warning naming the 30m ceiling and the wakeup", f.steers)
	}
	// New activity starts a new silence, which may warn again.
	f.last += 20 * time.Minute
	f.w.tick(f.last + 15*time.Minute)
	if len(f.steers) != 2 {
		t.Fatalf("steers %d, want a second warning for the second silence", len(f.steers))
	}
	// Without a tool in flight the idle window applies.
	f.tools = 0
	f.last += time.Hour
	f.w.tick(f.last + 59*time.Minute)
	if len(f.steers) != 2 {
		t.Fatalf("warned before half the idle window: %v", f.steers)
	}
	if len(f.stopped) != 0 {
		t.Fatalf("the warn tier stopped the run: %v", f.stopped)
	}
}

func TestWaitWatchdogCheckpointsBeforeTheTaskTimeout(t *testing.T) {
	f := newWaitWatchdogFixture(0, 0, time.Hour)
	f.w.started = time.Hour
	f.w.tick(f.w.started + 53*time.Minute)
	if len(f.steers) != 0 {
		t.Fatalf("checkpoint too early: %v", f.steers)
	}
	f.w.tick(f.w.started + 54*time.Minute)
	f.w.tick(f.w.started + 55*time.Minute)
	if len(f.steers) != 1 || !strings.Contains(f.steers[0], "commit and push") || !strings.Contains(f.steers[0], "multica issue wakeup create") {
		t.Fatalf("steers %q, want one checkpoint request", f.steers)
	}
	// No task timeout, no checkpoint.
	f = newWaitWatchdogFixture(0, 0, 0)
	f.w.tick(100 * time.Hour)
	if len(f.steers) != 0 {
		t.Fatalf("checkpoint without a timeout: %v", f.steers)
	}
}

func TestWatchdogFailureReasonReadsTheStopPrefix(t *testing.T) {
	for comment, want := range map[string]string{
		"polling_timeout: a tool call was still polling": "polling_timeout",
		"stalled_tool: agent produced no new messages":   "stalled_tool",
		"agent produced no new messages for 2h0m0s":      "idle_watchdog",
		"other: text":                                    "idle_watchdog",
	} {
		if got := watchdogFailureReason(comment); got != want {
			t.Errorf("watchdogFailureReason(%q) = %q, want %q", comment, got, want)
		}
	}
}
