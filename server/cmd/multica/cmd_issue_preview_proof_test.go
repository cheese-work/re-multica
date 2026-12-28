package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestIssuePreviewProofAddSendsTheSteps(t *testing.T) {
	var sent map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&sent)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "0199c1a0-0000-7000-8000-000000000001", "identifier": "MUL-1"})
	}))
	defer server.Close()
	t.Setenv("MULTICA_SERVER_URL", server.URL)
	t.Setenv("MULTICA_TOKEN", "test-token")
	t.Setenv("MULTICA_WORKSPACE_ID", "0199c1a0-0000-7000-8000-000000000002")
	steps := filepath.Join(t.TempDir(), "steps.json")
	if err := os.WriteFile(steps, []byte(`[{"action":"a","expected":"b","observed":"c","passed":false}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"pull-request": "https://github.com/acme/r/pull/7", "head-sha": "abc", "preview-url": "https://p.example.test",
		"steps-file": steps, "attachment-id": "one",
	} {
		if err := issuePreviewProofAddCmd.Flags().Set(name, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := runIssuePreviewProofAdd(issuePreviewProofAddCmd, []string{"MUL-1"}); err != nil {
		t.Fatalf("add: %v", err)
	}
	got, _ := sent["steps"].([]any)
	ids, _ := sent["attachment_ids"].([]any)
	if sent["head_sha"] != "abc" || len(got) != 1 || len(ids) != 1 {
		t.Fatalf("sent %v", sent)
	}
}
