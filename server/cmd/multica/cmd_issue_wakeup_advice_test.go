package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLongWakeupTimerAdvice(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		body map[string]any
		want bool
	}{
		{"long", map[string]any{"kind": "at", "after_seconds": int64(7201)}, true},
		{"boundary", map[string]any{"kind": "at", "after_seconds": int64(7200)}, false},
		{"absolute", map[string]any{"kind": "at", "at": now.Add(24 * time.Hour).Format(time.RFC3339)}, true},
		{"every", map[string]any{"kind": "every", "interval_seconds": int64(10800)}, true},
		{"event expiry", map[string]any{"kind": "event", "expires_in_seconds": int64(86400)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := wakeupTimerAdvice(tc.body, now)
			if (got != "") != tc.want {
				t.Fatalf("advice=%q, want warning=%v", got, tc.want)
			}
			if tc.want {
				for _, flag := range []string{"--until-pr", "--until-deployed", "--until-issue"} {
					if !strings.Contains(got, flag) {
						t.Errorf("missing %s", flag)
					}
				}
			}
		})
	}
}

func TestLongTimerAdviceOnCLIPath(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "wake", "kind": "at"})
	}))
	defer server.Close()
	t.Setenv("MULTICA_SERVER_URL", server.URL)
	t.Setenv("MULTICA_WORKSPACE_ID", "ws-1")
	t.Setenv("MULTICA_TOKEN", "test-token")
	cmd := newIssueWakeupCommand()
	var warnings bytes.Buffer
	cmd.SetErr(&warnings)
	cmd.SetArgs([]string{"create", "a57c0511-1ebc-471d-a314-438ca16cc75d", "--kind", "at", "--after", "24h", "--instruction", "check PR"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warnings.String(), "--until-pr") || got["after_seconds"] != float64(86400) {
		t.Fatalf("warnings=%q request=%v", warnings.String(), got)
	}
}
