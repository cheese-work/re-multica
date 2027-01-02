package connectedapps

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Sub2APIConnector reads account quota and API key usage from a Sub2API
// server. It is off (ok false) unless all three settings are present. The key
// should be a scoped admin key with only accounts.read, accounts.usage.read and
// dashboard.read.
func Sub2APIConnector(getenv func(string) string) (Connector, bool) {
	c := Connector{
		Slug: "sub2api", Name: "Sub2API", Category: "data", Header: "x-api-key", RunReadable: true,
		BaseURL:     strings.TrimSpace(getenv("MULTICA_SUB2API_URL")),
		Secret:      strings.TrimSpace(getenv("MULTICA_SUB2API_READ_KEY")),
		WorkspaceID: strings.ToLower(strings.TrimSpace(getenv("MULTICA_SUB2API_WORKSPACE_ID"))),
		Queries: []Query{
			{
				Name: "get_account_quota", Description: "Quota used per upstream account and window.",
				Freshness: sub2apiFreshness, Run: sub2apiAccountQuota, Points: sub2apiQuotaPoints,
				Fields: []Field{
					{Name: "account_id", Type: "number"}, {Name: "account_name", Type: "string"}, {Name: "platform", Type: "string"},
					{Name: "traffic_unavailable", Type: "boolean"},
					{Name: "window", Type: "string"}, {Name: "used_percent", Type: "number", Nullable: true},
					{Name: "resets_at", Type: "string", Nullable: true}, {Name: "observed_at", Type: "string", Nullable: true},
				},
			},
			{
				Name: "list_key_usage", Description: "Requests and tokens per API key and day (ICT) over the last 7 days, for the 200 busiest keys of each day.",
				Freshness: sub2apiFreshness, Run: sub2apiKeyUsage, Points: sub2apiKeyPoints,
				Fields: []Field{
					{Name: "date", Type: "string"}, {Name: "key_id", Type: "number"}, {Name: "key_name", Type: "string"},
					{Name: "requests", Type: "number"}, {Name: "tokens", Type: "number"},
				},
			},
		},
	}
	return c, c.BaseURL != "" && c.Secret != "" && c.WorkspaceID != ""
}

const (
	sub2apiFreshness = time.Hour
	sub2apiPageSize  = 100
	sub2apiMaxPages  = 10
)

type sub2apiAccount struct {
	LastUsedAt             json.RawMessage `json:"last_used_at"`
	SessionWindowEnd       *time.Time      `json:"session_window_end"`
	Status                 *string         `json:"status"`
	Schedulable            *bool           `json:"schedulable"`
	RateLimitResetAt       *time.Time      `json:"rate_limit_reset_at"`
	TempUnschedulableUntil *time.Time      `json:"temp_unschedulable_until"`
	OverloadUntil          *time.Time      `json:"overload_until"`
	ID                     int64           `json:"id"`
	Name                   string          `json:"name"`
	Platform               string          `json:"platform"`
	Type                   string          `json:"type"`
	Extra                  map[string]any  `json:"extra"`
}

type sub2apiWindow struct {
	Utilization        *float64   `json:"utilization"`
	UtilizationUnknown bool       `json:"utilization_unknown"`
	Unknown            bool       `json:"unknown"`
	ResetsAt           *time.Time `json:"resets_at"`
}

// sub2apiAccountQuota only reads what Sub2API has already stored. Its default
// account usage read can probe the provider, so it asks for source=passive.
func sub2apiAccountQuota(ctx context.Context, get Get, now time.Time) ([]Row, error) {
	return sub2apiQuotaRows(ctx, get, now, false)
}

func sub2apiBurnQuota(ctx context.Context, get Get, now time.Time) ([]Row, error) {
	return sub2apiQuotaRows(ctx, get, now, true)
}

