package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGitHubRateLimitCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/github/rate-limit" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprint(w, `{"configured":true,"installations":[{"account_login":"fixture","quota":{"remaining":550,"limit":6000,"floor":600,"throttled":true}}],"callers":[{"class":"GET pulls","network":7}]}`)
	}))
	defer srv.Close()
	setCLITestServerEnv(t, srv.URL)

	cmd, _, err := rootCmd.Find([]string{"github", "rate-limit"})
	if err != nil || cmd.Name() != "rate-limit" {
		t.Fatalf("multica github rate-limit is unavailable: %v", err)
	}
	cmd.SetContext(t.Context())
	output, err := captureStdout(t, func() error { return cmd.RunE(cmd, nil) })
	if err != nil || !strings.Contains(output, "550/6000") || !strings.Contains(output, "GET pulls") {
		t.Fatalf("output = %q, error = %v", output, err)
	}
	if err := cmd.Flags().Set("output", "json"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Flags().Set("output", "table") })
	output, err = captureStdout(t, func() error { return cmd.RunE(cmd, nil) })
	var report githubRateLimitResponse
	if err != nil || json.Unmarshal([]byte(output), &report) != nil ||
		len(report.Installations) != 1 || report.Installations[0].Quota == nil || report.Installations[0].Quota.Remaining != 550 ||
		len(report.Callers) != 1 || report.Callers[0].Network != 7 {
		t.Fatalf("JSON output = %q, error = %v", output, err)
	}
}
