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
		"bash <<'EOF'\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"bash -s <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"timeout 600 bash <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"cat <<EOF | bash\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"bash 2>&1 <<'EOF'\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"bash \\\n -s <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"bash &>log <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"cat <<EOF |& bash\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"cat <<EOF \\\n| bash\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"cd x && sh <<-EOF\n\twhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"bash -o pipefail -c 'while true; do gh pr checks 1; sleep 5; done'",
		"docker exec c sh -c 'while true; do gh pr checks 1; sleep 5; done'",
		"ssh h 'while true; do gh pr checks 1; sleep 5; done'",
		"sh -c $'while true; do gh pr checks 1; sleep 5; done'",
		"bash -c 'bash -c \"while true; do gh pr checks 1; sleep 5; done\"'",
		"sh -c $'while true\\ndo sleep 5\\ndone'",
		"bash <<EOF\nsleep 300\nEOF",
		"pwsh -Command - <<'EOF'\nwhile ($true) { Start-Sleep 5 }\nEOF",
		"while ($true) { $null = Start-Sleep 5 }",
		"while ($true) { Write-Host '}'; Start-Sleep 5 }",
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

// A runtime announces a call when the model writes it, which can be before an
// earlier call ends. A queued call has not started: no hook has seen it yet.
func TestWaitWatchdogTimesAPollOnlyOnceEarlierCommandsEnd(t *testing.T) {
	f := newWaitWatchdogFixture(2*time.Hour, 30*time.Minute, 0)
	start := time.Hour
	f.pollings.observe(agent.Message{Type: agent.MessageToolUse, CallID: "fetch", Input: map[string]any{"command": "git fetch upstream"}}, start)
	f.pollings.observe(agent.Message{Type: agent.MessageToolUse, CallID: "poll", Input: map[string]any{"command": "for q in a b; do gh search prs $q; sleep 0; done"}}, start+2*time.Second)

	if f.w.tick(start+5*time.Minute) || len(f.stopped) != 0 {
		t.Fatalf("stopped for a call still queued behind another: %v", f.stopped)
	}
	ended := start + 5*time.Minute
	f.pollings.observe(agent.Message{Type: agent.MessageToolResult, CallID: "fetch"}, ended)
	if f.w.tick(ended+pollingGrace-time.Second) || len(f.stopped) != 0 {
		t.Fatalf("the grace did not restart when the poll reached the front: %v", f.stopped)
	}
	if !f.w.tick(ended+pollingGrace) || len(f.stopped) != 1 {
		t.Fatalf("a poll running alone for %s was not stopped: %v", pollingGrace, f.stopped)
	}
}

// Some runtimes report no end for a command they moved to the background, so
// an open command must not hide the polls after it.
func TestWaitWatchdogStopsAPollBehindACommandThatNeverReturns(t *testing.T) {
	f := newWaitWatchdogFixture(2*time.Hour, 30*time.Minute, 0)
	start := time.Hour
	f.pollings.observe(agent.Message{Type: agent.MessageToolUse, CallID: "server", Input: map[string]any{"command": "pnpm dev"}}, start)
	f.pollings.observe(agent.Message{Type: agent.MessageToolUse, CallID: "poll", Input: map[string]any{"command": "while true; do gh pr checks 1; sleep 5; done"}}, start+time.Minute)
	announced := start + time.Minute

	if f.w.tick(announced+queuedPollingGrace-time.Second) || len(f.stopped) != 0 {
		t.Fatalf("stopped before the queued grace ended: %v", f.stopped)
	}
	if !f.w.tick(announced+queuedPollingGrace) || len(f.stopped) != 1 {
		t.Fatalf("a poll behind an open command was not stopped after %s: %v", queuedPollingGrace, f.stopped)
	}
}

func TestWaitWatchdogKeepsOneEntryForACallAnnouncedTwice(t *testing.T) {
	f := newWaitWatchdogFixture(2*time.Hour, 30*time.Minute, 0)
	start := time.Hour
	poll := agent.Message{Type: agent.MessageToolUse, CallID: "poll", Input: map[string]any{"command": "sleep 30"}}
	f.pollings.observe(poll, start)
	f.pollings.observe(poll, start+time.Second)
	f.pollings.observe(agent.Message{Type: agent.MessageToolResult, CallID: "poll"}, start+2*time.Second)

	if f.w.tick(start+time.Hour) || len(f.stopped) != 0 {
		t.Fatalf("a finished call announced twice was stopped: %v", f.stopped)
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
		"other: text": "idle_watchdog",
	} {
		if got := watchdogFailureReason(comment); got != want {
			t.Errorf("watchdogFailureReason(%q) = %q, want %q", comment, got, want)
		}
	}
}

