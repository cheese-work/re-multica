package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestQuestionRefusalsCLI(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	var listed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/issues/"+id {
			json.NewEncoder(w).Encode(map[string]any{"id": id})
			return
		}
		if r.URL.Path != "/api/issues/"+id+"/question-refusals" || r.URL.Query().Get("after") != id {
			t.Errorf("unexpected read %s", r.URL)
			http.NotFound(w, r)
			return
		}
		listed = true
		json.NewEncoder(w).Encode(map[string]any{"refusals": []any{map[string]any{"id": id, "question": map[string]any{"review_candidate": true}}}})
	}))
	defer srv.Close()
	setCLITestServerEnv(t, srv.URL)
	t.Setenv("MULTICA_TOKEN", "mat_test-token")
	cmd, _, err := issueQuestionCmd.Find([]string{"refusals"})
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Flags().Set("after", id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Flags().Set("after", "") })
	stdout, err := captureStdout(t, func() error { return cmd.RunE(cmd, []string{id}) })
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Refusals []struct {
			Question struct {
				Candidate bool `json:"review_candidate"`
			}
		}
	}
	if err = json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	if !listed || len(result.Refusals) != 1 || !result.Refusals[0].Question.Candidate {
		t.Fatalf("missing refusal: %s", stdout)
	}
}
