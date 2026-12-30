package handler

import (
	"strconv"
	"strings"
)

const compactionLimit = 200_000

// Normalize only the launch copy. Collapse duplicate limits to the lowest
// positive value, so a later override cannot raise an earlier safety limit.
func compactionArgs(provider string, args []string, guarded bool) ([]string, int) {
	if provider != "claude" && provider != "codex" {
		return args, 0
	}
	const key = "model_auto_compact_token_limit"
	limit := compactionLimit
	out := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		var value string
		if provider == "claude" {
			switch {
			case arg == "--autocompact":
				if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
					value = args[i]
				}
			case strings.HasPrefix(arg, "--autocompact="):
				value = strings.TrimPrefix(arg, "--autocompact=")
			default:
				out = append(out, arg)
				continue
			}
		} else {
			separate := arg == "-c" || arg == "--config"
			var config string
			switch {
			case separate && i+1 < len(args):
				config = args[i+1]
			case strings.HasPrefix(arg, "--config="):
				config = strings.TrimPrefix(arg, "--config=")
			case strings.HasPrefix(arg, "-c"):
				config = strings.TrimPrefix(strings.TrimPrefix(arg, "-c"), "=")
			}
			name, v, _ := strings.Cut(strings.Trim(strings.TrimSpace(config), "'\""), "=")
			if strings.TrimSpace(name) != key {
				out = append(out, arg)
				continue
			}
			if !guarded {
				return args, 0
			}
			if separate {
				i++
			}
			value = v
		}
		value = strings.ToLower(strings.TrimSpace(value))
		unit := 1
		if strings.HasSuffix(value, "k") {
			unit = 1000
			value = strings.TrimSuffix(value, "k")
		}
		if n, err := strconv.Atoi(value); err == nil && n > 0 && n <= limit/unit {
			limit = n * unit
		}
	}
	if provider == "codex" {
		// Older daemons cannot rotate a looping thread. Use the workspace's
		// previous setting for unconfigured agents until the guard is advertised.
		if !guarded {
			limit = 270000
		}
		return append(out, "-c", key+"="+strconv.Itoa(limit)), limit
	}
	return append(out, "--autocompact", strconv.Itoa(limit)), limit
}
