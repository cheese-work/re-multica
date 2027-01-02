package daemon

import "github.com/multica-ai/multica/server/internal/featureflags"

func (d *Daemon) switchReport() map[string]featureflags.State {
	return map[string]featureflags.State{
		"MULTICA_AGENT_PROPOSAL_MCP":         featureflags.BooleanState(d.cfg.AgentProposalMCP),
		"MULTICA_DAEMON_AUTO_UPDATE":         featureflags.BooleanState(d.cfg.AutoUpdateEnabled),
		"MULTICA_DAEMON_BLOCK_HOST_COMMANDS": featureflags.BooleanState(hostCommandsRestricted(d.agents())),
		"MULTICA_DAEMON_DISK_RESERVATION":    diskSwitchState(runDiskMode("MULTICA_DAEMON_DISK_RESERVATION")),
		"MULTICA_DAEMON_RUN_FOLDER_LIMIT":    diskSwitchState(runDiskMode("MULTICA_DAEMON_RUN_FOLDER_LIMIT")),
		"MULTICA_ENV_TAILSCALE":              featureflags.BooleanState(d.cfg.EnvTailscale),
		"MULTICA_GC_FINISHED_CHECKOUTS":      finishedCheckoutSwitchState(),
		"MULTICA_RESOURCE_METRICS":           featureflags.BooleanState(d.cfg.ResourceMetrics),
		"MULTICA_SANDBOX_REQUIRED":           featureflags.BooleanState(sandboxRequired()),
		"MULTICA_TASK_CACHE_ISOLATION":       featureflags.BooleanState(d.cfg.TaskCacheIsolation),
	}
}

func diskSwitchState(mode diskMode) featureflags.State {
	switch mode {
	case diskModeOn:
		return featureflags.On
	case diskModeLog:
		return featureflags.LogOnly
	default:
		return featureflags.Off
	}
}
