package execenv

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestCodexTaskGuard(t *testing.T) {
	shared, home := hookTestHome(t), hookTestHome(t)
	t.Setenv("CODEX_HOME", shared)
	original := `# user config stays intact
[[hooks.PreToolUse]]
matcher = "Bash"
[[hooks.PreToolUse.hooks]]
type = "command"
command = "echo user"
[hooks.state."user-key"]
trusted_hash = "user-hash"
`
	if err := os.WriteFile(filepath.Join(shared, "config.toml"), []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	for _, inherit := range []bool{false, true, false} {
		if err := prepareCodexHomeWithOpts(home, CodexHomeOptions{InheritUserHooks: inherit}, testLogger()); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(home, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			Hooks struct {
				PreToolUse []struct{ Hooks []struct{ Command string } }
				State      map[string]struct {
					Hash string `toml:"trusted_hash"`
				}
			}
		}
		if err := toml.Unmarshal(data, &cfg); err != nil {
			t.Fatal(err)
		}
		if len(cfg.Hooks.PreToolUse) != 2 {
			t.Fatalf("guard missing or duplicates: %s", data)
		}
		if got := cfg.Hooks.PreToolUse[1].Hooks[0].Command; got != `"$MULTICA_CLI_PATH" ci-wait-hook` {
			t.Fatalf("guard command %q", got)
		}
		key := filepath.Join(home, "config.toml") + ":pre_tool_use:1:0"
		if cfg.Hooks.State["user-key"].Hash != "user-hash" {
			t.Fatal("user trust changed")
		}
		if cfg.Hooks.PreToolUse[0].Hooks[0].Command != "echo user" {
			t.Fatal("user hook changed")
		}
		if cfg.Hooks.State[key].Hash != "sha256:82d2412c6d69b6e8f35f848e59afd776154442efb1773709fb28bc44f42ca441" {
			t.Fatal("missing exact guard trust")
		}

		for i := 0; i < 2; i++ {
			if err := ensureCodexTaskGuard(home); err != nil {
				t.Fatal(err)
			}
		}
		again, _ := os.ReadFile(filepath.Join(home, "config.toml"))
		if string(again) != string(data) {
			t.Fatal("not idempotent")
		}
	}
	data, _ := os.ReadFile(filepath.Join(shared, "config.toml"))
	if string(data) != original {
		t.Fatal("shared config changed")
	}
	if strings.Contains(string(data), "ci-wait-hook") {
		t.Fatal("guard escaped task home")
	}
}

func TestCodexTaskGuardUnappendableConfig(t *testing.T) {
	for _, config := range []string{"hooks = {}\n", "[hooks]\nPreToolUse = []\n"} {
		t.Run(strings.TrimSpace(config), func(t *testing.T) {
			shared, home := hookTestHome(t), hookTestHome(t)
			t.Setenv("CODEX_HOME", shared)
			path := filepath.Join(shared, "config.toml")
			if err := os.WriteFile(path, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			for _, inherit := range []bool{false, true, false} {
				var logs bytes.Buffer
				logger := slog.New(slog.NewTextHandler(&logs, nil))
				if err := prepareCodexHomeWithOpts(home, CodexHomeOptions{InheritUserHooks: inherit}, logger); err != nil {
					t.Fatalf("task setup must survive optional guard failure: %v", err)
				}
				if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "skipping Codex command guard") {
					t.Fatalf("missing warning: %s", logs.String())
				}
				data, err := os.ReadFile(filepath.Join(home, "config.toml"))
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(data), "ci-wait-hook") || strings.Contains(string(data), "trusted_hash") {
					t.Fatal("partial guard or trust survived failed append")
				}
				var parsed map[string]any
				if err := toml.Unmarshal(data, &parsed); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(data), config) {
					t.Fatal("original hook configuration changed")
				}
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != config {
				t.Fatal("shared configuration changed")
			}
			// A later compatible source config must install the guard on the same home.
			if err := os.WriteFile(path, []byte("# compatible config\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := prepareCodexHomeWithOpts(home, CodexHomeOptions{}, testLogger()); err != nil {
				t.Fatal(err)
			}
			data, err = os.ReadFile(filepath.Join(home, "config.toml"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), "ci-wait-hook") {
				t.Fatal("guard did not recover")
			}
		})
	}
}
