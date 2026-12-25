package daemon

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/pkg/agent"
)

// RC-330: a run must not wait inside a tool call. The PATH shims refuse a new
// wait process; the daemon also reads every runtime's tool command text, so
// it sees a loop in a persistent shell or in PowerShell, which no shim sees.

// pollingGrace is how long a polling tool call may run before the daemon
// stops the run. A shim or hook refusal returns well within it.
const pollingGrace = time.Minute

// The ps patterns read ciguard.Code, so a sleep or a loop keyword counts only
// where a command starts: not in an argument, a string or a written file.
var (
	psSleep  = regexp.MustCompile(`(?im)(?:^|[;&|(){}])[ \t]*(?:start-sleep|sleep)\b([^;|}\n)]*)`)
	psThread = regexp.MustCompile(`(?i)\]::sleep\(\s*([^)]*)\)`)
	psLoop   = regexp.MustCompile(`(?im)(?:^|[;&|(){}])[ \t]*(?:while|until|do|for|foreach)\b|\|\s*%\s*\{|\.foreach\s*[({]`)
	// Only a POSIX shell closes a loop with done, and CheckCommand reads those.
	shellDone = regexp.MustCompile(`(?m)(?:^|[;&])[ \t]*done\b`)
	// Codex on Windows reports a command wrapped in its PowerShell launcher.
	psLauncher = regexp.MustCompile(`(?is)^\s*(?:"[^"]*(?:powershell|pwsh)(?:\.exe)?"|\S*(?:powershell|pwsh)(?:\.exe)?)(?:\s.*?)?\s-c(?:ommand)?\s+(.*)$`)
)

// psScript returns the script command runs: what follows -Command when command
// starts a PowerShell, else command itself.
func psScript(command string) string {
	m := psLauncher.FindStringSubmatch(command)
	if m == nil {
		return command
	}
	script := strings.TrimSpace(m[1])
	if n := len(script); n > 1 && (script[0] == '"' || script[0] == '\'') && script[n-1] == script[0] {
		return script[1 : n-1]
	}
	return script
}

// PollingCommand returns why a tool command polls, or "". Inside a PowerShell
// loop any sleep polls; outside one, a sleep of SleepLimitSeconds or more.
func PollingCommand(command string) string {
	if reason := ciguard.CheckCommand(command); reason != "" {
		return reason
	}
	code := ciguard.Code(psScript(command))
	if shellDone.MatchString(code) {
		return ""
	}
	sleeps := psSleep.FindAllStringSubmatch(code, -1)
	for _, m := range psThread.FindAllStringSubmatch(code, -1) {
		sleeps = append(sleeps, []string{m[0], "-Milliseconds " + m[1]})
	}
	long := false
	for _, m := range sleeps {
		if seconds, ok := psSleepSeconds(m[1]); ok && seconds >= ciguard.SleepLimitSeconds {
			long = true
		}
	}
	what := "a long Start-Sleep"
	switch {
	case len(sleeps) > 0 && psLoop.MatchString(code):
		what = "a PowerShell loop that sleeps between checks"
	case !long:
		return ""
	}
	return fmt.Sprintf("Multica task runs must not poll or wait inside a tool call (%s). Take one snapshot instead, then %s.", what, ciguard.WaitInstead)
}

// psSleepSeconds reads Start-Sleep's arguments, -Seconds:N and parameter
// prefixes too. ok is false for a duration it cannot read, such as $delay.
func psSleepSeconds(args string) (seconds float64, ok bool) {
	unit, value := 1.0, ""
	fields := strings.Fields(args)
	for i := 0; i < len(fields); i++ {
		name, inline, hasInline := strings.Cut(strings.ToLower(fields[i]), ":")
		if !strings.HasPrefix(name, "-") || len(name) < 2 {
			value = fields[i]
			continue
		}
		switch name = name[1:]; {
		case name == "ms" || strings.HasPrefix("milliseconds", name):
			unit = 0.001
		case strings.HasPrefix("duration", name):
			return 0, false
		case !strings.HasPrefix("seconds", name):
			continue // a switch such as -Verbose
		}
		if value = inline; !hasInline && i+1 < len(fields) {
			i++
			value = fields[i]
		}
	}
	n, err := strconv.ParseFloat(strings.Trim(value, `"'`), 64)
	return n * unit, err == nil && n >= 0
}

type pollingCall struct {
	since  time.Duration
	reason string
}

// pollingCalls tracks the tool calls whose command polls until they return.
type pollingCalls struct {
	mu   sync.Mutex
	open map[string]pollingCall
}

func (p *pollingCalls) observe(msg agent.Message, now time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch msg.Type {
	case agent.MessageToolUse:
		command, _ := msg.Input["command"].(string)
		if reason := PollingCommand(command); reason != "" && msg.CallID != "" {
			if p.open == nil {
				p.open = map[string]pollingCall{}
			}
			p.open[msg.CallID] = pollingCall{since: now, reason: reason}
		}
	case agent.MessageToolResult:
		delete(p.open, msg.CallID)
	}
}

func (p *pollingCalls) overdue(now time.Duration) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, call := range p.open {
		if now-call.since >= pollingGrace {
			return call.reason, true
		}
	}
	return "", false
}

// waitWatchdog adds what the idle watchdog lacks: it stops a polling call
// with polling_timeout, warns once per silence span at half the window that
// will stop the run, and asks for a checkpoint before the task timeout.
// Times are awakeclock readings.
type waitWatchdog struct {
	idle, tool, timeout time.Duration
	started             time.Duration
	lastActivity        func() time.Duration
	toolsInFlight       func() int32
	polls               *pollingCalls
	steer               func(string)
	stop                func(reason string)

	warned       bool
	warnedAt     time.Duration
	checkpointed bool
}

// tick reports whether it stopped the run.
func (w *waitWatchdog) tick(now time.Duration) bool {
	if reason, ok := w.polls.overdue(now); ok {
		w.stop("polling_timeout: " + reason)
		return true
	}
	window := w.idle
	if w.toolsInFlight() > 0 {
		window = w.tool
	}
	if last := w.lastActivity(); window > 0 && now-last >= window/2 && (!w.warned || last != w.warnedAt) {
		w.warned, w.warnedAt = true, last
		w.steer(fmt.Sprintf("Multica: this run has been silent for %s. The daemon stops it after %s of silence. Do not wait inside a tool call. If you are waiting for CI, a review or another run, %s.", (now - last).Round(time.Second), window, ciguard.WaitInstead))
	}
	if w.timeout > 0 && !w.checkpointed && now-w.started >= w.timeout-max(5*time.Minute, w.timeout/10) {
		w.checkpointed = true
		w.steer(fmt.Sprintf("Multica: this run reaches its %s timeout soon. Checkpoint now: commit and push your work, post your result so far, and if work remains, %s.", w.timeout, ciguard.WaitInstead))
	}
	return false
}

func (w *waitWatchdog) run(ctx context.Context, now func() time.Duration) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if w.tick(now()) {
				return
			}
		}
	}
}

// watchdogFailureReason maps a watchdog stop's comment to its failure reason.
func watchdogFailureReason(comment string) string {
	for _, reason := range []string{"polling_timeout", "stalled_tool"} {
		if strings.HasPrefix(comment, reason+": ") {
			return reason
		}
	}
	return "idle_watchdog"
}
