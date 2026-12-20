package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// TestResolveViewingTZCanonicalizesLegacyAlias pins RC-225: a browser on
// macOS/Chrome reports `Asia/Saigon` (CLDR keeps the legacy id), Go accepts
// it, but a Postgres built against a tzdata without the `backward` links
// (Debian 13's split tzdata-legacy, which the pgvector image ships) does not,
// so every date-bucketed dashboard query 500'd with `time zone "Asia/Saigon"
// not recognized` and the Usage page read $0.00 / 0 tokens.
func TestResolveViewingTZCanonicalizesLegacyAlias(t *testing.T) {
	h := &Handler{}
	for alias, want := range map[string]string{
		"Asia/Saigon":          "Asia/Ho_Chi_Minh",
		"Asia/Calcutta":        "Asia/Kolkata",
		"Europe/Kiev":          "Europe/Kyiv",
		"America/Buenos_Aires": "America/Argentina/Buenos_Aires",
		"America/New_York":     "America/New_York", // canonical passes through
	} {
		req := httptest.NewRequest("GET", "/api/dashboard/usage/daily?tz="+alias, nil)
		if got := h.resolveViewingTZ(req); got != want {
			t.Errorf("resolveViewingTZ(?tz=%s) = %q, want %q", alias, got, want)
		}
	}
}

// Every alias must still be one Go accepts (so it reaches the map at all),
// and every target must be a canonical name Go loads and that is not itself
// an alias. The targets were checked against pg_timezone_names on a
// Postgres 17 / tzdata 2026f server without tzdata-legacy.
func TestLegacyTZAliasesAreCanonical(t *testing.T) {
	for alias, canonical := range legacyTZAliases {
		if alias == canonical {
			t.Errorf("%s maps to itself", alias)
		}
		if _, ok := legacyTZAliases[canonical]; ok {
			t.Errorf("%s maps to another alias %s", alias, canonical)
		}
		if _, err := time.LoadLocation(canonical); err != nil {
			t.Errorf("%s -> %s: target does not load: %v", alias, canonical, err)
		}
	}
}

// usageTotals is what the Usage page's Cost and Tokens KPIs add up for one
// provider.
type usageTotals struct {
	tokens, costTicks int64
}

