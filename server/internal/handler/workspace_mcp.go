package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

// validateWorkspaceMcpServerEntry checks the shape of ONE server entry before
// it is stored. Deliberately shallow — shape only, never the contents, which
// are runtime-specific and carry secrets we do not want to inspect or echo
// back in an error.
func validateWorkspaceMcpServerEntry(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("config must be a JSON object")
	}
	var entry map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &entry); err != nil {
		// Never wrap: the underlying error can echo fragments of an entry that
		// routinely embeds API tokens.
		return errors.New("config must be a JSON object")
	}
	if len(entry) == 0 {
		return errors.New("config must not be empty")
	}
	return nil
}

// validateWorkspaceMcpServerName checks a server name. The name is what the
// runtime mounts the server under and what an agent's own config collides
// with, so it follows the same rule the agent settings dialog enforces.
func validateWorkspaceMcpServerName(name string) error {
	if name == "" {
		return errors.New("name is required")
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return errors.New("name may only contain letters, digits, hyphens, and underscores")
		}
	}
	return nil
}

// These inline runtime configs can supply MCP servers and plugins in addition
// to ordinary settings, so agent environment writes reserve the whole key.
func isMcpConfigEnv(key string) bool {
	switch strings.ToUpper(key) {
	case "OPENCODE_CONFIG_CONTENT", "DEVECO_CONFIG_CONTENT":
		return true
	default:
		return false
	}
}

func validateAgentMcpEnv(env map[string]string) error {
	for key := range env {
		if isMcpConfigEnv(key) {
			return errors.New("custom_env cannot set inline runtime configuration; " + workspaceMcpConfigRequired)
		}
	}
	return nil
}
