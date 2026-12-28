package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

func TestWarnUnservableModel(t *testing.T) {
	// A Hermes profile that defines one named provider.
	current := []map[string]string{{"id": "custom:alpha:model-a"}}
	old := []map[string]string{{"id": "custom:gone:model-a"}}

	tests := []struct {
		name  string
		model string
		args  []any
		// provider is the runtime's; "" means hermes. agent adds saved fields.
		provider string
		agent    map[string]any
		// polls answers "pending", then "running", before the list.
		polls bool
		// cached is what the server has stored; live is the daemon's answer.
		// A nil live list means the runtime is offline.
		cached, live []map[string]string
		want         string // "" means no warning
	}{
		{name: "unknown provider", model: "custom:beta:model-a", live: current, want: `no provider "custom:beta"`},
		{name: "good model", model: "custom:alpha:model-a", live: current},
		{name: "bare model name", model: "model-a", live: current},
		{name: "unlisted model", model: "custom:alpha:model-z", live: current, want: "not in the runtime's model list"},
		{name: "old list is rechecked", model: "custom:alpha:model-a", cached: old, live: current},
		{name: "missing list", model: "custom:beta:model-a", want: "Could not check"},
		{name: "empty list", model: "custom:beta:model-a", live: []map[string]string{}, want: "reported no models"},
		{name: "own profile", model: "model-a", args: []any{"--profile", "other"}, live: current, want: "its own CLI profile"},
		{name: "own HERMES_HOME", model: "custom:beta:model-a", live: current, agent: map[string]any{"has_custom_env": true, "has_custom_hermes_home": true}, want: "its own Hermes profile"},
		{name: "other variables only", model: "custom:beta:model-a", live: current, agent: map[string]any{"has_custom_env": true, "has_custom_hermes_home": false}, want: `no provider "custom:beta"`},
		{name: "older server with variables", model: "custom:beta:model-a", live: current, agent: map[string]any{"has_custom_env": true}, want: "its own Hermes profile"},
		{name: "claude alias", model: "opus[1m]", provider: "claude", live: []map[string]string{{"id": "claude-opus-5[1m]"}}},
		{name: "claude typo", model: "sonet", provider: "claude", live: []map[string]string{{"id": "claude-sonnet-5"}}, want: "not in the runtime's model list"},
		{name: "runtime without a list", model: "model-a", provider: "qwen", live: []map[string]string{}},
		{name: "daemon answers after polling", model: "custom:beta:model-a", live: current, polls: true, want: `no provider "custom:beta"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			polled := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/runtimes":
					provider := tt.provider
					if provider == "" {
						provider = "hermes"
					}
					json.NewEncoder(w).Encode([]map[string]any{{"id": "rt-1", "provider": provider}})
					return
				case "POST /api/runtimes/rt-1/models":
					if tt.polls {
						json.NewEncoder(w).Encode(map[string]any{"id": "req-1", "status": "pending"})
						return
					}
				case "GET /api/runtimes/rt-1/models/req-1":
					if polled++; polled == 1 {
						json.NewEncoder(w).Encode(map[string]any{"id": "req-1", "status": "running"})
						return
					}
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				models, cached := tt.live, false
				if tt.cached != nil && r.URL.Query().Get("force") != "true" {
					models, cached = tt.cached, true
				}
				if models == nil {
					http.Error(w, `{"error":"runtime is offline"}`, http.StatusServiceUnavailable)
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"status": "completed", "supported": true, "cached": cached, "models": models})
			}))
			defer srv.Close()

			cmd := &cobra.Command{}
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			saved := map[string]any{"model": tt.model, "runtime_id": "rt-1", "custom_args": tt.args}
			maps.Copy(saved, tt.agent)
			warnUnservableModel(cmd, cli.NewAPIClient(srv.URL, "ws-1", "token"), saved)
			if tt.polls && polled != 2 {
				t.Fatalf("polled %d times, want 2", polled)
			}

			got := stderr.String()
			if tt.want == "" && got != "" {
				t.Fatalf("want no warning, got %q", got)
			}
			if !strings.Contains(got, tt.want) {
				t.Fatalf("warning = %q, want it to contain %q", got, tt.want)
			}
		})
	}
}

// The check can take up to 100s, so the saved result must be printed before it.
func TestRunAgentUpdatePrintsResultBeforeModelWarning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "PUT /api/agents/agent-123":
			json.NewEncoder(w).Encode(map[string]any{"id": "agent-123", "name": "TestAgent", "model": "model-x", "runtime_id": "rt-1"})
		case "GET /api/runtimes":
			json.NewEncoder(w).Encode([]map[string]any{{"id": "rt-1", "provider": "hermes"}})
		default:
			json.NewEncoder(w).Encode(map[string]any{"status": "completed", "supported": true, "models": []map[string]string{{"id": "model-a"}}})
		}
	}))
	defer srv.Close()

	redirectTestHome(t, t.TempDir())
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_WORKSPACE_ID", "ws-1")
	t.Setenv("MULTICA_TOKEN", "test-token")
	t.Setenv("MULTICA_AGENT_ID", "")
	t.Setenv("MULTICA_TASK_ID", "")

	cmd := &cobra.Command{Use: "update"}
	cmd.Flags().String("model", "", "")
	cmd.Flags().String("output", "table", "")
	cmd.Flags().String("profile", "", "")
	if err := cmd.Flags().Set("model", "model-x"); err != nil {
		t.Fatal(err)
	}

	out, err := captureStdout(t, func() error {
		cmd.SetErr(os.Stdout) // one stream, so the order is observable
		return runAgentUpdate(cmd, []string{"agent-123"})
	})
	if err != nil {
		t.Fatalf("runAgentUpdate: %v", err)
	}
	saved, warned := strings.Index(out, "Agent updated:"), strings.Index(out, "Warning:")
	if saved < 0 || warned < saved {
		t.Fatalf("want the result, then the warning; got %q", out)
	}
}
