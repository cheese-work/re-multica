package daemon

import (
	"context"
	"fmt"
	"regexp"
	"slices"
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

// queuedPollingGrace is how long a polling call may stay open behind an earlier
// one, counted from its announcement. Some runtimes never report the end of a
// command they moved to the background, so the earlier call may stay open.
const queuedPollingGrace = 10 * time.Minute

var (
	// A sleep counts only where a command starts, not as another's argument.
	psSleep  = regexp.MustCompile(`(?i)(?:^|[\n;{(|&]|\$[\w:]+[ \t]*=|\bthen\b|\belse\b)[ \t\r]*(?:start-sleep|sleep)\b([^;|}\n)]*)`)
	psThread = regexp.MustCompile(`(?i)\]::sleep\(\s*([^)]*)\)`)
	psLoop   = regexp.MustCompile(`(?i)\b(?:while|until|do|for|foreach(?:-object(?:\s+-\w+)?)?)\b|\|\s*%`)
)

// shellLauncher is how codex reports a command: `/bin/bash -lc '<script>'`.
var shellLauncher = regexp.MustCompile(`^(?:\S*/)?(?:ba|z|da|k)?sh[ \t]+-l?c[ \t]+(['"])`)

// launchedScript returns the script of a command that is nothing but a shell
// launcher with one quoted argument, or command itself. Inside those quotes
// Code cannot see the script's heredocs and comments.
func launchedScript(command string) string {
	trimmed := strings.TrimSpace(command)
	m := shellLauncher.FindStringSubmatch(trimmed)
	if m == nil {
		return command
	}
	// Read only this one shell word. Double quotes preserve backslashes except
	// before $, backtick, quote, backslash and newline; never expand or execute.
	word := trimmed[len(m[0])-1:]
	var script strings.Builder
	var quote byte
	for i := 0; i < len(word); i++ {
		c := word[i]
		switch {
		case c == '\\' && quote != '\'':
			if i+1 == len(word) {
				return command
			}
			next := word[i+1]
			if next == '\n' {
				i++
				continue
			}
			if quote == '"' && !strings.ContainsRune("$`\"\\", rune(next)) {
				script.WriteByte(c)
				continue
			}
			i++
			script.WriteByte(next)
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				script.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote = c
		case strings.ContainsRune(" \t\r\n;&|<>()", rune(c)):
			if strings.TrimSpace(word[i:]) == "" {
				return script.String()
			}
			return command // extra arguments or commands must remain visible
		default:
			script.WriteByte(c)
		}
	}
	if quote != 0 {
		return command
	}
	return script.String()
}

// A separator or block inside quoted text, as in a commit message or a search
// pattern, looks like the start of a command. Unless the command names a shell
// that would run the text, such a string is not read. quotedString matches every
// string, so that a match never starts at another string's closing quote. An
// escaped quote would still shift that pairing, so then nothing is blanked.
var (
	namesShell   = regexp.MustCompile(`(?i)\b(?:pwsh|powershell|(?:ba|z|da|k)?sh|ssh|adb|eval|iex|invoke-expression)\b`)
	quotedString = regexp.MustCompile(`"(?:\\.|[^"\\])*"|'[^']*'`)
	escapedQuote = regexp.MustCompile("[\\\\`@][\"']")
)

func blankQuotedBlocks(code string) string {
	return quotedString.ReplaceAllStringFunc(code, func(s string) string {
		if strings.ContainsAny(s, "\n;{(|&") {
			return `""`
		}
		return s
	})
}

// PollingCommand returns why a tool command polls, or "". Inside a PowerShell
// loop's block any sleep polls; outside one, a sleep of SleepLimitSeconds or
// more. Heredoc bodies and comments are not read. The Claude Code hook refuses
// what it matches, so such a Bash call fails alone and the run goes on.
func PollingCommand(command string) string {
	command = launchedScript(command)
	if reason := ciguard.CheckCommand(command); reason != "" {
		return reason
	}
	code := ciguard.Code(command)
	if !namesShell.MatchString(code) && !escapedQuote.MatchString(code) {
		code = blankQuotedBlocks(code)
	}
	loops := psLoopBlocks(code)
	what := ""
	check := func(at int, args string) {
		if slices.ContainsFunc(loops, func(b [2]int) bool { return b[0] < at && at < b[1] }) {
			what = "a PowerShell loop that sleeps between checks"
		} else if seconds, ok := psSleepSeconds(args); what == "" && ok && seconds >= ciguard.SleepLimitSeconds {
			what = "a long Start-Sleep"
		}
	}
	for _, m := range psSleep.FindAllStringSubmatchIndex(code, -1) {
		check(m[2], code[m[2]:m[3]])
	}
	for _, m := range psThread.FindAllStringSubmatchIndex(code, -1) {
		check(m[2], "-Milliseconds "+code[m[2]:m[3]])
	}
	if ciguard.ShellLoopSleeps(code) {
		what = "a shell loop that sleeps between checks"
	}
	if what == "" {
		return ""
	}
	return fmt.Sprintf("Multica task runs must not poll or wait inside a tool call (%s). Take one snapshot instead, then %s.", what, ciguard.WaitInstead)
}

// psLoopBlocks returns the span of each loop's { } block in code. A keyword
// that no block follows, such as the word "for" in a message, opens no loop.
func psLoopBlocks(code string) (blocks [][2]int) {
	for _, m := range psLoop.FindAllStringIndex(code, -1) {
		start := blockStart(code, m[1])
		if start < 0 {
			continue
		}
		end, depth, quote := start, 0, byte(0)
	block:
		for ; end < len(code); end++ {
			switch c := code[end]; {
			case quote != 0:
				if c == quote {
					quote = 0
				}
			case c == '\'' || c == '"':
				quote = c
			case c == '{':
				depth++
			case c == '}':
				if depth--; depth == 0 {
					break block
				}
			}
		}
		blocks = append(blocks, [2]int{start, end})
	}
	return blocks
}

// blockStart finds the { opening a loop's block at or after from, past a
// parenthesized condition, or returns -1.
func blockStart(code string, from int) int {
	if rest := strings.TrimLeft(code[from:], " \t\r\n("); strings.HasPrefix(rest, "{") {
		return len(code) - len(rest) // .ForEach({ ... })
	}
	depth := 0
	for i := from; i < len(code); i++ {
		switch code[i] {
		case '(':
			depth++
		case ')':
			depth--
		case '{':
			if depth == 0 {
				return i
			}
		case ';', '}':
			if depth == 0 {
				return -1
			}
		}
	}
	return -1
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

type commandCall struct {
	id        string
	announced time.Duration
	oldest    time.Duration // when it became the oldest open call
	reason    string        // why the command polls, or ""
}

// pollingCalls tracks the open command calls in the order they were announced.
// A runtime announces a call when the model writes it, so a later one can still
// be queued, unseen by the hook or shim that would refuse it. So pollingGrace
// runs only for the oldest open call, from when it became the oldest; a call
// behind it gets queuedPollingGrace.
type pollingCalls struct {
	mu   sync.Mutex
	open []commandCall
}

func (p *pollingCalls) observe(msg agent.Message, now time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch msg.Type {
	case agent.MessageToolUse:
		if command, _ := msg.Input["command"].(string); command != "" && msg.CallID != "" {
			call := commandCall{id: msg.CallID, announced: now, oldest: now, reason: PollingCommand(command)}
			if i := p.index(msg.CallID); i >= 0 {
				p.open[i].reason = call.reason // announced twice
			} else {
				p.open = append(p.open, call)
			}
		}
	case agent.MessageToolResult:
		i := p.index(msg.CallID)
		if i < 0 {
			return
		}
		p.open = slices.Delete(p.open, i, i+1)
		if i == 0 && len(p.open) > 0 {
			p.open[0].oldest = now
		}
	}
}

func (p *pollingCalls) index(id string) int {
	return slices.IndexFunc(p.open, func(c commandCall) bool { return c.id == id })
}

func (p *pollingCalls) overdue(now time.Duration) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, call := range p.open {
		since, grace := call.announced, queuedPollingGrace
		if i == 0 {
			since, grace = call.oldest, pollingGrace
		}
		if call.reason != "" && now-since >= grace {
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
