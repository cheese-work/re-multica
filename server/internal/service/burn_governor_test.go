package service

import (
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/dispatch"
)

var burnNow = time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)

// quotaRowAt is a 5h reading whose window is `elapsed` (0..1) over at now.
func quotaRowAt(account int64, used, elapsed float64, now time.Time) map[string]any {
	resets := now.Add(time.Duration((1 - elapsed) * float64(5*time.Hour)))
	return map[string]any{"account_id": account, "platform": "anthropic", "window": "5h",
		"used_percent": used, "resets_at": resets.UTC().Format(time.RFC3339)}
}

// TestBurnGovernorReplay drives a series of ticks and checks the level after
// each: slow down, urgent only, hold, speed up, and never above the limit.
func TestBurnGovernorReplay(t *testing.T) {
	none := map[string]any{"account_id": int64(1), "platform": "anthropic", "window": "5h", "used_percent": nil, "resets_at": nil}
	state := BurnState{}
	for i, tick := range []struct {
		name   string
		used   any // used_percent at 50% elapsed; nil: no reading
		steps  int
		urgent bool
	}{
		{"on pace", 45.0, 0, false},
		{"above 1.0", 55.0, 1, false},
		{"above 1.3", 70.0, 2, true},
		{"missing data holds", nil, 2, true},
		{"0% on an active 5h window is missing", 0.0, 2, true},
		{"between 1.0 and 1.3 lifts urgent only", 60.0, 3, false},
		{"between 0.8 and 1.0 holds", 45.0, 3, false},
		{"below 0.8", 30.0, 2, false},
		{"below 0.8 again", 30.0, 1, false},
		{"below 0.8 to the owner's limit", 30.0, 0, false},
		{"never above it", 30.0, 0, false},
	} {
		now := burnNow.Add(time.Duration(i) * time.Second)
		row := none
		if used, ok := tick.used.(float64); ok {
			row = quotaRowAt(1, used, 0.5, now)
		}
		state = NextBurnState(state, []map[string]any{row}, 9, now)
		if state.Steps != tick.steps || state.UrgentOnly != tick.urgent {
			t.Fatalf("%s: steps=%d urgent=%v, want %d %v", tick.name, state.Steps, state.UrgentOnly, tick.steps, tick.urgent)
		}
	}
}

func TestBurnGovernorLevelRules(t *testing.T) {
	hot := NextBurnState(BurnState{}, []map[string]any{quotaRowAt(1, 80, 0.5, burnNow), quotaRowAt(2, 70, 0.5, burnNow)}, 9, burnNow)
	if hot.Steps != 1 || !hot.UrgentOnly {
		t.Fatalf("hot pool: %+v", hot)
	}
	// The hot accounts disappear and another reads low: the level must not rise.
	cold := []map[string]any{quotaRowAt(3, 5, 0.5, burnNow)}
	if got := NextBurnState(hot, cold, 9, burnNow); got.Steps != 1 || !got.UrgentOnly {
		t.Fatalf("missing hot account raised the level: %+v", got)
	}
	// After its window reset, the old reading no longer matters.
	later := burnNow.Add(6 * time.Hour)
	if got := NextBurnState(hot, []map[string]any{quotaRowAt(3, 5, 0.5, later)}, 9, later); got.Steps != 0 || got.UrgentOnly {
		t.Fatalf("reset window still held the level: %+v", got)
	}
	// One spent account does not stop a pool that has room.
	pool := []map[string]any{quotaRowAt(1, 100, 0.5, burnNow), quotaRowAt(2, 10, 0.5, burnNow), quotaRowAt(3, 10, 0.5, burnNow)}
	if got := NextBurnState(BurnState{}, pool, 9, burnNow); got.Steps != 0 || *got.Pace != 0.8 || got.Accounts["1/5h"] != 2 {
		t.Fatalf("pool pace: %+v", got)
	}
	// Steps never exceed what the largest agent limit can give up.
	if got := NextBurnState(BurnState{Steps: 3}, pool[:1], 3, burnNow); got.Steps != 3 {
		t.Fatalf("steps = %d, want 3", got.Steps)
	}
}

func TestAdmitBurnGovernor(t *testing.T) {
	on := &DispatchPolicy{BurnGovernor: true}
	for _, tc := range []struct {
		name  string
		facts AdmitFacts
		want  dispatch.ReasonCode
	}{
		{"log only refuses nothing", AdmitFacts{Policy: &DispatchPolicy{}, BurnUrgentOnly: true, BurnSteps: 5, ActiveRuns: 9, AgentLimit: 6}, ""},
		{"urgent only refuses", AdmitFacts{Policy: on, BurnUrgentOnly: true, AgentLimit: 6}, dispatch.ReasonPaceUrgentOnly},
		{"urgent issue passes", AdmitFacts{Policy: on, BurnUrgentOnly: true, Urgent: true, AgentLimit: 6}, ""},
		{"urgent issue still counts slots", AdmitFacts{Policy: on, BurnUrgentOnly: true, Urgent: true, BurnSteps: 2, ActiveRuns: 4, AgentLimit: 6}, dispatch.ReasonPaceLimit},
		{"a step below the limit is full", AdmitFacts{Policy: on, BurnSteps: 1, ActiveRuns: 5, AgentLimit: 6}, dispatch.ReasonPaceLimit},
		{"a free slot", AdmitFacts{Policy: on, BurnSteps: 1, ActiveRuns: 4, AgentLimit: 6}, ""},
		{"one run always stays", AdmitFacts{Policy: on, BurnSteps: 9, AgentLimit: 2}, ""},
		{"no steps leaves the limit to the claim", AdmitFacts{Policy: on, ActiveRuns: 9, AgentLimit: 6}, ""},
		{"a person's mention passes", AdmitFacts{Policy: on, BurnUrgentOnly: true, HumanMention: true}, ""},
		{"a person's assignment passes", AdmitFacts{Policy: on, BurnUrgentOnly: true, PersonRequest: true}, ""},
	} {
		if got := Admit(tc.facts); got != tc.want {
			t.Errorf("%s: Admit() = %q, want %q", tc.name, got, tc.want)
		}
	}
}
