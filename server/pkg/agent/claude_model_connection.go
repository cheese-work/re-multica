package agent

import (
	"context"
	"os"
	"strings"
)

// ManagedClaudeConnection is specific to one process owner and claim. The
// token is installed at exec time, after generic environment setup and logs.
type ManagedClaudeConnection struct {
	ConfigDir string
	Endpoint  string
	Token     string
	KeepAlive func(context.Context, <-chan struct{})
}

func (c *ManagedClaudeConnection) environment(daemon map[string]string) []string {
	var inherited []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "PATH", "HOME", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "USER", "LOGNAME":
			inherited = append(inherited, entry)
		}
	}
	allowed := make(map[string]string)
	for name, value := range daemon {
		switch name {
		case "PATH", "TMPDIR", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM", "SSH_AUTH_SOCK",
			"MULTICA_TOKEN", "MULTICA_SERVER_URL", "MULTICA_WORKSPACE_ID", "MULTICA_WORKSPACE_SLUG",
			"MULTICA_CLI_PATH", "MULTICA_GH_PATH", "MULTICA_TASK_ID", "MULTICA_ISSUE_ID",
			"MULTICA_AGENT_ID", "MULTICA_RUNTIME_ID", "MULTICA_TASK_ENV_FILE",
			"MULTICA_TASK_WORKSPACES_ROOT", "MULTICA_DAEMON_RPC", "MULTICA_TASK_WORK_DIR",
			"MULTICA_TASK_CONFIG_ROOT", "MULTICA_AGENT_NAME", "MULTICA_DAEMON_PORT", "MULTICA_TASK_SLOT",
			"MULTICA_GH_AUTH_MODE", "MULTICA_GH_AUTH", "MULTICA_CA_BUNDLE",
			"MULTICA_QUICK_CREATE_DEFAULT_ASSIGNEE_TYPE", "MULTICA_QUICK_CREATE_DEFAULT_ASSIGNEE_ID",
			"MULTICA_TOOL_OUTPUT_DIR", "MULTICA_TASK_TOOL_OUTPUT_DIR":
			allowed[name] = value
		}
	}
	allowed["CLAUDE_CONFIG_DIR"] = c.ConfigDir
	allowed["ANTHROPIC_BASE_URL"] = c.Endpoint
	allowed["ANTHROPIC_AUTH_TOKEN"] = c.Token
	allowed["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] = "1"
	allowed["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] = "1"
	allowed["DISABLE_AUTOUPDATER"] = "1"
	allowed[claudeSessionStateEnv] = "1"
	return mergeEnv(inherited, allowed)
}