func sub2apiQuotaRows(ctx context.Context, get Get, now time.Time, forBurn bool) ([]Row, error) {
	rows := []Row{}
	add := func(a sub2apiAccount, window string, w *sub2apiWindow, observed *time.Time, failed, passive bool) {
		row := quotaRow(a, window, w, observed, now)
		if forBurn {
			describeBurnWindow(row, a, w, observed, now, failed, passive)
		}
		rows = append(rows, row)
	}
	for page := 1; ; page++ {
		var list struct {
			Data struct {
				Items []sub2apiAccount `json:"items"`
				Total int              `json:"total"`
			} `json:"data"`
		}
		if err := get(ctx, "/api/v1/admin/accounts", url.Values{"page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(sub2apiPageSize)}}, &list); err != nil {
			return nil, err
		}
		for _, a := range list.Data.Items {
			switch {
			case a.Platform == "openai":
				used, known := a.Extra["codex_7d_used_percent"].(float64)
				w := sub2apiWindow{ResetsAt: sub2apiTime(a.Extra["codex_7d_reset_at"])}
				if known {
					w.Utilization = &used
				}
				add(a, "7d", &w, sub2apiTime(a.Extra["codex_usage_updated_at"]), false, false)
			case a.Platform == "anthropic" && (a.Type == "oauth" || a.Type == "setup-token"):
				var usage struct {
					Data struct {
						Source    string         `json:"source"`
						UpdatedAt *time.Time     `json:"updated_at"`
						FiveHour  *sub2apiWindow `json:"five_hour"`
						SevenDay  *sub2apiWindow `json:"seven_day"`
					} `json:"data"`
				}
				// One unreadable account is no data for it, not for all.
				err := get(ctx, fmt.Sprintf("/api/v1/admin/accounts/%d/usage", a.ID), url.Values{"source": {"passive"}}, &usage)
				if err != nil {
					// Out of time is a failed read, not a reading of no data.
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					usage.Data.UpdatedAt, usage.Data.FiveHour, usage.Data.SevenDay = nil, nil, nil
				}
				// A fresh, known response without a reset means no open 5h
				// window. Missing or unknown responses remain missing data.
				w := usage.Data.FiveHour
				fresh := usage.Data.UpdatedAt != nil && now.Sub(*usage.Data.UpdatedAt) <= sub2apiFreshness
				if forBurn || !fresh || w == nil || w.ResetsAt != nil || w.Unknown || w.UtilizationUnknown {
					add(a, "5h", w, usage.Data.UpdatedAt, err != nil, usage.Data.Source == "passive")
				}
				add(a, "7d", usage.Data.SevenDay, usage.Data.UpdatedAt, err != nil, usage.Data.Source == "passive")
			default:
				add(a, "7d", nil, nil, false, false)
			}
		}
		if page*sub2apiPageSize >= list.Data.Total {
			return rows, nil
		}
		if page == sub2apiMaxPages {
			// A partial pool would read as the whole one.
			return nil, fmt.Errorf("sub2api: more than %d accounts", sub2apiMaxPages*sub2apiPageSize)
		}
	}
}

// describeBurnWindow retains why a passive sample was rejected for the governor.
// A stale observation of an open window is still missing data. An expired
// reset can only close that window when no known traffic followed the reset.
func describeBurnWindow(row Row, a sub2apiAccount, w *sub2apiWindow, observed *time.Time, now time.Time, failed, passive bool) {
	var lastUsed *time.Time
	activityKnown := json.Unmarshal(a.LastUsedAt, &lastUsed) == nil
	row["last_used_at"] = nil
	if lastUsed != nil {
		row["last_used_at"] = lastUsed.UTC().Format(time.RFC3339)
	}
	window := row["window"].(string)
	var reset *time.Time
	if w != nil {
		reset = w.ResetsAt
	}
	if reset == nil && window == "5h" {
		reset = a.SessionWindowEnd
		if reset != nil {
			row["resets_at"] = reset.UTC().Format(time.RFC3339)
		}
	}
	// The upstream can record a sample while this query is in flight.
	fresh := observed != nil && now.Sub(*observed) <= sub2apiFreshness
	cutoff := now.Add(-7 * 24 * time.Hour)
	if window == "5h" {
		cutoff = now.Add(-5 * time.Hour)
	}
	used, hasReading := row["used_percent"].(float64)
	reason := ""
	switch {
	case failed:
		reason = "read_failed"
	case fresh && reset != nil && reset.After(now) && hasReading && (window != "5h" || used != 0):
	// Sub2API's passive handler computes a known closed 5h window at
	// response time. updated_at dates the last upstream quota sample.
	case window == "5h" && (fresh || passive) && reset == nil && w != nil && w.Utilization != nil &&
		*w.Utilization == 0 && !w.Unknown && !w.UtilizationUnknown:
		reason = "no_active_window"
	case reset != nil && !reset.After(now) && activityKnown &&
		(lastUsed == nil || !lastUsed.After(*reset)) && (observed == nil || !observed.After(*reset)):
		reason = "expired_window"
	case reset == nil && activityKnown && (lastUsed == nil || !lastUsed.After(cutoff)) &&
		(observed == nil || !observed.After(cutoff)) &&
		(w == nil || w.Utilization == nil || *w.Utilization == 0):
		reason = "idle_account"
	case observed != nil && !fresh:
		reason = "stale_read"
	default:
		reason = "unknown_reading"
	}
	if reason != "" {
		row["used_percent"] = nil
	}
	row["rejection_reason"] = reason
}

// Only explicit account state exempts missing readings. Omitted fields do not.
func (a sub2apiAccount) trafficUnavailable(now time.Time) bool {
	if a.Status != nil && *a.Status != "active" || a.Schedulable != nil && !*a.Schedulable {
		return true
	}
	for _, until := range []*time.Time{a.RateLimitResetAt, a.TempUnschedulableUntil, a.OverloadUntil} {
		if until != nil && until.After(now) {
			return true
		}
	}
	return false
}

func sub2apiTime(v any) *time.Time {
	s, _ := v.(string)
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil
	}
	return &t
}

