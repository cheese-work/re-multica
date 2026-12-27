package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIssuePullRequestsRecordPassTaskToken(t *testing.T) {
	const issue = "11111111-1111-4111-8111-111111111111"
	const pr = "22222222-2222-4222-8222-222222222222"
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	posted := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mat_task-fixture" {
			t.Error("task token not forwarded")
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/issues/"+issue {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": issue, "identifier": "MUL-1"})
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/issues/"+issue+"/pull-requests/"+pr+"/agent-review-pass" {
			t.Errorf("unexpected route: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		labels, ok := body["labels"].([]any)
		if body["head_sha"] != head || body["base_sha"] != base || !ok || len(labels) != 0 ||
			body["same_lab_clean_session_reason"] != "other lab unavailable" {
			t.Errorf("body = %+v", body)
		}
		posted = true
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "success", "posted": true})
	}))
	defer srv.Close()
	setCLITestServerEnv(t, srv.URL)
	t.Setenv("MULTICA_TOKEN", "mat_task-fixture")
	cmd, _, err := issuePullRequestsCmd.Find([]string{"record-pass"})
	if err != nil || cmd.Name() != "record-pass" {
		t.Fatalf("record-pass command missing: %v", err)
	}
	for name, value := range map[string]string{"head-sha": head, "base-sha": base, "same-lab-clean-session-reason": "other lab unavailable"} {
		if err := cmd.Flags().Set(name, value); err != nil {
			t.Fatal(err)
		}
	}
	_, err = captureStdout(t, func() error { return cmd.RunE(cmd, []string{issue, pr}) })
	if err != nil {
		t.Fatal(err)
	}
	if !posted {
		t.Fatal("PASS was not posted")
	}
}
