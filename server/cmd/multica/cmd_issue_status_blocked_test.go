package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/cli"
)

// RC-316: the server refuses an agent's move into blocked without a typed
// wait. The CLI must show the server's hint as written and exit non-zero, so
// the agent reads the fix instead of a generic validation line.
func TestRunIssueStatusBlockedShowsServerHint(t *testing.T) {
	const hint = "an agent can move an issue to blocked only with a typed wait: add a blocked_by edge, an --until-* wakeup, or a decision card first"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/issues/MUL-3":
			json.NewEncoder(w).Encode(map[string]any{"id": "issue-3", "identifier": "MUL-3", "status": "in_progress"})
		case r.Method == http.MethodPut && r.URL.Path == "/api/issues/issue-3":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			json.NewEncoder(w).Encode(map[string]string{"error": hint, "code": "blocked_without_typed_wait"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	setCLITestServerEnv(t, srv.URL)
	t.Setenv("MULTICA_TASK_CONFIG_ROOT", t.TempDir())
	t.Setenv("MULTICA_TOKEN", "mat_test-token")
	t.Setenv("LC_ALL", "en_US.UTF-8")

	err := runIssueStatus(newIssueStatusTestCmd(), []string{"MUL-3", "blocked"})
	if err == nil {
		t.Fatal("runIssueStatus succeeded, want the server's refusal")
	}
	if got, want := cli.FormatError(err, false), "Invalid request: "+hint; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
	if code := cli.ExitCodeFor(err); code != cli.ExitValidation {
		t.Fatalf("exit code = %d, want %d", code, cli.ExitValidation)
	}
}
