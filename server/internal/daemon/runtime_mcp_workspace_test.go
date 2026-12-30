package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func effectiveServerNames(t *testing.T, provider, config string) map[string]any {
	t.Helper()

	merged, err := mergeRuntimeAndAgentMcpConfig(provider, "", json.RawMessage(config), nil)
	if err != nil {
		t.Fatalf("mergeRuntimeAndAgentMcpConfig: %v", err)
	}
	if len(merged) == 0 {
		return nil
	}
	var doc struct {
		McpServers map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(merged, &doc); err != nil {
		t.Fatalf("unmarshal merged document %s: %v", merged, err)
	}
	return doc.McpServers
}

func writeOpencodeRuntimeConfig(t *testing.T, servers string) {
	t.Helper()

	home := t.TempDir()
	redirectTestHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create opencode config dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "opencode.json"), []byte(`{"mcp":`+servers+`}`), 0o600); err != nil {
		t.Fatalf("write opencode config: %v", err)
	}
}

func TestOpenCodeUsesWorkspaceMcpConfig(t *testing.T) {
	writeOpencodeRuntimeConfig(t, `{"runtime-local":{"command":"runtime-server"}}`)

	servers := effectiveServerNames(t, "opencode",
		`{"mcpServers":{"shared":{"url":"https://shared.example"}}}`)

	// OpenCode loads its native config separately.
	if len(servers) != 1 || servers["shared"] == nil {
		t.Fatalf("managed servers = %v, want shared", servers)
	}
}

func TestOpenCodeWithNoBindingsUsesNativeMcpConfig(t *testing.T) {
	writeOpencodeRuntimeConfig(t, `{"runtime-local":{"command":"runtime-server"}}`)

	if servers := effectiveServerNames(t, "opencode", ""); len(servers) != 0 {
		t.Fatalf("managed servers = %v, want the native path", servers)
	}
}