// quotaRow reports used_percent only for a reading that is recent and whose
// window has not reset since. A 5h window without a reset time is no window:
// Sub2API reports it as 0%.
func quotaRow(a sub2apiAccount, window string, w *sub2apiWindow, observed *time.Time, now time.Time) Row {
	row := Row{"account_id": a.ID, "account_name": a.Name, "platform": a.Platform, "window": window,
		"used_percent": nil, "resets_at": nil, "observed_at": nil,
		"traffic_unavailable": a.trafficUnavailable(now)}
	if observed != nil {
		row["observed_at"] = observed.UTC().Format(time.RFC3339)
	}
	if w == nil {
		return row
	}
	if w.ResetsAt != nil {
		row["resets_at"] = w.ResetsAt.UTC().Format(time.RFC3339)
	}
	fresh := observed != nil && now.Sub(*observed) <= sub2apiFreshness && (w.ResetsAt == nil && window != "5h" || w.ResetsAt != nil && w.ResetsAt.After(now))
	if fresh && w.Utilization != nil && !w.Unknown && !w.UtilizationUnknown {
		row["used_percent"] = *w.Utilization
	}
	return row
}

// sub2apiKeyUsage asks for one ICT day at a time and dates the rows itself: the
// date labels Sub2API returns follow its database's time zone, not the
// requested one.
func sub2apiKeyUsage(ctx context.Context, get Get, now time.Time) ([]Row, error) {
	rows := []Row{}
	for ago := 6; ago >= 0; ago-- {
		date := now.In(ictZone).AddDate(0, 0, -ago).Format(time.DateOnly)
		var out struct {
			Data struct {
				Trend []struct {
					APIKeyID int64  `json:"api_key_id"`
					KeyName  string `json:"key_name"`
					Requests int64  `json:"requests"`
					Tokens   int64  `json:"tokens"`
				} `json:"trend"`
			} `json:"data"`
		}
		err := get(ctx, "/api/v1/admin/dashboard/api-keys-trend", url.Values{
			"start_date": {date}, "end_date": {date},
			"granularity": {"day"}, "limit": {"200"}, "timezone": {"Asia/Ho_Chi_Minh"},
		}, &out)
		if err != nil {
			return nil, err
		}
		// One ICT day can come back under two labels.
		byKey := map[int64]Row{}
		for _, p := range out.Data.Trend {
			if row, ok := byKey[p.APIKeyID]; ok {
				row["requests"] = row["requests"].(int64) + p.Requests
				row["tokens"] = row["tokens"].(int64) + p.Tokens
				continue
			}
			row := Row{"date": date, "key_id": p.APIKeyID, "key_name": p.KeyName, "requests": p.Requests, "tokens": p.Tokens}
			byKey[p.APIKeyID] = row
			rows = append(rows, row)
		}
	}
	return rows, nil
}

// Stored points carry numeric ids only: owners and admins read them.
func sub2apiQuotaPoints(row Row, now time.Time) []Point {
	window := row["window"].(string)
	quota := Point{
		Metric: "sub2api_quota_used_percent_" + window, ScopeType: "sub2api_account",
		ScopeID: strconv.FormatInt(row["account_id"].(int64), 10), Day: now.In(ictZone),
	}
	pace := quota
	pace.Metric = "sub2api_quota_pace_" + window
	percent, available := row["used_percent"].(float64)
	if !available {
		return []Point{quota, pace}
	}
	quota.Value = &percent
	reset := sub2apiTime(row["resets_at"])
	span := 168 * time.Hour
	if window == "5h" {
		span = 5 * time.Hour
	}
	if reset != nil {
		remaining := reset.Sub(now)
		if remaining >= 0 && remaining < span {
			ratio := percent * float64(span) / (100 * float64(span-remaining))
			pace.Value = &ratio
		}
	}
	return []Point{quota, pace}
}

func sub2apiKeyPoints(row Row, _ time.Time) []Point {
	day, err := time.Parse(time.DateOnly, row["date"].(string))
	if err != nil {
		return nil
	}
	id := strconv.FormatInt(row["key_id"].(int64), 10)
	requests, tokens := float64(row["requests"].(int64)), float64(row["tokens"].(int64))
	return []Point{
		{Metric: "sub2api_key_requests", ScopeType: "sub2api_key", ScopeID: id, Day: day, Value: &requests},
		{Metric: "sub2api_key_tokens", ScopeType: "sub2api_key", ScopeID: id, Day: day, Value: &tokens},
	}
}
