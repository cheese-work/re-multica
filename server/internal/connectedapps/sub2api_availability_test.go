package connectedapps

import (
	"context"
	"encoding/json"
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
