package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDashboardSetSendsTheProgramAndReportsARefusal(t *testing.T) {
	const program = `root = Column([Number("x", "delivery.merged_prs")])`
	var sent map[string]string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/dashboard/page" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&sent)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"unknown query"}`))
	}))
	defer srv.Close()
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_WORKSPACE_ID", "test-workspace")
	t.Setenv("MULTICA_TOKEN", "mat_test-token")

	file := filepath.Join(t.TempDir(), "page.a2ui")
	if err := os.WriteFile(file, []byte(program), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := dashboardSetCmd.Flags().Set("file", file); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dashboardSetCmd.Flags().Set("file", "") })

	if err := runDashboardSet(dashboardSetCmd, nil); err != nil {
		t.Fatalf("set: %v", err)
	}
	if sent["source"] != program {
		t.Fatalf("sent %q", sent["source"])
	}

	status = http.StatusBadRequest
	if err := runDashboardSet(dashboardSetCmd, nil); err == nil || !strings.Contains(err.Error(), "unknown query") {
		t.Fatalf("refusal = %v", err)
	}
}
