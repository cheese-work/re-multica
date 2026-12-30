package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

const proposeTestAgent = "6f1c3a52-6a42-4c8e-9a7e-0d2f4b8c1e11"

// runProposeUpdate runs `agent propose-update` inside a task context and
// returns the request body the server received.
func runProposeUpdate(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	t.Chdir(t.TempDir())
	var body, header string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		header = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization") + " " + r.Header.Get("X-Agent-ID") + " " + r.Header.Get("X-Task-ID")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"p1","status":"pending","source_kind":"comment","source_id":"c1"}`))
	}))
	t.Cleanup(srv.Close)
	setCLITestServerEnv(t, srv.URL)
	t.Setenv("MULTICA_TOKEN", "mat_task_token_123")
	t.Setenv("MULTICA_AGENT_ID", "agent-1")
	t.Setenv("MULTICA_TASK_ID", "task-1")

	cmd := &cobra.Command{Use: "propose-update"}
	addAgentProposeUpdateFlags(cmd)
	if err := cmd.ParseFlags(args); err != nil {
		t.Fatalf("parse flags: %v", err)
	}
	out, err := captureStdout(t, func() error { return runAgentProposeUpdate(cmd, []string{proposeTestAgent}) })
	if err == nil && !strings.Contains(out, `"status": "pending"`) {
		t.Fatalf("output = %s", out)
	}
	return body, header, err
}

// Omitted flags keep values; "" and '[]' are explicit clears.
func TestAgentProposeUpdateSendsOnlyChangedFlags(t *testing.T) {
	body, header, err := runProposeUpdate(t, "--runtime-id", "rt-2", "--model", "claude-sonnet-5-5",
		"--thinking-level", "", "--service-tier=", "--custom-args", "[]", "--reason", "Codex quota exhausted")
	if err != nil {
		t.Fatalf("propose-update: %v", err)
	}
	if want := `{"runtime_id":"rt-2","model":"claude-sonnet-5-5","thinking_level":"","service_tier":"","custom_args":[],"reason":"Codex quota exhausted"}`; body != want {
		t.Fatalf("body = %s\nwant %s", body, want)
	}
	if want := "POST /api/agents/" + proposeTestAgent + "/config-proposals Bearer mat_task_token_123 agent-1 task-1"; header != want {
		t.Fatalf("request = %s, want %s", header, want)
	}

	body, _, err = runProposeUpdate(t, "--model", "gpt-5.4", "--reason", "cheaper", "--request-key", "k1")
	if err != nil {
		t.Fatalf("propose-update: %v", err)
	}
	if want := `{"model":"gpt-5.4","reason":"cheaper","request_key":"k1"}`; body != want {
		t.Fatalf("body = %s, want %s", body, want)
	}
}

func TestAgentProposeUpdateRefusesMalformedCustomArgs(t *testing.T) {
	for _, value := range []string{"", "null", "--search", `{"a":1}`} {
		body, _, err := runProposeUpdate(t, "--custom-args", value, "--reason", "r")
		if err == nil || body != "" {
			t.Fatalf("--custom-args %q: err = %v, sent %q", value, err, body)
		}
	}
}

func TestAgentProposeUpdateSendsProfile(t *testing.T) {
	body, _, err := runProposeUpdate(t, "--description", "Onboarding", "--conversation-starters", "[]", "--reason", "New role")
	if err != nil {
		t.Fatal(err)
	}
	want := `{"operation":"agent.profile.update.v1","description":"Onboarding","conversation_starters":[],"reason":"New role"}`
	if body != want {
		t.Fatalf("body = %s, want %s", body, want)
	}
}
