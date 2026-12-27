package taskfailure

import "testing"

func TestHermesManagedMcpUnavailable(t *testing.T) {
	raw := "hermes could not load managed MCP server(s) multica_apps: the connection or tool discovery failed. The run stopped instead of continuing without their tools"
	for _, legacy := range []string{"", "agent_error", "agent_error.unknown"} {
		if got := NormalizeDaemonReason(legacy, raw); got != Reason("managed_mcp_unavailable") {
			t.Errorf("legacy %q: got %q", legacy, got)
		}
	}
	if got := Classify(raw); got != Reason("managed_mcp_unavailable") {
		t.Fatalf("Classify = %q", got)
	}
	for _, control := range []string{"Failed to connect to MCP server 'custom': refused", "MCP event loop is not running", "hermes completed"} {
		if Classify(control) == Reason("managed_mcp_unavailable") {
			t.Errorf("matched unrelated error %q", control)
		}
	}
}
