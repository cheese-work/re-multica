package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func claudeClaimCompactionPair(args []string) (int, int) {
	if i := len(args) - 2; i >= 0 && args[i] == "--autocompact" {
		if limit, err := strconv.ParseUint(args[i+1], 10, 31); err == nil && limit > 0 {
			return i, int(limit)
		}
	}
	return len(args), 0
}

// Reconcile the server's ceiling with lower limits visible to the launching daemon.
func (b *claudeBackend) preserveClaudeCompactionLimit(opts ExecOptions) []string {
	args := opts.CustomArgs
	index, limit := claudeClaimCompactionPair(args)
	if limit == 0 {
		return args
	}
	lower := func(value string) {
		value = strings.ToLower(strings.TrimSpace(value))
		multiplier := 1
		if strings.HasSuffix(value, "k") {
			value, multiplier = strings.TrimSuffix(value, "k"), 1000
		}
		if n, err := strconv.Atoi(value); err == nil && n > 0 && n <= limit/multiplier {
			limit = n * multiplier
		}
	}
	for _, list := range [][]string{b.cfg.LaunchPrefix, opts.ExtraArgs} {
		for i, arg := range list {
			if value, found := strings.CutPrefix(arg, "--autocompact="); found {
				lower(value)
			} else if arg == "--autocompact" && i+1 < len(list) {
				lower(list[i+1])
			}
		}
	}
	env := buildEnv(b.cfg.Env)
	if opts.ManagedClaude != nil {
		env = opts.ManagedClaude.environment(b.cfg.Env)
	}
	const windowEnv = "CLAUDE_CODE_AUTO_COMPACT_WINDOW"
	value, _ := lastAgentEnvValue(env, windowEnv)
	lower(value)
	var sources []string
	if dir, err := claudeConfigDir(env, opts.Cwd); err == nil {
		sources = append(sources, filepath.Join(dir, "settings.json"))
	}
	if opts.ManagedClaude == nil {
		if opts.Cwd != "" {
			sources = append(sources, filepath.Join(opts.Cwd, ".claude", "settings.json"), filepath.Join(opts.Cwd, ".claude", "settings.local.json"))
		}
		if opts.ClaudeSettingsPath != "" {
			sources = append(sources, opts.ClaudeSettingsPath)
		} else {
			sources = append(sources, claudeSettingsValues(opts.ExtraArgs, args)...)
		}
	}
	for _, source := range sources {
		data := []byte(source)
		if !strings.HasPrefix(strings.TrimSpace(source), "{") {
			path, err := resolveClaudeConfigPath(source, opts.Cwd)
			if err != nil {
				continue
			}
			data, err = os.ReadFile(path)
			if err != nil {
				continue
			}
		}
		var settings struct {
			Window json.RawMessage            `json:"autoCompactWindow"`
			Models map[string]json.RawMessage `json:"autoCompactWindows"`
			Env    map[string]string          `json:"env"`
		}
		if json.Unmarshal(data, &settings) == nil {
			lower(strings.Trim(string(settings.Window), `"`))
			lower(strings.Trim(string(settings.Models[strings.TrimSuffix(opts.Model, "[1m]")]), `"`))
			lower(settings.Env[windowEnv])
		}
	}
	// Claude rejects explicit windows below 100k, even when it accepts them in settings.
	resolved := strconv.Itoa(max(limit, 100_000))
	if args[index+1] == resolved {
		return args
	}
	out := slices.Clone(args)
	out[index+1] = resolved
	return out
}