// RC-561: a sleep polls only inside a loop's block, or when long. Text in
// heredoc bodies, comments and arguments does not count.
func TestPollingCommandIgnoresTextThatDoesNotRun(t *testing.T) {
	for _, command := range []string{
		"cat > a.sh <<EOF\nwhile true; do gh pr checks 1; sleep 5; done\nEOF",
		"for f in a; do echo $f; done; sleep 2",
		"echo \"do it\"; sleep 2",
		// One short sleep, and "for" only in a heredoc comment.
		"cd app\npython3 - <<'E'\n# typed text waits for a pause\nopen('x').read()\nE\n./server & sleep 2\nbun test browser",
		"cat > replay.mjs <<'EOF'\nconst sleep = (ms) => new Promise((r) => setTimeout(r, ms))\nfor (const x of xs) {\n  await sleep(500)\n}\nEOF\nnode replay.mjs",
		"git commit -m \"$(cat <<'EOF'\nfix: waits\n\nsleep 60\nwhile (x) { sleep 5 }\nEOF\n)\"",
		"sleep 2\n# wait for the server",
		"make test # while (busy) { Start-Sleep 5 }",
		"Get-Date <# foreach ($i in 1..3) { Start-Sleep 30 } #>",
		"for t in sleep timeout watch gh; do command -v $t; done",
		"sleep 2; for f in *.go; do gofmt -l $f; done",
		"sleep 2\nforeach ($f in $files) { Get-Item $f }\nStart-Sleep 2",
		"echo wait for sleep 30",
		`git commit -m "do not sleep 30"`,
		// Codex reports a script inside its shell launcher.
		"/bin/bash -lc 'cat > w.sh <<EOF\ncheck; sleep 30\nEOF'",
		"/bin/bash -lc \"cat > w.sh <<'EOF'\ncheck; sleep 30; check\nEOF\"",
		"/bin/bash -lc 'cat > w.sh <<EOF\nwhile true; do sleep 5; done\nEOF'",
		// Separators inside quoted text start no command when no shell reads it.
		`git commit -m "wait; sleep 30"`,
		"echo 'example; gh run watch 42'",
		`grep -rn 'while true; do gh pr checks 1; sleep 5; done' .`,
		`grep -rnE "(wait|sleep 60)" .`,
	} {
		if reason := PollingCommand(command); reason != "" {
			t.Errorf("PollingCommand(%q) = %q, want no poll", command, reason)
		}
	}
	for _, command := range []string{
		"while ($true)\n{\n  # check again\n  Start-Sleep 5\n}",
		"$jobs.ForEach({ Start-Sleep 5 })",
		"1..9 | ForEach-Object -Process { Start-Sleep 1 }",
		`pwsh -c "while ($true) { if ($x) { break }; Start-Sleep 5 }"`,
		"# don't stop\nStart-Sleep 30",
		// What a launched script runs still counts, after its heredoc too.
		"/bin/bash -lc 'cat > w.sh <<EOF\nx\nEOF\nsleep 30'",
		"/bin/bash -lc 'git push\nsleep 60\ngh pr checks 1'",
		// Code between two quoted strings without separators is still read.
		`while ($true) { Write-Host "checking"; Start-Sleep 5; Write-Host "again" }`,
		`Write-Host "a"; Start-Sleep -Seconds 60; Write-Host "b"`,
		// A remote shell runs the quoted text.
		`adb shell "while true; do sleep 5; done"`,
		`ssh h 'make; sleep 60; tail log'`,
		// An escaped quote would shift the pairing: nothing is blanked then.
		`while true; do echo 'don'\''t'; sleep 5; echo 'b'; done`,
		`while ($true) { Get-ChildItem "C:\build\"; Start-Sleep 5; Write-Host "b" }`,
	} {
		if PollingCommand(command) == "" {
			t.Errorf("PollingCommand(%q) missed a poll", command)
		}
	}
}
