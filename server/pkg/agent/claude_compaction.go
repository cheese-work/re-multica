package agent

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const claudeMinCompactionTokens = 100_000

// SplitClaudeCompactionArgs removes all --autocompact options and returns their
// lowest valid numeric window. Missing, auto and invalid values supply no override.
func SplitClaudeCompactionArgs(args []string) ([]string, int) {
	var limit int
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := unshellQuoteArg(args[i])
		value, inline := strings.CutPrefix(arg, "--autocompact=")
		if !inline {
			if arg != "--autocompact" {
				out = append(out, args[i])
				continue
			}
			if i+1 < len(args) && !strings.HasPrefix(unshellQuoteArg(args[i+1]), "-") {
				i++
				value = unshellQuoteArg(args[i])
			}
		}
		if tokens := claudeCompactionFlagTokens(value); tokens > 0 && (limit == 0 || tokens < limit) {
			limit = tokens
		}
	}
	return out, limit
}

func claudeCompactionFlagTokens(value string) int {
	value = strings.ToLower(strings.TrimSpace(value))
	if strings.ContainsAny(value, "_x") {
		return 0
	}
	unit := 1.0
	switch {
	case strings.HasSuffix(value, "k"):
		value, unit = strings.TrimSuffix(value, "k"), 1_000
	case strings.HasSuffix(value, "m"):
		value, unit = strings.TrimSuffix(value, "m"), 1_000_000
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil {
		return 0
	}
	// Claude treats bare counts through 1000 as shorthand for thousands.
	if unit == 1 && n < 1001 {
		unit = 1_000
	}
	tokens := n * unit
	if !(tokens >= claudeMinCompactionTokens && tokens <= 1<<53-1) || tokens >= float64(math.MaxInt) {
		return 0
	}
	return int(tokens)
}

func claudeClaimCompactionPair(args []string) (int, int) {
	if i := len(args) - 2; i >= 0 && args[i] == "--autocompact" && !strings.HasPrefix(args[i+1], "-") {
		return i, claudeCompactionFlagTokens(args[i+1])
	}
	return len(args), 0
}

// The normalized claim pair replaces the profile flags. Claude validates
// every occurrence, so leaving a malformed profile flag would still abort.
func (b *claudeBackend) claudeCommandAt(path string, opts ExecOptions) Command {
	command := b.cfg.commandAt(path)
	if _, limit := claudeClaimCompactionPair(opts.CustomArgs); limit > 0 {
		command.Prefix, _ = SplitClaudeCompactionArgs(command.Prefix)
	}
	return command
}

// Reconcile the server's ceiling with lower limits visible to the launching daemon.
func (b *claudeBackend) preserveClaudeCompactionLimit(opts ExecOptions) []string {
	args := opts.CustomArgs
	index, limit := claudeClaimCompactionPair(args)
	if limit == 0 {
		// An older server can send a pair the CLI would reject.
		if index < len(args) && !strings.EqualFold(strings.TrimSpace(args[index+1]), "auto") {
			return args[:index:index]
		}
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
		_, tokens := SplitClaudeCompactionArgs(list)
		if tokens > 0 {
			limit = min(limit, tokens)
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
	resolved := strconv.Itoa(max(limit, claudeMinCompactionTokens))
	if args[index+1] == resolved {
		return args
	}
	out := slices.Clone(args)
	out[index+1] = resolved
	return out
}
