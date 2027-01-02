package handler

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/multica-ai/multica/server/pkg/agent"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const compactionLimit = 200_000

// Normalize only the launch copy. Collapse duplicate limits to the lowest
// positive value, so a later override cannot raise an earlier safety limit.
func compactionArgs(provider string, args []string, supported bool) ([]string, int) {
	if provider != "claude" && provider != "codex" {
		return args, 0
	}
	const key = "model_auto_compact_token_limit"
	limit := compactionLimit
	legacyCodex := provider == "codex" && !supported
	if legacyCodex {
		limit = 270_000
	}
	var explicitLegacyLimit bool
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
			if legacyCodex {
				explicitLegacyLimit = true
				limit = 0
				if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
					limit = n
				}
			}
			if separate {
				i++
			}
			if legacyCodex {
				continue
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
	if explicitLegacyLimit {
		return args, limit
	}
	if provider == "codex" {
		return append(out, "-c", key+"="+strconv.Itoa(limit)), limit
	}
	if !supported {
		return out, 0
	}
	return append(out, "--autocompact", strconv.Itoa(limit)), limit
}

func claudeRuntimeSupportsAutocompact(metadata json.RawMessage) bool {
	var runtime struct{ Version string }
	return json.Unmarshal(metadata, &runtime) == nil && agent.ClaudeSupportsAutocompact(runtime.Version)
}

// Show the server-side ceiling for launches on the bound runtime.
func (h *Handler) attachAgentCompactionLimit(ctx context.Context, a db.Agent, resp *AgentResponse) {
	if !a.RuntimeID.Valid || resp.SetupRedacted {
		return
	}
	runtime, err := h.Queries.GetAgentRuntimeForWorkspace(ctx, db.GetAgentRuntimeForWorkspaceParams{ID: a.RuntimeID, WorkspaceID: a.WorkspaceID})
	if err != nil {
		return
	}
	supported := runtimeHasCapability(runtime.Metadata, protocol.DaemonCapabilityCodexCompactionGuardV1)
	if runtime.Provider == "claude" {
		supported = claudeRuntimeSupportsAutocompact(runtime.Metadata)
		resp.CompactionLimitUnsupported = !supported
	}
	_, resp.CompactionLimit = compactionArgs(runtime.Provider, resp.CustomArgs, supported)
}
