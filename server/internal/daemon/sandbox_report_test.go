package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadSandboxStateTracksWrapperConfiguration(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(bin, "codex")
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(shim, "#!/bin/sh\nexec \"$(dirname \"$0\")/../rc-run\" codex \"$@\"\n")
	write(filepath.Join(root, "rc-run"), "#!/usr/bin/python3 -I\n")
	for _, test := range []struct{ config, want string }{
		{"", ""},
		{"sandbox = \"on\"\n", "on"},
		{"sandbox = \"off\"\n", "off"},
		{"sandbox = true\n", ""},
		{"sandbox = [", ""},
	} {
		write(filepath.Join(root, "rc-run.toml"), test.config)
		if got, plain := inspectSandboxState(shim, "codex"); got != test.want || plain {
			t.Errorf("config %q: got %q (plain=%t), want %q from wrapper", test.config, got, plain, test.want)
		}
	}
	write(filepath.Join(root, "rc-run.toml"), "sandbox = \"on\"")
	write(shim, "#!/bin/sh\nexec /usr/bin/codex \"$@\"\n")
	if got, plain := inspectSandboxState(shim, "codex"); got != "" || !plain {
		t.Errorf("unrecognized launcher reported %q (plain=%t), want no sandbox state", got, plain)
	}
}

func TestSandboxReportAntigravityUsesAgyShim(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(bin, "agy")
	for path, contents := range map[string]string{
		shim:                               "#!/bin/sh\nexec \"$(dirname \"$0\")/../rc-run\" agy \"$@\"\n",
		filepath.Join(root, "rc-run"):      "#!/usr/bin/python3 -I\n",
		filepath.Join(root, "rc-run.toml"): "sandbox = \"on\"\n",
	} {
		if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
			t.Fatal(err)
		}
	}

	d := &Daemon{cfg: Config{Agents: map[string]AgentEntry{"antigravity": {Path: shim}}}}
	t.Setenv("MULTICA_DAEMON_BLOCK_HOST_COMMANDS", "")
	if !hostCommandsRestricted(d.agents()) {
		t.Error("Antigravity rc-run must restrict host commands")
	}
	reports := d.registerSandboxReports([]map[string]string{{"type": "antigravity"}})
	if report := reports["antigravity"]; report == nil || report.State != "on" || report.HostMaintenance {
		t.Fatalf("Antigravity registration sandbox report = %+v, want on", report)
	}
}

func TestSandboxReportHostMaintenance(t *testing.T) {
	t.Setenv("MULTICA_SANDBOX_REQUIRED", "true")
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(bin, "plain-claude")
	shim := filepath.Join(bin, "claude")
	config := filepath.Join(root, "rc-run.toml")
	for path, contents := range map[string]string{
		plain:                         "#!/bin/sh\nexec /usr/bin/claude \"$@\"\n",
		shim:                          "#!/bin/sh\nexec \"$(dirname \"$0\")/../rc-run\" claude \"$@\"\n",
		filepath.Join(root, "rc-run"): "#!/usr/bin/python3 -I\n",
	} {
		if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
			t.Fatal(err)
		}
	}

	for _, test := range []struct {
		name, path, config, purpose, state string
		maintenance                        bool
	}{
		{"plain CLI for maintenance", plain, "", "host_maintenance", "off", true},
		{"plain CLI without maintenance", plain, "", "", "unknown", false},
		{"sandbox on for maintenance", shim, "sandbox = \"on\"", "host_maintenance", "on", false},
		{"sandbox off for maintenance", shim, "sandbox = \"off\"", "host_maintenance", "off", true},
		{"unreadable sandbox setting", shim, "sandbox = [", "host_maintenance", "unknown", false},
		{"missing executable", filepath.Join(bin, "missing"), "", "host_maintenance", "unknown", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("MULTICA_SANDBOX_PURPOSE", test.purpose)
			if err := os.WriteFile(config, []byte(test.config), 0600); err != nil {
				t.Fatal(err)
			}
			d := &Daemon{
				cfg:          Config{Agents: map[string]AgentEntry{"claude": {Path: test.path}}},
				runtimeIndex: map[string]Runtime{"claude-id": {Provider: "claude"}},
			}
			client := &Client{sandboxReport: d.runtimeSandboxReport}
			report := client.sandboxReports([]string{"claude-id"})["claude-id"]
			if test.path == plain && (report == nil || !report.ClaimBlocked) {
				t.Fatal("plain CLI must stay blocked when sandbox is required")
			}
			if report == nil || report.State != test.state || report.HostMaintenance != test.maintenance {
				t.Fatalf("heartbeat sandbox report = %+v, want %s (maintenance=%t)", report, test.state, test.maintenance)
			}
		})
	}
}
