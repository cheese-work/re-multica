package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/pelletier/go-toml/v2"
)

// hostCommandsRestricted uses daemon-owned launcher configuration. The
// restriction also covers rc-run while its sandbox setting is being changed.
func hostCommandsRestricted(agents map[string]AgentEntry) bool {
	if os.Getenv("MULTICA_DAEMON_BLOCK_HOST_COMMANDS") == "true" {
		return true
	}
	for provider, agent := range agents {
		if rcRunPath(agent.Path, provider) != "" {
			return true
		}
	}
	return false
}

// rcRunPath resolves one of the shipped rc-run entrypoints to its wrapper.
func rcRunPath(path, provider string) string {
	if provider != "claude" && provider != "codex" && provider != "agy" {
		return ""
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return ""
	}
	shim, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(shim, []byte("exec \"$(dirname \"$0\")/../rc-run\" "+provider+" \"$@\"\n")) {
		return ""
	}
	wrapper, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(path), "..", "rc-run"))
	if err != nil {
		return ""
	}
	return wrapper
}

// rc-run loads the configuration next to the wrapper at each start. A stock
// CLI, custom profile, or unfamiliar wrapper has no report.
func readSandboxState(path, provider string) string {
	wrapper := rcRunPath(path, provider)
	if wrapper == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(wrapper), "rc-run.toml"))
	var config struct {
		Sandbox string `toml:"sandbox"`
	}
	if err == nil && toml.Unmarshal(data, &config) == nil && (config.Sandbox == "on" || config.Sandbox == "off") {
		return config.Sandbox
	}
	return ""
}

func (d *Daemon) sandboxReport(provider string) *protocol.SandboxReport {
	if provider != "claude" && provider != "codex" && provider != "agy" {
		return nil
	}
	state := readSandboxState(d.agents()[provider].Path, provider)
	if state == "" {
		state = "unknown"
	}
	return &protocol.SandboxReport{
		State: state, ObservedAtMS: time.Now().UnixMilli(),
		HostMaintenance: state == "off" && os.Getenv("MULTICA_SANDBOX_PURPOSE") == "host_maintenance",
	}
}

func (d *Daemon) runtimeSandboxReport(id string) *protocol.SandboxReport {
	if rt := d.findRuntime(id); rt != nil && rt.ProfileID == "" {
		return d.sandboxReport(rt.Provider)
	}
	return nil
}

func (d *Daemon) registerSandboxReports(runtimes []map[string]string) map[string]*protocol.SandboxReport {
	reports := make(map[string]*protocol.SandboxReport)
	for _, rt := range runtimes {
		if rt["profile_id"] == "" {
			if report := d.sandboxReport(rt["type"]); report != nil {
				reports[rt["type"]] = report
			}
		}
	}
	return reports
}

func (c *Client) sandboxReports(ids []string) map[string]*protocol.SandboxReport {
	reports := make(map[string]*protocol.SandboxReport)
	if c.sandboxReport != nil {
		for _, id := range ids {
			if report := c.sandboxReport(id); report != nil {
				reports[id] = report
			}
		}
	}
	return reports
}
