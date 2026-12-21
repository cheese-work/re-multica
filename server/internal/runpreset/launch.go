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
// refuses them unless each is set at most once and within the ceiling. An
// unset sandbox counts as danger-full-access, a daemon default. With a compact
// cap the limit must be set. Controls whose effect cannot be compared are
// refused: sandbox shortcuts, extra writable roots, profiles, sandbox keys.
func (d Document) CheckLaunch(args []string) (sandbox string, compact int, err error) {
	deny := func(why string) (string, int, error) { return "", 0, fmt.Errorf("%w: %s", ErrLaunch, why) }
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		if !inline && i+1 < len(args) && (flag == "-c" || flag == "--config" || flag == "-s" || flag == "--sandbox") {
			i, value = i+1, args[i+1]
		}
		key, v := "sandbox_mode", value
		switch flag {
		case "-s", "--sandbox":
		case "-c", "--config":
			key, v, _ = strings.Cut(value, "=")
			key, v = strings.TrimSpace(key), strings.Trim(strings.TrimSpace(v), `"'`)
		case "--full-auto", "--dangerously-bypass-approvals-and-sandbox", "--yolo", "--add-dir", "--profile", "-p":
			return deny("uncomparable_control")
		default:
			continue
		}
		switch {
		case key == "sandbox_mode" && sandboxRank[v] > 0 && !seen[key]:
			sandbox = v
		case key == "model_auto_compact_token_limit" && !seen[key]:
			if compact, err = strconv.Atoi(v); err != nil || compact <= 0 {
				return deny("compact_limit_invalid")
			}
		case strings.HasPrefix(key, "sandbox") || key == "profile" || seen[key]:
			return deny("conflicting_control")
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
