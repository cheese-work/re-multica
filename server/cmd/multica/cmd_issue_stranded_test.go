package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/spf13/cobra"
)

// RC-312: `issue stranded` sends its filters to the read-only report and
// prints the rows as JSON for a scheduler or digest.
func TestRunIssueStrandedSendsFilters(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/issues/stranded" {
			http.NotFound(w, r)
			return
		}
		gotQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{"issues": []map[string]any{
			{"id": "1", "identifier": "MUL-1", "status": "blocked", "idle_since": "2026-12-22T00:00:00Z", "title": "parked"},
		}})
	}))
	defer srv.Close()
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_WORKSPACE_ID", "ws-1")
	t.Setenv("MULTICA_TOKEN", "test-token")

	cmd := &cobra.Command{Use: "stranded"}
	cmd.Flags().String("idle", "", "")
	cmd.Flags().StringSlice("status", nil, "")
	cmd.Flags().String("output", "table", "")
	_ = cmd.Flags().Set("idle", "24h")
	_ = cmd.Flags().Set("status", "blocked,merged")
	_ = cmd.Flags().Set("output", "json")

	outR, outW, _ := os.Pipe()
	oldOut := os.Stdout
	os.Stdout = outW
	err := runIssueStranded(cmd, nil)
	_ = outW.Close()
	os.Stdout = oldOut
	stdout, _ := io.ReadAll(outR)
	if err != nil {
		t.Fatalf("runIssueStranded: %v", err)
	}
	if gotQuery != "idle=24h&status=blocked%2Cmerged" {
		t.Fatalf("query = %q", gotQuery)
	}
	var rows []map[string]any
	if err := json.Unmarshal(stdout, &rows); err != nil || len(rows) != 1 || rows[0]["identifier"] != "MUL-1" {
		t.Fatalf("stdout = %s (err %v)", stdout, err)
	}
}
