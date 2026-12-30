package service

import (
	"testing"
	"time"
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
	// Steps never exceed what the largest agent limit can give up.
	if got := NextBurnState(BurnState{Steps: 3}, []map[string]any{quotaRowAt(1, 100, 0.5, burnNow)}, 3, burnNow); got.Steps != 3 {
		t.Fatalf("steps = %d, want 3", got.Steps)
	}
}

// Idle accounts must not average away one that is burning too fast.
func TestBurnGovernorOneAccountIsNotDiluted(t *testing.T) {
	rows := []map[string]any{quotaRowAt(1, 100, 0.5, burnNow), quotaRowAt(2, 5, 0.5, burnNow), quotaRowAt(3, 5, 0.5, burnNow)}
	got := NextBurnState(BurnState{Steps: 2, UrgentOnly: true}, rows, 9, burnNow)
	if got.Steps != 3 || !got.UrgentOnly || got.Pace == nil || *got.Pace != 2 {
		t.Fatalf("diluted: %+v", got)
	}
}

// Losing any account that was read, hot or not, never raises the level.
func TestBurnGovernorIncompleteSnapshotNeverRaises(t *testing.T) {
	complete := []map[string]any{quotaRowAt(1, 30, 0.5, burnNow), quotaRowAt(2, 30, 0.5, burnNow)}
	first := NextBurnState(BurnState{Steps: 3}, complete, 9, burnNow)
	if first.Steps != 2 {
		t.Fatalf("complete snapshot: %+v", first)
	}
	unread := func(resets any) map[string]any {
		return map[string]any{"account_id": int64(2), "platform": "anthropic", "window": "5h", "used_percent": nil, "resets_at": resets}
	}
	for name, rows := range map[string][]map[string]any{
		"account gone":            complete[:1],
		"reading failed":          {complete[0], unread(nil)},
		"stale in an open window": {complete[0], unread(complete[1]["resets_at"])},
		"0% in an open 5h window": {complete[0], quotaRowAt(2, 0, 0.5, burnNow)},
	} {
		if got := NextBurnState(first, rows, 9, burnNow); got.Steps != 2 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// Unread in an open window blocks even without an earlier reading of it.
	if got := NextBurnState(BurnState{Steps: 3}, []map[string]any{complete[0], unread(complete[1]["resets_at"])}, 9, burnNow); got.Steps != 3 {
		t.Errorf("never read: %+v", got)
	}
	// So does a failed usage read: no reading, no time of one, no reset.
	if got := NextBurnState(BurnState{Steps: 3}, []map[string]any{complete[0], unread(nil)}, 9, burnNow); got.Steps != 3 {
		t.Errorf("failed read: %+v", got)
	}
	if got := NextBurnState(first, complete, 9, burnNow); got.Steps != 1 {
		t.Errorf("complete again: %+v", got)
	}
}

// Every window, every way of not having its reading: the level never comes
// down. The other account alone would take a step back and lift urgent only.
func TestBurnGovernorIncompleteWindowNeverLowers(t *testing.T) {
	for window, length := range burnWindows {
		ahead := burnNow.Add(length / 2).Format(time.RFC3339)
		row := func(account int64, used, resets, observed any) map[string]any {
			return map[string]any{"account_id": account, "platform": "openai", "window": window,
				"used_percent": used, "resets_at": resets, "observed_at": observed}
		}
		now := burnNow.Format(time.RFC3339)
		old := burnNow.Add(-2 * time.Hour).Format(time.RFC3339)
		past := burnNow.Add(-time.Minute).Format(time.RFC3339)
		good := row(1, 30.0, ahead, now)
		full := []map[string]any{good, row(2, 30.0, ahead, now)}
		before := NextBurnState(BurnState{Steps: 4}, full, 9, burnNow)
		before.UrgentOnly = true
		if got := NextBurnState(before, full, 9, burnNow); got.Steps != before.Steps-1 || got.UrgentOnly {
			t.Fatalf("%s complete: %+v", window, got)
		}
		for name, c := range map[string]struct {
			prev BurnState
			rows []map[string]any
		}{
			"missing":          {before, []map[string]any{good}},
			"unread":           {BurnState{Steps: 3, UrgentOnly: true}, []map[string]any{good, row(2, nil, ahead, now)}},
			"failed":           {BurnState{Steps: 3, UrgentOnly: true}, []map[string]any{good, row(2, nil, nil, nil)}},
			"stale":            {BurnState{Steps: 3, UrgentOnly: true}, []map[string]any{good, row(2, nil, ahead, old)}},
			"stale past reset": {BurnState{Steps: 3, UrgentOnly: true}, []map[string]any{good, row(2, nil, past, old)}},
			"no reset time":    {BurnState{Steps: 3, UrgentOnly: true}, []map[string]any{good, row(2, 30.0, nil, now)}},
			"malformed reset":  {BurnState{Steps: 3, UrgentOnly: true}, []map[string]any{good, row(2, 30.0, "soon", now)}},
		} {
			// A lower owner limit must not lower the count on such a tick either.
			for _, maxSteps := range []int{9, 1} {
				got := NextBurnState(c.prev, c.rows, maxSteps, burnNow)
				if got.Steps != c.prev.Steps || !got.UrgentOnly {
					t.Errorf("%s %s (max %d): steps=%d urgent=%v", window, name, maxSteps, got.Steps, got.UrgentOnly)
				}
			}
		}
	}
}

func TestBurnGovernorUnavailableWindow(t *testing.T) {
	for _, window := range []string{"5h", "7d"} {
		t.Run(window, func(t *testing.T) {
			reset := burnNow.Add(burnWindows[window] / 2)
			prev := BurnState{Steps: 3, UrgentOnly: true, Seen: map[string]time.Time{"2/" + window: reset}}
			good := quotaRowAt(1, 20, 0.5, burnNow)
			unavailable := map[string]any{"account_id": int64(2), "window": window, "used_percent": nil,
				"resets_at": reset.Format(time.RFC3339), "traffic_unavailable": true}
			got := NextBurnState(prev, []map[string]any{good, unavailable}, 9, burnNow)
			if got.Steps != 2 || got.UrgentOnly || len(got.Seen) != 1 {
				t.Fatalf("unavailable stale window held level or stayed seen: %+v", got)
			}
			// A vanished account has no explicit availability evidence.
			got = NextBurnState(prev, []map[string]any{good}, 9, burnNow)
			if got.Steps != 3 || !got.UrgentOnly {
				t.Fatalf("vanished account: %+v", got)
			}
			unavailable["traffic_unavailable"] = false
			got = NextBurnState(prev, []map[string]any{good, unavailable}, 9, burnNow)
			if got.Steps != 3 || !got.UrgentOnly {
				t.Fatalf("available missing reading: %+v", got)
			}
			unavailable["traffic_unavailable"] = true
			unavailable["used_percent"] = 90.0
			got = NextBurnState(prev, []map[string]any{good, unavailable}, 9, burnNow)
			if got.Steps != 4 || !got.UrgentOnly {
				t.Fatalf("fresh exhausted reading ignored: %+v", got)
			}
		})
	}
}

func TestBurnGovernorWeeklyOnly(t *testing.T) {
	row := map[string]any{"account_id": int64(1), "window": "7d", "used_percent": 20.0,
		"resets_at": burnNow.Add(84 * time.Hour).Format(time.RFC3339)}
	got := NextBurnState(BurnState{Steps: 3, UrgentOnly: true}, []map[string]any{row}, 9, burnNow)
	if got.Steps != 2 || got.UrgentOnly {
		t.Fatalf("weekly-only account held level: %+v", got)
	}
	// An unknown 5h window is still represented and must prevent recovery.
	unknown := map[string]any{"account_id": int64(1), "window": "5h", "used_percent": nil}
	got = NextBurnState(BurnState{Steps: 3, UrgentOnly: true}, []map[string]any{row, unknown}, 9, burnNow)
	if got.Steps != 3 || !got.UrgentOnly {
		t.Fatalf("unknown window allowed recovery: %+v", got)
	}
}

func TestBurnGovernorInactiveWindowAllowsRecovery(t *testing.T) {
	reset := burnNow.Add(time.Hour)
	prev := BurnState{Steps: 3, UrgentOnly: true, Seen: map[string]time.Time{"2/5h": reset}}
	low := quotaRowAt(1, 20, 0.5, burnNow)
	for _, tc := range []struct {
		reason  string
		recover bool
	}{
		{"no_active_window", true},
		{"expired_window", true},
		{"idle_account", true},
		{"read_failed", false},
		{"stale_read", false},
		{"unknown_reading", false},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			row := map[string]any{"account_id": int64(2), "window": "5h", "rejection_reason": tc.reason}
			got := NextBurnState(prev, []map[string]any{low, row}, 9, burnNow)
			if tc.recover {
				if _, seen := got.Seen["2/5h"]; got.Steps != 2 || got.UrgentOnly || seen {
					t.Fatalf("inactive window held the decision: steps=%d urgent=%v seen=%v", got.Steps, got.UrgentOnly, seen)
				}
				return
			}
			if got.Steps != 3 || !got.UrgentOnly {
				t.Fatalf("unverified window allowed recovery: steps=%d urgent=%v", got.Steps, got.UrgentOnly)
			}
		})
	}
}
