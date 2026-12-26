package daemon

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// liveRun is a backend whose run stays open until the test ends it.
type liveRun struct {
	messages chan agent.Message
	result   chan agent.Result
}

func (r liveRun) Execute(context.Context, string, agent.ExecOptions) (*agent.Session, error) {
	return &agent.Session{Messages: r.messages, Result: r.result}, nil
}

// The probe task's first answer lifts the hold while the task keeps running; the
// CLI's own API error text does not.
func TestProbeFirstAnswerLiftsTheHold(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]agent.Message{
		"text":      {Type: agent.MessageText, Content: "hello"},
		"thinking":  {Type: agent.MessageThinking, Content: "hmm"},
		"tool call": {Type: agent.MessageToolUse, Tool: "Bash", CallID: "c1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _ := newBatchServer(t, answerInterval(1000))
			d.pollerWakeup = make(chan struct{}, 1)
			d.runtimeIndex = map[string]Runtime{}
			d.runtimeIndex["c"] = Runtime{ID: "c", Provider: "claude"}
			key := d.breakerKey("c")
			for range breakerThreshold {
				d.breaker.failed(key, "old", "429", time.Now(), time.Time{})
			}
			d.breaker.admit(key, "probe")

			run := liveRun{make(chan agent.Message), make(chan agent.Result, 1)}
			done := make(chan error, 1)
			go func() {
				_, _, err := d.executeAndDrain(t.Context(), run, "p", agent.ExecOptions{}, slog.Default(), "probe", "", new(atomic.Int32))
				done <- err
			}()
			// The channel is unbuffered: once a later message is taken, the
			// earlier ones are fully handled.
			sync := agent.Message{Type: agent.MessageStatus}
			for _, msg := range []agent.Message{
				{Type: agent.MessageText, Content: "API Error: 429 overloaded", Synthetic: true},
				{Type: agent.MessageError, Content: "API Error: 429 overloaded"},
				sync,
			} {
				run.messages <- msg
			}
			if n, _ := d.breaker.allowance(key, time.Now()); n != 0 || len(d.breaker.held()) != 1 {
				t.Fatalf("after an error message: allowance %d, held %v", n, d.breaker.held())
			}

			run.messages <- answer
			run.messages <- sync
			if n, restricted := d.breaker.allowance(key, time.Now()); n != 1 || !restricted || len(d.breaker.held()) != 0 {
				t.Fatalf("after the answer: allowance %d restricted %v held %v, want one queued task claimable", n, restricted, d.breaker.held())
			}
			select {
			case <-d.pollerWakeup:
			default:
				t.Error("the poller was not woken")
			}

			run.result <- agent.Result{Status: "completed"}
			close(run.messages)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Draining steps 1, 2, 4 on first answers, and one task moves it only once.
func TestDrainAdvancesOnAnswers(t *testing.T) {
	t.Parallel()
	b := openScope(breakerThreshold)
	allowance := func(want int) {
		t.Helper()
		if n, _ := b.allowance("codex/", time.Now()); n != want {
			t.Fatalf("allowance = %d, want %d", n, want)
		}
	}
	b.admit("codex/", "probe")
	b.answered("probe")
	allowance(1)
	b.admit("codex/", "a")
	allowance(0)
	b.answered("a")
	b.answered("a")
	b.succeeded("codex/", "a")
	allowance(2)
	b.release("codex/", "a")
	b.release("codex/", "probe")
	allowance(2)
	b.admit("codex/", "b")
	b.admit("codex/", "c")
	allowance(0)
	b.answered("b")
	allowance(3) // limit 4, c still unanswered
	b.release("codex/", "b")
	b.release("codex/", "c")
	allowance(4)
}

// A provider that answers and then fails every run still opens the breaker.
func TestAnswersDoNotHideRepeatedFailures(t *testing.T) {
	t.Parallel()
	var b providerBreaker
	for i := range breakerThreshold {
		id := string(rune('a' + i))
		b.admit("claude/", id)
		b.answered(id)
		if opened := b.failed("claude/", id, "529", time.Now(), time.Time{}); opened != (i == breakerThreshold-1) {
			t.Fatalf("failure %d: opened = %v", i+1, opened)
		}
		b.release("claude/", id)
	}
}
