package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestIssueExperienceCardReadsAndWrites(t *testing.T) {
	const card = `{"kind":"approach","result":"works"}`
	const token = "mat_test-experience-card"
	const path = "/api/issues/" + testIssueUUID + "/experience-card"
	requests := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path || r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unexpected path or auth", http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodPut {
			var received json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&received); err != nil || string(received) != card {
				http.Error(w, "unexpected card", http.StatusBadRequest)
				return
			}
		}
		requests <- r.Method
		_, _ = w.Write([]byte(card))
	}))
	defer server.Close()

	t.Setenv("MULTICA_SERVER_URL", server.URL)
	t.Setenv("MULTICA_WORKSPACE_ID", "ws-1")
	t.Setenv("MULTICA_TOKEN", token)

	file := filepath.Join(t.TempDir(), "card.json")
	if err := os.WriteFile(file, []byte(card), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodPut, http.MethodGet} {
		cmd := newIssueExperienceCardCmd()
		var stdout bytes.Buffer
		cmd.SetOut(&stdout)
		args := []string{testIssueUUID}
		if method == http.MethodPut {
			args = append(args, "--file", file)
		}
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if got := <-requests; got != method {
			t.Fatalf("got %s, want %s", got, method)
		}
		if !json.Valid(stdout.Bytes()) {
			t.Fatalf("expected JSON, got %s", &stdout)
		}
	}
}
