package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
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
	wrapper, _ := inspectLauncher(path, provider)
	return wrapper
}

// Keep broken rc-run shims distinct from plain CLIs on maintenance hosts.
func inspectLauncher(path, provider string) (wrapper string, plainCLI bool) {
	switch provider {
	case "antigravity":
		provider = "agy"
	case "agy", "claude", "codex":
	default:
		return "", false
	}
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
	// Match a complete command line, including the first line of a bare shim.
	command := []byte("\nexec \"$(dirname \"$0\")/../rc-run\" " + provider + " \"$@\"\n")
	if !(bytes.HasPrefix(shim, command[1:]) || bytes.Contains(shim, command)) {
		return "", !bytes.Contains(shim, []byte("../rc-run"))
	}
	wrapper, err = filepath.EvalSymlinks(filepath.Join(filepath.Dir(path), "..", "rc-run"))
	if err != nil {
		return "", false
	}
	return wrapper, false
}

func readSandboxState(path, provider string) string {
	state, _ := inspectSandboxState(path, provider)
	return state
}

func inspectSandboxState(path, provider string) (state string, plainCLI bool) {
	wrapper, plainCLI := inspectLauncher(path, provider)
	if wrapper == "" {
		return "", plainCLI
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

// Treat an unrecognized setting as required. Only the host daemon's
// environment controls this policy, never a task or a cached heartbeat.
func sandboxRequired() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MULTICA_SANDBOX_REQUIRED"))) {
	case "", "0", "false", "off":
		return false
	default:
		return true
	}
}

func sandboxObservation(state string) *protocol.SandboxReport {
	if state == "" {
		state = "unknown"
	}
	maintenance := state == "off" && os.Getenv("MULTICA_SANDBOX_PURPOSE") == "host_maintenance"
	return &protocol.SandboxReport{
		State: state, ObservedAtMS: time.Now().UnixMilli(), HostMaintenance: maintenance,
		ClaimBlocked: sandboxRequired() && state != "on" && !maintenance,
	}
}

// Match the launcher's path selection without probing or starting a CLI.
func (d *Daemon) sandboxPath(provider string) string {
	d.resolvedPathsMu.RLock()
	healed := d.resolvedPaths[provider]
	d.resolvedPathsMu.RUnlock()
	if agentExecutablePresent(healed.path) {
		return healed.path
	}
	return d.agents()[provider].Path
}

func (d *Daemon) sandboxReport(provider string) *protocol.SandboxReport {
	switch provider {
	case "claude", "codex", "antigravity", "agy":
		state, plain := inspectSandboxState(d.sandboxPath(provider), provider)
		report := sandboxObservation(state)
		// Reporting a plain maintenance CLI must never grant permission to claim.
		if plain && os.Getenv("MULTICA_SANDBOX_PURPOSE") == "host_maintenance" {
			report.State, report.HostMaintenance = "off", true
		}
		return report
	case "codebuddy", "copilot", "opencode", "codearts", "deveco", "openclaw", "hermes", "pi",
		"cursor", "kimi", "reasonix", "dsh", "kiro", "qoder", "qoderclicn", "traecli", "grok", "qwen",
		"qwenpaw", "droid", "amp", "mcode", "muse", "dim", "devin", "zeroclaw", "museapp", "zcode", "omp":
		return sandboxObservation("unknown")
	default:
		return nil
	}
}

func (d *Daemon) runtimeSandboxReport(id string) *protocol.SandboxReport {
	if rt := d.findRuntime(id); rt != nil && rt.ProfileID == "" {
		if report := d.sandboxReport(rt.Provider); report != nil {
			return report
		}
	}
	// Missing runtimes, new providers and custom executables cannot inherit
	// the built-in provider's launcher observation.
	return sandboxObservation("unknown")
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
