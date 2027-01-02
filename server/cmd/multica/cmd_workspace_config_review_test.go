package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkspaceConfigReviewTaskToken(t *testing.T) {
	const ws = "11111111-1111-4111-8111-111111111111"
	const proposal = "33333333-3333-4333-8333-333333333333"
	digest := strings.Repeat("a", 64)
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		if r.Header.Get("Authorization") != "Bearer mat_review-fixture" || r.URL.Path != "/api/workspaces/"+ws+"/confirmations/"+proposal+"/review" {
			t.Errorf("unexpected review request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["digest"] != digest || body["decision"] != "pass" {
				t.Errorf("unexpected verdict: %v (%v)", body, err)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"digest": digest})
	}))
	defer srv.Close()
	setCLITestServerEnv(t, srv.URL)
	t.Setenv("MULTICA_WORKSPACE_ID", ws)
	t.Setenv("MULTICA_TOKEN", "mat_review-fixture")
	cmd, _, err := workspaceCmd.Find([]string{"config-review"})
	if err != nil || cmd.Name() != "config-review" {
		t.Fatalf("review command unavailable: %v", err)
	}
	flags := cmd.Flags()
	t.Cleanup(func() {
		_ = flags.Set("digest", "")
		_ = flags.Set("decision", "")
	})
	if _, err := captureStdout(t, func() error { return cmd.RunE(cmd, []string{proposal}) }); err != nil {
		t.Fatal(err)
	}
	_ = flags.Set("digest", digest)
	_ = flags.Set("decision", "pass")
	if _, err := captureStdout(t, func() error { return cmd.RunE(cmd, []string{proposal}) }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(methods, ",") != "GET,POST" {
		t.Fatalf("unexpected requests: %v", methods)
	}
}