func sumUsageRows(body []byte, provider string, dateFrom string, t *testing.T) usageTotals {
	t.Helper()
	var rows []struct {
		Date             string `json:"date"`
		Provider         string `json:"provider"`
		InputTokens      int64  `json:"input_tokens"`
		OutputTokens     int64  `json:"output_tokens"`
		CacheReadTokens  int64  `json:"cache_read_tokens"`
		CacheWriteTokens int64  `json:"cache_write_tokens"`
		CostUSDTicks     int64  `json:"cost_usd_ticks"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var out usageTotals
	for _, r := range rows {
		if r.Provider != provider || (r.Date != "" && r.Date < dateFrom) {
			continue
		}
		out.tokens += r.InputTokens + r.OutputTokens + r.CacheReadTokens + r.CacheWriteTokens
		out.costTicks += r.CostUSDTicks
	}
	return out
}

// TestDashboardUsageLegacyViewerTZMatchesLeaderboard replays RC-225 end to end
// on the Usage page's own requests: 30D, all projects, a browser reporting
// `Asia/Saigon`. The page fetches usage/daily over whole weeks (35 days) and
// trims to the last 30 calendar days client-side, and fetches usage/by-agent
// over exactly 30. Both must answer, and the Cost / Tokens KPIs built from
// the daily rows must equal the leaderboard built from the per-agent rows.
func TestDashboardUsageLegacyViewerTZMatchesLeaderboard(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	const alias, canonical, provider = "Asia/Saigon", "Asia/Ho_Chi_Minh", "rc225-legacy-tz"

	var runtimeID, agentID string
	dbfx.QueryRow(t, `SELECT id FROM agent_runtime WHERE workspace_id = $1 LIMIT 1`, testWorkspaceID).Scan(&runtimeID)
	dbfx.QueryRow(t, `SELECT id FROM agent WHERE workspace_id = $1 LIMIT 1`, testWorkspaceID).Scan(&agentID)
	t.Cleanup(func() {
		testPool.Exec(ctx, `DELETE FROM task_usage_hourly WHERE runtime_id = $1 AND provider = $2`, runtimeID, provider)
	})
	// Two priced buckets three and ten days ago: well inside 30D, so neither
	// the 35-day fetch nor the 30-day trim can move them.
	dbfx.Exec(t, `
		INSERT INTO task_usage_hourly (
			bucket_hour, workspace_id, runtime_id, agent_id, project_id,
			provider, model,
			input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, event_count,
			cost_usd_ticks, uncosted_input_tokens, uncosted_output_tokens,
			uncosted_cache_read_tokens, uncosted_cache_write_tokens
		)
		SELECT date_trunc('hour', now() - d * interval '1 day'), $1, $2, $3, NULL,
			$4, 'rc225-model', 1000, 200, 300, 0, 1, 12345, 0, 0, 0, 0
		FROM unnest(ARRAY[3, 10]) AS d
	`, testWorkspaceID, runtimeID, agentID, provider)
	want := usageTotals{tokens: 2 * 1500, costTicks: 2 * 12345}

	loc, err := time.LoadLocation(canonical)
	if err != nil {
		t.Fatalf("load %s: %v", canonical, err)
	}
	now := pinDayWindowClock(t, time.Now())
	trimFrom := sinceFromDays(now, 29, loc).Format("2006-01-02")

	// Before the fix the handler sent the alias itself to SQL. On a Postgres
	// without the tzdata backward links that is the 500 behind the empty
	// chart, while the leaderboard (which uses the zone only in Go) still
	// fills. Assert that half only where the server really rejects the alias.
	var pgKnowsAlias bool
	dbfx.QueryRow(t, `SELECT EXISTS (SELECT 1 FROM pg_timezone_names WHERE name = $1)`, alias).Scan(&pgKnowsAlias)
	if pgKnowsAlias {
		t.Logf("this Postgres accepts %s; the pre-fix failure cannot be replayed here", alias)
	} else {
		since := pgtype.Timestamptz{Time: sinceFromDays(now, 35, loc), Valid: true}
		if _, err := testHandler.listDashboardUsageDaily(ctx, parseUUID(testWorkspaceID), alias, since, pgtype.UUID{}, "", pgtype.UUID{}); err == nil {
			t.Fatalf("raw %s reached SQL without error; the fixture no longer reproduces RC-225", alias)
		}
	}

	daily := httptest.NewRecorder()
	testHandler.GetDashboardUsageDaily(daily, newRequest("GET", "/api/dashboard/usage/daily?days=35&tz="+alias, nil))
	if daily.Code != http.StatusOK {
		t.Fatalf("usage/daily tz=%s: status %d, want 200: %s", alias, daily.Code, daily.Body.String())
	}
	byAgent := httptest.NewRecorder()
	testHandler.GetDashboardUsageByAgent(byAgent, newRequest("GET", "/api/dashboard/usage/by-agent?days=30&tz="+alias, nil))
	if byAgent.Code != http.StatusOK {
		t.Fatalf("usage/by-agent tz=%s: status %d, want 200: %s", alias, byAgent.Code, byAgent.Body.String())
	}

	kpi := sumUsageRows(daily.Body.Bytes(), provider, trimFrom, t)
	leaderboard := sumUsageRows(byAgent.Body.Bytes(), provider, "", t)
	if kpi != want {
		t.Errorf("Cost/Tokens KPI from usage/daily = %+v, want %+v", kpi, want)
	}
	if leaderboard != want {
		t.Errorf("leaderboard from usage/by-agent = %+v, want %+v", leaderboard, want)
	}
}
