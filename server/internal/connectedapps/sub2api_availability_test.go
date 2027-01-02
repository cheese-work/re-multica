package connectedapps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"
)

func TestSub2APIAvailability(t *testing.T) {
	future := contractNow.Add(time.Hour).Format(time.RFC3339)
	past := contractNow.Add(-time.Second).Format(time.RFC3339)
	for name, tc := range map[string]struct {
		fields      string
		unavailable bool
	}{
		"active":               {`"status":"active","schedulable":true`, false},
		"missing availability": {`"name":"account"`, false},
		"disabled":             {`"status":"disabled"`, true},
		"unschedulable":        {`"schedulable":false`, true},
		"rate limited":         {fmt.Sprintf(`"rate_limit_reset_at":%q`, future), true},
		"temporarily blocked":  {fmt.Sprintf(`"temp_unschedulable_until":%q`, future), true},
		"overloaded":           {fmt.Sprintf(`"overload_until":%q`, future), true},
		"expired block":        {fmt.Sprintf(`"rate_limit_reset_at":%q,"temp_unschedulable_until":%q,"overload_until":%q`, past, past, past), false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, stale := range []bool{false, true} {
				observed := contractNow.Add(-time.Minute)
				if stale {
					observed = contractNow.Add(-2 * time.Hour)
				}
				get := func(_ context.Context, _ string, _ url.Values, out any) error {
					body := fmt.Sprintf(`{"data":{"total":1,"items":[{"id":1,"platform":"openai",%s,"extra":{"codex_7d_used_percent":90,"codex_7d_reset_at":%q,"codex_usage_updated_at":%q}}]}}`, tc.fields, future, observed.Format(time.RFC3339))
					return json.Unmarshal([]byte(body), out)
				}
				rows, err := sub2apiAccountQuota(context.Background(), get, contractNow)
				if err != nil || len(rows) != 1 {
					t.Fatalf("rows=%v err=%v", rows, err)
				}
				if rows[0]["traffic_unavailable"] != tc.unavailable {
					t.Fatalf("availability: %v", rows)
				}
				if stale != (rows[0]["used_percent"] == nil) {
					t.Fatalf("fresh reading lost or stale reading used: %v", rows)
				}
			}
		})
	}
}

func TestSub2APIWeeklyOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		five  string
		stale bool
		want  int
	}{
		"no open window":      {`{"utilization":0}`, false, 1},
		"unknown":             {`{"utilization":0,"unknown":true}`, false, 2},
		"utilization unknown": {`{"utilization":0,"utilization_unknown":true}`, false, 2},
		"absent":              {`null`, false, 2},
		"stale":               {`{"utilization":0}`, true, 2},
	} {
		t.Run(name, func(t *testing.T) {
			observed := contractNow.Add(-time.Minute)
			if tc.stale {
				observed = contractNow.Add(-2 * time.Hour)
			}
			get := func(_ context.Context, path string, _ url.Values, out any) error {
				body := `{"data":{"total":1,"items":[{"id":1,"platform":"anthropic","type":"oauth","status":"active","schedulable":true}]}}`
				if path != "/api/v1/admin/accounts" {
					body = fmt.Sprintf(`{"data":{"updated_at":%q,"five_hour":%s,"seven_day":{"utilization":20,"resets_at":%q}}}`, observed.Format(time.RFC3339), tc.five, contractNow.Add(84*time.Hour).Format(time.RFC3339))
				}
				return json.Unmarshal([]byte(body), out)
			}
			rows, err := sub2apiAccountQuota(context.Background(), get, contractNow)
			if err != nil || len(rows) != tc.want {
				t.Fatalf("rows=%v err=%v want %d", rows, err, tc.want)
			}
			if tc.want == 1 && (rows[0]["window"] != "7d" || rows[0]["used_percent"] != 20.0) {
				t.Fatalf("weekly reading lost: %v", rows)
			}
			if tc.want == 2 && rows[0]["used_percent"] != nil {
				t.Fatalf("unknown/stale 5h became a reading: %v", rows)
			}
		})
	}
}

