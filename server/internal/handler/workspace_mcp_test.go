package handler

import (
	"encoding/json"
	"strings"
	"testing"
)

// decodeServers pulls the `mcpServers` map out of a resolved document so
// assertions can compare server sets without depending on key order.
func decodeServers(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	if len(raw) == 0 {
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal resolved document %s: %v", raw, err)
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	return servers
}

func serverNames(servers map[string]any) []string {
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	return names
}

func TestValidateWorkspaceMcpServerEntry(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{name: "stdio entry", raw: `{"command":"npx","args":["-y","server"]}`},
		{name: "http entry", raw: `{"type":"http","url":"https://mcp.example"}`},
		{name: "empty object", raw: `{}`, wantErr: true},
		{name: "array", raw: `[]`, wantErr: true},
		{name: "string", raw: `"nope"`, wantErr: true},
		{name: "null", raw: `null`, wantErr: true},
		{name: "empty input", raw: ``, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateWorkspaceMcpServerEntry(json.RawMessage(tc.raw))
			if tc.wantErr && err == nil {
				t.Fatalf("validateWorkspaceMcpServerEntry(%s): expected an error", tc.raw)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("validateWorkspaceMcpServerEntry(%s): unexpected error: %v", tc.raw, err)
			}
		})
	}
}

// Validation errors are surfaced to the caller verbatim, and a server entry is
// exactly where a token sits — so the message must never quote input.
func TestValidateWorkspaceMcpServerEntry_ErrorNeverEchoesInput(t *testing.T) {
	secret := `{"headers":{"Authorization":"Bearer sk-live-should-not-leak"` // deliberately truncated

	err := validateWorkspaceMcpServerEntry(json.RawMessage(secret))
	if err == nil {
		t.Fatal("expected an error for a truncated entry")
	}
	if strings.Contains(err.Error(), "sk-live-should-not-leak") {
		t.Fatalf("validation error leaked input: %q", err.Error())
	}
}

func TestValidateWorkspaceMcpServerName(t *testing.T) {
	for _, name := range []string{"linear", "local-tool", "my_server", "abc123"} {
		if err := validateWorkspaceMcpServerName(name); err != nil {
			t.Errorf("validateWorkspaceMcpServerName(%q): unexpected error: %v", name, err)
		}
	}
	// The name is what a runtime mounts the server under, so keep it to the
	// same character set the agent settings dialog enforces.
	for _, name := range []string{"", "has space", "dot.name", "slash/name", "emoji🎉"} {
		if err := validateWorkspaceMcpServerName(name); err == nil {
			t.Errorf("validateWorkspaceMcpServerName(%q): expected an error", name)
		}
	}
}

// mcpTransportOf feeds the client's "can the guided form edit this?" guard, so
// it must never launder an unknown protocol into a known one. Reporting
// {"type":"websocket","url":"wss://…"} as http would let the settings form
// open and rewrite the entry to type:"http" on save — the exact failure the
// front-end guard exists to prevent.
func TestMcpTransportOf(t *testing.T) {
	tests := []struct {
		name  string
		entry string
		want  string
	}{
		{name: "explicit stdio", entry: `{"type":"stdio","command":"x"}`, want: "stdio"},
		{name: "explicit local", entry: `{"type":"local","command":"x"}`, want: "stdio"},
		{name: "explicit http", entry: `{"type":"http","url":"https://x"}`, want: "http"},
		{name: "explicit streamable-http", entry: `{"type":"streamable-http","url":"https://x"}`, want: "http"},
		{name: "explicit sse", entry: `{"type":"sse","url":"https://x"}`, want: "sse"},
		// The regression: an unknown type with a url must NOT become http.
		{name: "unknown type with url", entry: `{"type":"websocket","url":"wss://x"}`, want: "websocket"},
		{name: "unknown type with command", entry: `{"type":"grpc","command":"x"}`, want: "grpc"},
		{name: "unknown type is normalized to lower case", entry: `{"type":"WebSocket","url":"wss://x"}`, want: "websocket"},
		// Inference only when nothing was declared — that is lossless, because
		// the form writes the same shape back.
		{name: "inferred stdio", entry: `{"command":"x"}`, want: "stdio"},
		{name: "inferred http", entry: `{"url":"https://x"}`, want: "http"},
		{name: "nothing to go on", entry: `{}`, want: "unknown"},
		{name: "malformed", entry: `not json`, want: "unknown"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := mcpTransportOf(json.RawMessage(tc.entry)); got != tc.want {
				t.Fatalf("mcpTransportOf(%s) = %q, want %q", tc.entry, got, tc.want)
			}
		})
	}
}
