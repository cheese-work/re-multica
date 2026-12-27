package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDeploymentCLIReadAndWarning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/deployments" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"repo_owner":"acme","repo_name":"app","sha":"0123456789abcdef0123456789abcdef01234567","deployed_at":"2026-12-26T17:00:00Z","source":"server"},{"repo_owner":"acme","repo_name":"missing","sha":null,"deployed_at":null,"source":"unknown"}]`))
	}))
	defer server.Close()
	cmd := newRepoRegistryTestCmd(server.URL)
	cmd.SetContext(context.Background())
	cmd.Flags().Set("output", "table")
	var warnings bytes.Buffer
	cmd.SetErr(&warnings)
	deployment, _, err := rootCmd.Find([]string{"deployment"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := captureStdout(t, func() error { return deployment.RunE(cmd, nil) })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"acme/app", "0123456789abcdef0123456789abcdef01234567", "2026-12-26T17:00:00Z", "server", "unknown"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
	if !strings.Contains(warnings.String(), "no recorded live deployment") {
		t.Fatal("missing warning")
	}
}
