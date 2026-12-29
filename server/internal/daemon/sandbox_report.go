package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/pelletier/go-toml/v2"
)

// rc-run loads the configuration next to the wrapper at each start. A
// recognized shim with an unreadable configuration has an unknown state.
func readSandboxState(path, provider string) (state string, plainCLI bool) {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	if info.Size() > 4096 {
		return "", true
	}
	shim, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	if !bytes.Contains(shim, []byte("exec \"$(dirname \"$0\")/../rc-run\" "+provider+" \"$@\"\n")) {
		return "", !bytes.Contains(shim, []byte("../rc-run"))
	}
	wrapper, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(path), "..", "rc-run"))
	if err != nil {
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(wrapper), "rc-run.toml"))
	var config struct {
		Sandbox string `toml:"sandbox"`
	}
	if err == nil && toml.Unmarshal(data, &config) == nil && (config.Sandbox == "on" || config.Sandbox == "off") {
		return config.Sandbox, false
	}
	return "", false
}

func (d *Daemon) sandboxReport(provider string) *protocol.SandboxReport {
	shimProvider := provider
	switch provider {
	case "claude", "codex":
	case "antigravity":
		shimProvider = "agy"
	default:
		return nil
	}
	state, plainCLI := readSandboxState(d.agents()[provider].Path, shimProvider)
	maintenance := os.Getenv("MULTICA_SANDBOX_PURPOSE") == "host_maintenance"
	if plainCLI && maintenance {
		state = "off"
	}
	if state == "" {
		state = "unknown"
	}
	return &protocol.SandboxReport{
		State: state, ObservedAtMS: time.Now().UnixMilli(),
		HostMaintenance: state == "off" && maintenance,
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
