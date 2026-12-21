package runpreset

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrLaunch means the agent's stored launch settings exceed the policy ceiling.
var ErrLaunch = errors.New("launch settings outside the preset ceiling")

var sandboxRank = map[string]int{"read-only": 1, "workspace-write": 2, "danger-full-access": 3}

// CheckLaunch imports the sandbox and compact limit from launch arguments and
// refuses them unless each is set at most once and within the ceiling. Only
// -s/--sandbox and -c/--config with the sandbox_mode or
// model_auto_compact_token_limit key are comparable; every other flag, config
// key or bare token is refused. An unset sandbox counts as danger-full-access,
// a daemon default. With a compact cap the limit must be set.
func (d Document) CheckLaunch(args []string) (sandbox string, compact int, err error) {
	deny := func(why string) (string, int, error) { return "", 0, fmt.Errorf("%w: %s", ErrLaunch, why) }
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		key := ""
		switch flag {
		case "-s", "--sandbox":
			key = "sandbox_mode"
		case "-c", "--config":
		default:
			return deny("uncomparable_control")
		}
		if !inline && i+1 < len(args) {
			i, value = i+1, args[i+1]
		}
		if key == "" {
			key, value, _ = strings.Cut(value, "=")
			key, value = strings.TrimSpace(key), strings.Trim(strings.TrimSpace(value), `"'`)
		}
		switch {
		case key != "sandbox_mode" && key != "model_auto_compact_token_limit":
			return deny("uncomparable_control")
		case seen[key] || key == "sandbox_mode" && sandboxRank[value] == 0:
			return deny("conflicting_control")
		case key == "sandbox_mode":
			sandbox = value
		default:
			if compact, err = strconv.Atoi(value); err != nil || compact <= 0 {
				return deny("compact_limit_invalid")
			}
		}
		seen[key] = true
	}
	if sandbox == "" {
		sandbox = "danger-full-access"
	}
	switch {
	case sandboxRank[d.SandboxMax] == 0 || d.CompactLimitMax < 0:
		return deny("launch_ceiling_missing")
	case sandboxRank[sandbox] > sandboxRank[d.SandboxMax]:
		return deny("sandbox_above_ceiling")
	case d.CompactLimitMax > 0 && compact == 0:
		return deny("compact_limit_unset")
	case compact > d.CompactLimitMax && d.CompactLimitMax > 0:
		return deny("compact_limit_above_cap")
	}
	return sandbox, compact, nil
}
