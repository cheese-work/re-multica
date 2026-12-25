package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/runtimes/rt-1/models" {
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
			warnUnservableModel(cmd, cli.NewAPIClient(srv.URL, "ws-1", "token"), map[string]any{
				"model": tt.model, "runtime_id": "rt-1", "custom_args": tt.args,
			})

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
