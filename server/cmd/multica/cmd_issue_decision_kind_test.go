package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// `issue status --decision-kind` declares the kind of a move into a decision
// status, which the server's transition evidence gate requires (RC-343).
func TestRunIssueStatusSendsDecisionKind(t *testing.T) {
	for _, kind := range []string{"", "gate1_design"} {
		t.Run("kind="+kind, func(t *testing.T) {
			var sent map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/issues/MUL-1":
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "issue-1", "identifier": "MUL-1", "status": "in_progress"})
				case r.Method == http.MethodPut && r.URL.Path == "/api/issues/issue-1":
					_ = json.NewDecoder(r.Body).Decode(&sent)
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "issue-1", "identifier": "MUL-1", "status": "cheese_decision"})
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			setCLITestServerEnv(t, srv.URL)
			t.Setenv("MULTICA_TASK_CONFIG_ROOT", t.TempDir())
			t.Setenv("MULTICA_TOKEN", "mat_test-token")
			stderr := captureStderr(t)
			defer stderr.restore()

			cmd := newIssueStatusTestCmd()
			if kind != "" {
				if err := cmd.Flags().Set("decision-kind", kind); err != nil {
					t.Fatalf("set --decision-kind: %v", err)
				}
			}
			if err := runIssueStatus(cmd, []string{"MUL-1", "cheese_decision"}); err != nil {
				t.Fatalf("runIssueStatus: %v", err)
			}
			got, present := sent["decision_kind"]
			if kind == "" && present {
				t.Fatalf("decision_kind sent without the flag: %v", got)
			}
			if kind != "" && got != kind {
				t.Fatalf("decision_kind = %v, want %s", got, kind)
			}
		})
	}
}
