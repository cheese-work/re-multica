package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRuntimeDaemonConcurrency(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MULTICA_TASK_ID", "")
	t.Setenv("MULTICA_WORKSPACE_ID", "22222222-2222-2222-2222-222222222222")
	t.Setenv("MULTICA_TOKEN", "test-token")

	var patched map[string]any
	supported := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/api/runtimes/rt-1" {
			http.NotFound(w, r)
			return
		}
		patched = nil
		_ = json.NewDecoder(r.Body).Decode(&patched)
		resp := map[string]any{"id": "rt-1"}
		if supported {
			resp["daemon_slots"] = map[string]any{"max": 10, "active": 2, "pending_max": 24}
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	t.Setenv("MULTICA_SERVER_URL", srv.URL)

	run := func(args ...string) error {
		rootCmd.SetArgs(append([]string{"runtime", "daemon-concurrency"}, args...))
		return rootCmd.Execute()
	}

	if err := run("rt-1", "24"); err != nil {
		t.Fatal(err)
	}
	if len(patched) != 1 || patched["daemon_max_concurrent_tasks"] != float64(24) {
		t.Fatalf("PATCH body = %v, want only daemon_max_concurrent_tasks 24", patched)
	}

	for _, arg := range []string{"0", "101", "none", "many"} {
		patched = nil
		if err := run("rt-1", arg); err == nil {
			t.Fatalf("daemon-concurrency %s succeeded, want a validation error", arg)
		}
		if patched != nil {
			t.Fatalf("daemon-concurrency %s reached the server: %v", arg, patched)
		}
	}

	// An older server ignores the unknown field; that must not read as success.
	supported = false
	if err := run("rt-1", "24"); err == nil {
		t.Fatal("succeeded against a server that did not accept the change")
	}
}