func TestSub2APIBurnWindowReasons(t *testing.T) {
	past := contractNow.Add(-time.Hour).Format(time.RFC3339)
	active := contractNow.Add(time.Hour).Format(time.RFC3339)
	stale := contractNow.Add(-2 * time.Hour).Format(time.RFC3339)
	fresh := contractNow.Format(time.RFC3339)
	for _, tc := range []struct {
		name, activity, observed, five, reason string
		source                                 string
		fail                                   bool
	}{
		{"known closed", "", fresh, `{"utilization":0}`, "no_active_window", "passive", false},
		{"passive closure after sampling stopped", "", stale, `{"utilization":0}`, "no_active_window", "passive", false},
		{"stale without passive closure evidence", "", stale, `{"utilization":0}`, "stale_read", "", false},
		{"expired without later traffic", fmt.Sprintf(`,"session_window_end":%q,"last_used_at":%q`, past, stale), stale, `{"utilization":0}`, "expired_window", "passive", false},
		{"expired with later traffic", fmt.Sprintf(`,"session_window_end":%q,"last_used_at":%q`, past, fresh), stale, `{"utilization":0}`, "stale_read", "passive", false},
		{"explicitly idle", `,"last_used_at":null`, "", `{"unknown":true}`, "idle_account", "passive", false},
		{"no traffic evidence", "", "", `{"unknown":true}`, "unknown_reading", "passive", false},
		{"stale open window", `,"last_used_at":null`, stale, fmt.Sprintf(`{"utilization":5,"resets_at":%q}`, active), "stale_read", "passive", false},
		{"failed read while idle", `,"last_used_at":null`, "", `null`, "read_failed", "passive", true},
		{"fresh open window", "", fresh, fmt.Sprintf(`{"utilization":5,"resets_at":%q}`, active), "", "passive", false},
		{"sample recorded during query", "", contractNow.Add(2 * time.Second).Format(time.RFC3339), fmt.Sprintf(`{"utilization":90,"resets_at":%q}`, active), "", "passive", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			get := func(_ context.Context, path string, query url.Values, out any) error {
				body := fmt.Sprintf(`{"data":{"total":1,"items":[{"id":2,"platform":"anthropic","type":"oauth"%s}]}}`, tc.activity)
				if path != "/api/v1/admin/accounts" {
					if query.Get("source") != "passive" {
						t.Fatal("quota read must be passive")
					}
					if tc.fail {
						return errors.New("fixture failure")
					}
					observed := "null"
					if tc.observed != "" {
						observed = fmt.Sprintf("%q", tc.observed)
					}
					body = fmt.Sprintf(`{"data":{"source":%q,"updated_at":%s,"five_hour":%s}}`, tc.source, observed, tc.five)
				}
				return json.Unmarshal([]byte(body), out)
			}
			rows, err := sub2apiBurnQuota(t.Context(), get, contractNow)
			if err != nil || len(rows) != 2 {
				t.Fatalf("quota rows=%d err=%v", len(rows), err)
			}
			if row := rows[0]; row["window"] != "5h" || row["rejection_reason"] != tc.reason ||
				(row["used_percent"] != nil) != (tc.reason == "") {
				t.Fatalf("5h classification=%v, want %q", row["rejection_reason"], tc.reason)
			}
		})
	}
}

func TestSub2APICodexFiveHour(t *testing.T) {
	for _, age := range []time.Duration{time.Minute, 2 * time.Hour} {
		get := func(_ context.Context, _ string, _ url.Values, out any) error {
			reset := contractNow.Add(time.Hour).Format(time.RFC3339)
			body := fmt.Sprintf(`{"data":{"total":1,"items":[{"id":1,"platform":"openai","extra":{
    "codex_5h_used_percent":0,"codex_5h_reset_at":%q,"codex_7d_used_percent":55,"codex_7d_reset_at":%q,
    "codex_usage_updated_at":%q}}]}}`, reset, reset, contractNow.Add(-age).Format(time.RFC3339))
			return json.Unmarshal([]byte(body), out)
		}
		for _, read := range []func(context.Context, Get, time.Time) ([]Row, error){sub2apiAccountQuota, sub2apiBurnQuota} {
			rows, err := read(t.Context(), get, contractNow)
			if err != nil || len(rows) != 2 || rows[1]["window"] != "5h" {
				t.Fatalf("Codex 5h is missing: rows=%v err=%v", rows, err)
			}
			var want any
			if age == time.Minute {
				want = 0.0
			}
			if got := rows[1]["used_percent"]; got != want {
				t.Fatalf("Codex 5h (%s) = %v, want %v", age, got, want)
			}
		}
	}
}
