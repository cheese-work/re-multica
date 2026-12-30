package agent

import (
	"context"
	"os"
	"strconv"
	"strings"

	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/internal/modelconnection"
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
		case "LANG", "LC_ALL", "LC_CTYPE", "TERM", "NO_COLOR", "FORCE_COLOR", "CI",
			"PATH", "TMPDIR", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM",
			"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "SSH_AUTH_SOCK",
			"GH_CONFIG_DIR", ManagedGHAuthEnv, IsolateHostGHEnv, ManagedGHProxyEnv, ManagedGHRealBinEnv,
			ciguard.AppScopeOrgEnv,
			GHGuardDirEnv, "MULTICA_GH_GUARD_TITLES", "MULTICA_GH_GUARD_REPOS",
			"MULTICA_REAL_GH_PATH", "MULTICA_HOST_GH_CONFIG_DIR", "MULTICA_ISOLATED_GH_CONFIG_DIR",
			"MULTICA_TOKEN", "MULTICA_SERVER_URL", "MULTICA_WORKSPACE_ID", "MULTICA_WORKSPACE_SLUG",
			"MULTICA_CLI_PATH", "MULTICA_GH_PATH", "MULTICA_TASK_ID", "MULTICA_ISSUE_ID",
			"MULTICA_AGENT_ID", "MULTICA_RUNTIME_ID", "MULTICA_TASK_ENV_FILE",
			"MULTICA_TASK_WORKSPACES_ROOT", "MULTICA_DAEMON_RPC", "MULTICA_TASK_WORK_DIR",
			"MULTICA_TASK_CONFIG_ROOT", "MULTICA_AGENT_NAME", "MULTICA_DAEMON_PORT", "MULTICA_TASK_SLOT",
			"MULTICA_GH_AUTH_MODE", "MULTICA_GH_AUTH", "MULTICA_CA_BUNDLE",
			"MULTICA_QUICK_CREATE_DEFAULT_ASSIGNEE_TYPE", "MULTICA_QUICK_CREATE_DEFAULT_ASSIGNEE_ID",
			"MULTICA_AUTOPILOT_ID", "MULTICA_AUTOPILOT_RUN_ID",
			"MULTICA_QUICK_CREATE_TASK_ID", "MULTICA_QUICK_CREATE_ATTACHMENT_IDS",
			"MULTICA_TOOL_OUTPUT_DIR", "MULTICA_TASK_TOOL_OUTPUT_DIR", CommentLintScriptEnv:
			allowed[name] = value
		case "GH_TOKEN":
			if isManagedGHEnv(daemon) {
				allowed[name] = value
			}
		default:
			if strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
				allowed[name] = value
			}
		}
	}
	allowed["CLAUDE_CONFIG_DIR"] = c.ConfigDir
	allowed["ANTHROPIC_BASE_URL"] = c.Endpoint
	allowed["ANTHROPIC_AUTH_TOKEN"] = c.Token
	allowed["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = modelconnection.Sonnet
	allowed["ANTHROPIC_DEFAULT_SONNET_MODEL"] = modelconnection.Sonnet
	allowed["ANTHROPIC_DEFAULT_OPUS_MODEL"] = modelconnection.Opus
	allowed["CLAUDE_CODE_SUBAGENT_MODEL"] = modelconnection.Sonnet
	allowed["CLAUDE_CODE_MAX_OUTPUT_TOKENS"] = "32000"
	allowed["CLAUDE_CODE_DISABLE_1M_CONTEXT"] = "1"
	allowed["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] = "1"
	allowed["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] = "1"
	allowed["DISABLE_AUTOUPDATER"] = "1"
	allowed[claudeSessionStateEnv] = "1"
	return mergeEnv(inherited, allowed)
}

// ManagedClaudeCustomEnv keeps agent presentation settings out of the
// daemon-owned authentication, executable and Git configuration namespaces.
func ManagedClaudeCustomEnv(custom map[string]string) map[string]string {
	allowed := make(map[string]string)
	for name, value := range custom {
		switch name {
		case "LANG", "LC_ALL", "LC_CTYPE", "TERM", "NO_COLOR", "FORCE_COLOR", "CI":
			allowed[name] = value
		}
	}
	return allowed
}

// Managed Claude accepts only a bounded numeric turn limit from custom args.
// A value cannot be interpreted as another flag or a positional prompt.
func managedClaudeMaxTurns(args []string, fallback int) int {
	for i, arg := range args {
		value, inline := strings.CutPrefix(arg, "--max-turns=")
		if arg == "--max-turns" && i+1 < len(args) {
			value, inline = args[i+1], true
		}
		if inline {
			if n, err := strconv.ParseUint(value, 10, 31); err == nil && n > 0 {
				fallback = int(n)
			}
		}
	}
	return fallback
}

// Keep only the canonical numeric pair appended by the claim handler.
// Never pass through arbitrary custom arguments on a managed connection.
func managedClaudeCompaction(args []string) []string {
	if n := len(args); n >= 2 && args[n-2] == "--autocompact" {
		if limit, err := strconv.ParseUint(args[n-1], 10, 31); err == nil && limit > 0 {
			return []string{"--autocompact", strconv.FormatUint(limit, 10)}
		}
	}
	return nil
}
