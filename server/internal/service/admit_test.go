package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/dispatch"
)

// TestAdmitDecisionTable pins every run admission branch (RC-329): five
// declines, the explicit human @mention bypass, and the inert default for a
// workspace without a dispatch policy.
func TestAdmitDecisionTable(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Minute), now.Add(time.Hour)
	gated := func(mod func(*DispatchPolicy)) *DispatchPolicy {
		p := &DispatchPolicy{}
		if mod != nil {
			mod(p)
		}
		return p
	}
	busy := AdmitFacts{ClockWakeup: true, InputUnchanged: true, ReviewRequest: true, HeadAnswered: true, Runs7d: 99, Unstarted: true, OwnerStarted: 99}

	unchanged := func(p *DispatchPolicy) { p.Unchanged = true }
	answered := func(p *DispatchPolicy) { p.HeadAnswered = true }
	wip3 := func(p *DispatchPolicy) { p.WIPCap = 3 }
	everyRule := func(p *DispatchPolicy) {
		p.Paused, p.Unchanged, p.HeadAnswered, p.RunCap7d, p.WIPCap = true, true, true, 1, 1
	}
	cases := []struct {
		name  string
		facts AdmitFacts
		want  dispatch.ReasonCode
	}{
		{"no policy is inert", busy, ""},
		{"empty policy admits", AdmitFacts{Policy: gated(nil)}, ""},
		{"paused", AdmitFacts{Policy: gated(func(p *DispatchPolicy) { p.Paused = true })}, dispatch.ReasonDispatchPaused},
		{"paused until a later time", AdmitFacts{Policy: gated(func(p *DispatchPolicy) { p.Paused, p.PausedUntil = true, &future })}, dispatch.ReasonDispatchPaused},
		{"pause expired", AdmitFacts{Policy: gated(func(p *DispatchPolicy) { p.Paused, p.PausedUntil = true, &past })}, ""},
		{"paused but a person named the agent", AdmitFacts{Policy: gated(func(p *DispatchPolicy) { p.Paused = true }), HumanMention: true}, ""},
		{"paused refuses another agent's mention", AdmitFacts{Policy: gated(func(p *DispatchPolicy) { p.Paused = true }), ReviewRequest: true}, dispatch.ReasonDispatchPaused},
		{"clock wakeup with an unchanged input", AdmitFacts{Policy: gated(unchanged), ClockWakeup: true, InputUnchanged: true}, dispatch.ReasonUnchanged},
		{"clock wakeup after new input", AdmitFacts{Policy: gated(unchanged), ClockWakeup: true}, ""},
		{"unchanged applies to clock wakeups only", AdmitFacts{Policy: gated(unchanged), InputUnchanged: true}, ""},
		{"review request on an answered head", AdmitFacts{Policy: gated(answered), ReviewRequest: true, HeadAnswered: true}, dispatch.ReasonHeadAnswered},
		{"assignment on an answered head", AdmitFacts{Policy: gated(answered), HeadAnswered: true}, ""},
		{"head answered but a person asked", AdmitFacts{Policy: gated(answered), HeadAnswered: true, HumanMention: true}, ""},
		{"run cap reached", AdmitFacts{Policy: gated(func(p *DispatchPolicy) { p.RunCap7d = 5 }), Runs7d: 5}, dispatch.ReasonRunCap},
		{"run cap not reached", AdmitFacts{Policy: gated(func(p *DispatchPolicy) { p.RunCap7d = 5 }), Runs7d: 4}, ""},
		{"run cap off", AdmitFacts{Policy: gated(nil), Runs7d: 500}, ""},
		{"wip set to 3 is full", AdmitFacts{Policy: gated(wip3), Unstarted: true, OwnerStarted: 3}, dispatch.ReasonWIPFull},
		{"wip set to 3 has a free slot", AdmitFacts{Policy: gated(wip3), Unstarted: true, OwnerStarted: 2}, ""},
		{"wip set to 1 is full", AdmitFacts{Policy: gated(func(p *DispatchPolicy) { p.WIPCap = 1 }), Unstarted: true, OwnerStarted: 1}, dispatch.ReasonWIPFull},
		{"wip ignores started issues", AdmitFacts{Policy: gated(wip3), OwnerStarted: 9}, ""},
		{"wip cap zero is off", AdmitFacts{Policy: gated(func(p *DispatchPolicy) { p.WIPCap = 0 }), Unstarted: true, OwnerStarted: 9}, ""},
		{"a person's mention passes every gate", AdmitFacts{Policy: gated(everyRule), HumanMention: true, ClockWakeup: true, InputUnchanged: true, HeadAnswered: true, Runs7d: 9, Unstarted: true, OwnerStarted: 9}, ""},
		{"pause is checked first", AdmitFacts{Policy: gated(func(p *DispatchPolicy) { p.Paused, p.RunCap7d = true, 1 }), Runs7d: 9}, dispatch.ReasonDispatchPaused},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.facts.Now = now
			if got := Admit(tc.facts); got != tc.want {
				t.Fatalf("Admit() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseDispatchPolicy(t *testing.T) {
	until := "2026-12-23T00:00:00Z"
	cases := []struct {
		name     string
		settings string
		wantNil  bool
		wantErr  bool
	}{
		{"no settings", ``, true, false},
		{"no dispatch key", `{"other":1}`, true, false},
		{"null dispatch", `{"dispatch":null}`, true, false},
		{"full policy", `{"dispatch":{"paused":true,"paused_reason":"incident","paused_until":"` + until + `","run_cap_7d":40,"wip_cap":3}}`, false, false},
		{"wrong type", `{"dispatch":"on"}`, true, true},
		{"negative cap", `{"dispatch":{"run_cap_7d":-1}}`, true, true},
		{"negative wip cap", `{"dispatch":{"wip_cap":-1}}`, true, true},
		{"bad until", `{"dispatch":{"paused_until":"tomorrow"}}`, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ParseDispatchPolicy([]byte(tc.settings))
			if (err != nil) != tc.wantErr || (p == nil) != tc.wantNil {
				t.Fatalf("ParseDispatchPolicy(%s) = %+v, %v", tc.settings, p, err)
			}
		})
	}
}

// A declined run reports its own reason code, not internal_error, through the
// autopilot dispatch classifier even when wrapped.
func TestDispatchFailReasonCodeCarriesAdmissionReason(t *testing.T) {
	err := fmt.Errorf("enqueue: %w", &RunNotAdmittedError{Reason: dispatch.ReasonRunCap})
	if got := dispatchFailReasonCode(err); got != dispatch.ReasonRunCap {
		t.Fatalf("dispatchFailReasonCode = %q, want run_cap", got)
	}
}
