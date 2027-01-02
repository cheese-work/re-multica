package service

import (
	"encoding/json"
	"testing"
	"time"
)

func TestBurnGovernorProviderSaver(t *testing.T) {
	now := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour)
	reading := func(id int64, platform, window string, used float64, observed time.Time) map[string]any {
		return map[string]any{"account_id": id, "account_name": "private fixture", "platform": platform, "window": window,
			"used_percent": used, "observed_at": burnTimeString(observed), "resets_at": burnTimeString(reset)}
	}
	relay := map[string]any{"account_id": int64(4), "platform": "openai", "window": "7d", "rejection_reason": "idle_account"}
	state := BurnState{}
	tick := func(at time.Time, claudeUsed float64, claudeObserved time.Time, codexUsed float64) {
		t.Helper()
		state = NextBurnState(state, []map[string]any{
			reading(1, "anthropic", "5h", claudeUsed, claudeObserved),
			reading(1, "anthropic", "7d", 10, claudeObserved),
			reading(2, "openai", "5h", 99, at),
			reading(2, "openai", "7d", 99, at),
			reading(3, "openai", "7d", codexUsed, at),
			relay,
		}, 3, at)
	}
	snapshot := func(provider string) (got struct {
		Decision    string
		Reason      string
		Saver       bool
		Known       int
		Unknown     int
		PercentLeft *float64 `json:"percent_left"`
	}) {
		t.Helper()
		detail, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		return decodeProvider(t, detail, provider, got)
	}
	check := func(provider, decision, reason string, saver bool) {
		t.Helper()
		got := snapshot(provider)
		if got.Decision != decision || got.Reason != reason || got.Saver != saver {
			t.Fatalf("%s: got %+v, want %s/%s saver=%v", provider, got, decision, reason, saver)
		}
	}
	tick(now, 85, now, 75)
	check("claude", "normal", "within_threshold", false)
	tick(now.Add(time.Minute), 90, now.Add(time.Minute), 10)
	check("claude", "normal", "confirm_low", false)
	check("codex", "normal", "above_exit_threshold", false)
	codex := snapshot("codex")
	if codex.PercentLeft == nil || *codex.PercentLeft != 90 || codex.Known != 2 || codex.Unknown != 1 {
		t.Fatalf("best account and relay counts: %+v", codex)
	}
	tick(now.Add(2*time.Minute), 90, now.Add(time.Minute), 10)
	check("claude", "normal", "repeated_reading", false)
	tick(now.Add(3*time.Minute), 90, now.Add(3*time.Minute), 10)
	check("claude", "would_start_saver", "confirmed_low", true)
	tick(now.Add(4*time.Minute), 75, now.Add(4*time.Minute), 99)
	check("claude", "saver", "within_threshold", true)
	check("codex", "normal", "confirm_low", false)
	tick(now.Add(5*time.Minute), 30, now.Add(5*time.Minute), 99)
	check("claude", "saver", "confirm_recovery", true)
	check("codex", "would_start_saver", "confirmed_low", true)
	tick(now.Add(6*time.Minute), 30, now.Add(6*time.Minute), 99)
	check("claude", "would_end_saver", "confirmed_recovery", false)
	state = nextBurnState(state, nil, 3, now.Add(7*time.Minute), true)
	check("codex", "unknown", "read_failed", true)
	state = nextBurnState(state, nil, 3, reset, true)
	check("codex", "would_end_saver", "reset_passed", false)

	tick(now.Add(3*time.Hour), 99, now, 99)
	check("claude", "unknown", "no_fresh_reading", false)
	state = NextBurnState(state, []map[string]any{relay}, 3, reset.Add(time.Hour))
	check("codex", "unknown", "no_fresh_reading", false)
	if got := snapshot("codex"); got.Known != 0 || got.Unknown != 1 || got.PercentLeft != nil {
		t.Fatalf("relay alone: %+v", got)
	}

	state = BurnState{}
	tick(now, 99, now.Add(-2*time.Hour), 10)
	check("claude", "unknown", "no_fresh_reading", false)
	tick(now.Add(time.Minute), 99, now.Add(time.Minute), 10)
	check("claude", "normal", "confirm_low", false)
	state = nextBurnState(state, nil, 3, now.Add(2*time.Minute), true)
	tick(now.Add(3*time.Minute), 99, now.Add(3*time.Minute), 10)
	check("claude", "normal", "confirm_low", false)
	// A healthy short window or an earlier reset on another exhausted
	// window cannot restore an account whose weekly quota is still low.
	for _, shortUsed := range []float64{20, 100} {
		weeklyReset := now.Add(72 * time.Hour)
		state = BurnState{}
		for _, at := range []time.Time{now, now.Add(time.Minute), now.Add(2 * time.Minute)} {
			weekly := reading(3, "openai", "7d", 99, at)
			weekly["resets_at"] = burnTimeString(weeklyReset)
			state = NextBurnState(state, []map[string]any{
				reading(3, "openai", "5h", shortUsed, at),
				weekly,
			}, 3, at)
			if at.Equal(now.Add(time.Minute)) {
				check("codex", "would_start_saver", "confirmed_low", true)
			}
			if got := state.Providers["codex"].SaverReset; at.After(now) && !got.Equal(weeklyReset) {
				t.Fatalf("saver reset = %v, want %v", got, weeklyReset)
			}
			if got := state.Providers["codex"].EarliestReset; !got.Equal(reset) {
				t.Fatalf("logged earliest reset = %v, want %v", got, reset)
			}
		}
		state = nextBurnState(state, nil, 3, reset.Add(time.Minute), true)
		check("codex", "unknown", "read_failed", true)
		state = nextBurnState(state, nil, 3, weeklyReset, true)
		check("codex", "would_end_saver", "reset_passed", false)
	}
}

func decodeProvider[T any](t *testing.T, detail []byte, provider string, got T) T {
	t.Helper()
	var state struct{ Providers map[string]T }
	if err := json.Unmarshal(detail, &state); err != nil {
		t.Fatal(err)
	}
	value, ok := state.Providers[provider]
	if !ok {
		t.Fatalf("missing %s provider in detail: %s", provider, detail)
	}
	return value
}
