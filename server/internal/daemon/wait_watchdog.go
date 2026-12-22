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

const waitInstead = "register an event-driven wakeup and end the turn: `multica issue wakeup create <issue> --until-pr checks|merged|conflicts`, `--until-children-done` or `--kind at --after 30m` (in a chat, `multica chat wakeup create`)"

var (
	psSleep = regexp.MustCompile(`(?i)\bstart-sleep\b(?:\s+-(milliseconds|m|seconds|s))?\s+([0-9.]+)`)
	psLoop  = regexp.MustCompile(`(?i)\b(while|until|do|for|foreach)\b`)
)

// pollingCommand returns why a tool command polls, or "".
func pollingCommand(command string) string {
	if reason := ciguard.CheckCommand(command, false); reason != "" {
		return reason
	}
	what := ""
	for _, m := range psSleep.FindAllStringSubmatch(command, -1) {
		seconds, _ := strconv.ParseFloat(m[2], 64)
		if unit := strings.ToLower(m[1]); unit == "m" || unit == "milliseconds" {
			seconds /= 1000
		}
		switch {
		case psLoop.MatchString(command):
			what = "a PowerShell loop that sleeps between checks"
		case seconds >= 20:
			what = "a long Start-Sleep"
		}
	}
	if what == "" {
		return ""
	}
	return fmt.Sprintf("Multica task runs must not poll or wait inside a tool call (%s). Take one snapshot instead, then %s.", what, waitInstead)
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
		if reason := pollingCommand(command); reason != "" && msg.CallID != "" {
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
		w.steer(fmt.Sprintf("Multica: this run has been silent for %s. The daemon stops it after %s of silence. Do not wait inside a tool call. If you are waiting for CI, a review or another run, %s.", (now - last).Round(time.Second), window, waitInstead))
	}
	if w.timeout > 0 && !w.checkpointed && now-w.started >= w.timeout-max(5*time.Minute, w.timeout/10) {
		w.checkpointed = true
		w.steer(fmt.Sprintf("Multica: this run reaches its %s timeout soon. Checkpoint now: commit and push your work, post your result so far, and if work remains, %s.", w.timeout, waitInstead))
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
